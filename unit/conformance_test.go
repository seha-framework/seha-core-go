package unit

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/internal/repotest"
)

// foreignUnits lists units written with other cores. Each must serve the
// operations notes.show, notes.fail, notes.bug and notes.slow like the Go
// handlers in unit_test.go, and notes.create with input
// {"title": string, maxLength 5} echoing the title, and notes.empty
// returning an empty object.
func foreignUnits() map[string][]string {
	_, self, _, _ := runtime.Caller(0)
	cores := filepath.Join(filepath.Dir(self), "..", "..")
	return map[string][]string{
		"php":    {"php", filepath.Join(cores, "php", "tests", "conformance_unit.php")},
		"python": {"python3", "-I", filepath.Join(cores, "python", "tests", "conformance_unit.py")},
		"rust":   {"cargo", "run", "--quiet", "--manifest-path", filepath.Join(cores, "rust", "Cargo.toml"), "--example", "conformance_unit"},
	}
}

// cargoEnv keeps Cargo's build folder out of the source tree when the caller
// chose none.
func cargoEnv() []string {
	env := os.Environ()
	if os.Getenv("CARGO_TARGET_DIR") == "" {
		env = append(env, "CARGO_TARGET_DIR="+filepath.Join(os.TempDir(), "seha-cargo-target"))
	}
	return env
}

// prebuild compiles the Rust unit before its socket deadline starts.
func prebuild(t *testing.T, cmdline []string) {
	t.Helper()
	if cmdline[0] != "cargo" {
		return
	}
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo not installed")
	}
	args := append([]string{"build"}, cmdline[2:]...)
	build := exec.Command("cargo", args...)
	build.Env = cargoEnv()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("cargo build: %v\n%s", err, out)
	}
}

func frame(s string) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(s))), s...)
}

func startForeign(t *testing.T, cmdline []string, token string) string {
	t.Helper()
	if _, err := exec.LookPath(cmdline[0]); err != nil {
		t.Skip(cmdline[0] + " not installed")
	}
	prebuild(t, cmdline)
	dir, err := os.MkdirTemp("", "sc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "run", "u.sock")
	os.Mkdir(filepath.Dir(sock), 0o700)
	cmd := exec.Command(cmdline[0], cmdline[1:]...)
	cmd.Env = append(cargoEnv(), TokenEnv+"="+token, "SEHA_UNIT_SOCKET="+sock)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Signal(os.Interrupt); cmd.Wait() })
	tries := 100
	if cmdline[0] == "cargo" {
		tries = 500 // cargo run checks the build before starting the unit
	}
	for range tries {
		if _, err := os.Stat(sock); err == nil {
			return sock
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("unit did not create its socket")
	return ""
}

func TestConformance(t *testing.T) {
	repotest.Root(t)
	for lang, cmdline := range foreignUnits() {
		t.Run(lang, func(t *testing.T) {
			raw := NewToken()
			tok, _ := DecodeToken(raw)
			sock := startForeign(t, cmdline, raw)
			ctx := context.Background()

			fi, err := os.Stat(sock)
			if err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("socket mode: %v %v", fi.Mode().Perm(), err)
			}

			other, _ := DecodeToken(NewToken())
			if _, err := (&Client{Path: sock, Token: other}).Call(ctx, Request{Op: "notes.show"}, time.Second); err == nil {
				t.Error("wrong token accepted")
			}

			cl := &Client{Path: sock, Token: tok}
			defer cl.Close()
			ops, err := cl.Ops(ctx, time.Second)
			want := []string{"notes.bug", "notes.create", "notes.empty", "notes.fail", "notes.paged", "notes.show", "notes.slow"}
			if err != nil || !slices.Equal(ops, want) {
				t.Errorf("ops: %v %v", ops, err)
			}
			if r, err := cl.Call(ctx, Request{Op: "notes.empty"}, time.Second); err != nil || !r.OK || string(r.Data) != "{}" {
				t.Errorf("empty result must be an object: %s %v", r.Data, err)
			}
			if r, err := cl.Call(ctx, Request{Op: "notes.paged"}, time.Second); err != nil || !r.OK || r.Page == nil || *r.Page != (Page{Next: "abc.def", Limit: 10}) || string(r.Data) != `{"items":[]}` {
				t.Errorf("page: %+v %v", r, err)
			}
			r, err := cl.Call(ctx, Request{Op: "notes.show", Params: map[string]string{"id": "n1"}, Principal: &Principal{Subject: "u1"}}, time.Second)
			var out map[string]string
			if err != nil || !r.OK || json.Unmarshal(r.Data, &out) != nil || out["id"] != "n1" || out["sub"] != "u1" {
				t.Fatalf("round trip: %+v %v", r, err)
			}
			for op, kind := range map[string]string{"notes.fail": "resource.not_found", "notes.bug": "system.fault", "ghost": "resource.not_found"} {
				r, err := cl.Call(ctx, Request{Op: op}, time.Second)
				if err != nil || r.OK || r.Error == nil || r.Error.Kind != kind {
					t.Errorf("%s: %+v %v", op, r, err)
					continue
				}
				if op == "notes.bug" && r.Error.Message != "unit handler failed" {
					t.Errorf("internal error text leaked: %q", r.Error.Message)
				}
			}
			// The unit validates its input again, whatever the gateway did.
			r, err = cl.Call(ctx, Request{Op: "notes.create", Input: json.RawMessage(`{"title":"toolong","role":"admin"}`)}, time.Second)
			if err != nil || r.OK || r.Error.Kind != "input.invalid" ||
				!strings.Contains(string(r.Error.Fields), `"/role"`) || !strings.Contains(string(r.Error.Fields), `"maxLength"`) {
				t.Errorf("unvalidated input: %+v %v", r, err)
			}
			r, err = cl.Call(ctx, Request{Op: "notes.create", Input: json.RawMessage(`{"title":"e\u0301"}`)}, time.Second)
			var created map[string]string
			if err != nil || !r.OK || json.Unmarshal(r.Data, &created) != nil || created["title"] != "\u00e9" {
				t.Errorf("NFC input: %+v %s %v", r, r.Data, err)
			}
			if _, err := cl.Call(ctx, Request{Op: "notes.slow"}, 50*time.Millisecond); err == nil {
				t.Error("timeout not enforced")
			}
			time.Sleep(400 * time.Millisecond)
			if r, err := cl.Call(ctx, Request{Op: "notes.show", Principal: &Principal{Subject: "u"}}, time.Second); err != nil || !r.OK {
				t.Errorf("call after timeout: %v", err)
			}

			for name, payload := range map[string]func(nonce []byte) []byte{
				"oversized frame": func([]byte) []byte { return binary.BigEndian.AppendUint32(nil, MaxFrame+1) },
				// The last value is the valid proof: a decoder keeping the last duplicate would accept it.
				"duplicate keys": func(n []byte) []byte {
					return frame(`{"t":"hello","proof":"bad","proof":"` + proof(tok, "gateway", n) + `"}`)
				},
				"invalid UTF-8": func([]byte) []byte { return frame("{\"t\":\"hello\",\"proof\":\"\xff\"}") },
				"valid control": func(n []byte) []byte {
					return frame(`{"t":"hello","proof":"` + proof(tok, "gateway", n) + `"}`)
				},
			} {
				c, err := net.Dial("unix", sock)
				if err != nil {
					t.Fatal(err)
				}
				var ch hsMsg
				readFrame(c, &ch)
				nonce, _ := base64.RawURLEncoding.DecodeString(ch.Nonce)
				c.Write(payload(nonce))
				c.SetReadDeadline(time.Now().Add(2 * time.Second))
				var ready hsMsg
				err = readFrame(c, &ready)
				if name == "valid control" {
					if err != nil || ready.T != "ready" {
						t.Errorf("valid handshake refused: %v", err)
					}
				} else if err == nil {
					t.Errorf("%s: accepted", name)
				}
				c.Close()
			}

			var wg sync.WaitGroup
			for i := range 20 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					id := string(rune('a' + i))
					r, err := cl.Call(ctx, Request{Op: "notes.show", Params: map[string]string{"id": id}, Principal: &Principal{Subject: "u"}}, 2*time.Second)
					var out map[string]any
					if err != nil || json.Unmarshal(r.Data, &out) != nil || out["id"] != id {
						t.Errorf("concurrent call %d: %v", i, err)
					}
				}()
			}
			wg.Wait()
		})
	}
}
