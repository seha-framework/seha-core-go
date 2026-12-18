package mvc_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/auth/keys"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/mvc"
	"github.com/seha-framework/seha-core-go/unit"

	"github.com/seha-framework/seha-core-go/internal/repotest"
)

const unitsManifest = `[project]
name = "demo"

[[unit]]
name = "gateway"
lang = "go"
gateway = true

[[unit]]
name = "data"
lang = "%s"
`

var volatile = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}|\d{4}-\d\d-\d\dT[0-9:.]+Z|"trace":"[0-9A-Z]{26}"|"next":"[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+"`)

// scenario plays the same requests and returns the answers without ids,
// timestamps, traces and cursors.
func scenario(t *testing.T, k *kernel.Kernel) []string {
	t.Helper()
	var out []string
	add := func(r resp) { out = append(out, string(rune('0'+r.code/100))+volatile.ReplaceAllString(r.raw, "~")) }
	var ids []string
	for i, title := range []string{"a", "b", "c"} {
		r := do(t, k, "POST", "/v1/notes", `{"title":"`+title+`","rank":`+string(rune('0'+i))+`}`)
		add(r)
		if d, ok := r.body["data"].(map[string]any); ok {
			ids = append(ids, d["id"].(string))
		}
	}
	if len(ids) != 3 {
		t.Fatalf("create failed: %v", out)
	}
	r := do(t, k, "GET", "/v1/notes?limit=2&order=rank", "")
	add(r)
	next, _ := r.body["meta"].(map[string]any)["page"].(map[string]any)["next"].(string)
	add(do(t, k, "GET", "/v1/notes?limit=2&order=rank&cursor="+next, ""))
	add(do(t, k, "GET", "/v1/notes?order=title", ""))
	add(do(t, k, "GET", "/v1/notes?rank=1", ""))
	add(do(t, k, "POST", "/v1/notes", `{"title":"x","rank":12}`))
	add(do(t, k, "GET", "/v1/notes/"+ids[1], ""))
	add(do(t, k, "PATCH", "/v1/notes/"+ids[1], `{"title":"B"}`))
	add(do(t, k, "DELETE", "/v1/notes/"+ids[1], ""))
	add(do(t, k, "GET", "/v1/notes/"+ids[1], ""))
	return out
}

// A Go controller gives the same answers whether its model is served by the
// gateway or by a unit in another language.
func TestModelServedByUnit(t *testing.T) {
	repotest.Root(t)
	_, self, _, _ := runtime.Caller(0)
	cores := filepath.Join(filepath.Dir(self), "..", "..")
	for _, lang := range []struct {
		name string
		cmd  []string
		main string
		// build returns the command that starts the unit, before the project root.
		build func(t *testing.T) []string
	}{
		{"python", []string{"python3", "-I"}, `import os, sys
sys.path.insert(0, sys.argv[1])
from seha.unit import Server, token_from_env
u = Server(token_from_env())
u.serve_models(sys.argv[2], "data")
u.serve(os.environ["SEHA_UNIT_SOCKET"])
`, nil},
		{"php", []string{"php"}, `<?php
require $argv[1] . '/src/autoload.php';
$u = new Seha\Unit\Server(Seha\Unit\Server::tokenFromEnv());
$u->serveModels($argv[2], 'data');
$u->serve((string) getenv('SEHA_UNIT_SOCKET'));
`, nil},
		{"rust", []string{"cargo"}, "", func(t *testing.T) []string {
			dir := filepath.Join(cores, "rust")
			build := exec.Command("cargo", "build", "--quiet", "--example", "model_unit")
			build.Dir = dir
			build.Stderr = os.Stderr
			if err := build.Run(); err != nil {
				t.Fatalf("cargo build: %v", err)
			}
			target := os.Getenv("CARGO_TARGET_DIR")
			if target == "" {
				target = filepath.Join(dir, "target")
			}
			return []string{filepath.Join(target, "debug", "examples", "model_unit")}
		}},
	} {
		t.Run(lang.name, func(t *testing.T) {
			if _, err := exec.LookPath(lang.cmd[0]); err != nil {
				t.Skip(lang.cmd[0] + " not installed")
			}
			localRoot, db := project(t, nil, routes)
			local := boot(t, localRoot)
			if err := mvc.Mount(local, mvc.Options{DB: db, CursorKey: make([]byte, 32)}, map[string]mvc.Controller{"notes": {}}); err != nil {
				t.Fatal(err)
			}
			if err := local.Check(); err != nil {
				t.Fatal(err)
			}

			served := strings.Replace(note, "timestamps = true", "timestamps = true\nunit = \"data\"", 1)
			root, _ := project(t, map[string]string{"contract/models/note.toml": served,
				"seha.toml": strings.Replace(unitsManifest, "%s", lang.name, 1)}, routes)
			if _, _, err := keys.Rotate(filepath.Join(root, "var", "keys"), time.Now()); err != nil {
				t.Fatal(err)
			}
			token := unit.NewToken()
			t.Setenv(unit.TokenEnv, token)
			sock := kernel.SocketPath(root, "data")
			if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
				t.Fatal(err)
			}
			var argv []string
			if lang.build != nil {
				argv = append(lang.build(t), root, "data")
			} else {
				script := filepath.Join(t.TempDir(), "main")
				if err := os.WriteFile(script, []byte(lang.main), 0o600); err != nil {
					t.Fatal(err)
				}
				argv = append(append(append([]string{}, lang.cmd...), script, filepath.Join(cores, lang.name)), root)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), "SEHA_UNIT_SOCKET="+sock, "SEHA_ENV=test",
				"SEHA_DB_DRIVER=sqlite", "SEHA_DB_URL=sqlite:"+filepath.Join(root, "test.db"))
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cmd.Process.Signal(os.Interrupt); cmd.Wait() })
			for i := 0; i < 200; i++ {
				if _, err := os.Stat(sock); err == nil {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			gw := boot(t, root)
			if err := mvc.Mount(gw, mvc.Options{CursorKey: make([]byte, 32)}, map[string]mvc.Controller{"notes": {}}); err != nil {
				t.Fatal(err)
			}
			if err := gw.Check(); err != nil {
				t.Fatal(err)
			}
			if err := gw.CheckUnits(context.Background(), 5*time.Second); err != nil {
				t.Fatal(err)
			}
			want, got := scenario(t, local), scenario(t, gw)
			for i := range want {
				if i >= len(got) || got[i] != want[i] {
					t.Fatalf("answer %d differs:\nGo model:   %s\n%s model: %s", i, want[i], lang.name, got[min(i, len(got)-1)])
				}
			}
		})
	}
}

// A Go unit serves the model to the Go gateway's controller.
func TestModelServedByGoUnit(t *testing.T) {
	localRoot, ldb := project(t, nil, routes)
	local := boot(t, localRoot)
	if err := mvc.Mount(local, mvc.Options{DB: ldb, CursorKey: make([]byte, 32)}, map[string]mvc.Controller{"notes": {}}); err != nil {
		t.Fatal(err)
	}
	if err := local.Check(); err != nil {
		t.Fatal(err)
	}
	served := strings.Replace(note, "timestamps = true", "timestamps = true\nunit = \"data\"", 1)
	root, db := project(t, map[string]string{"contract/models/note.toml": served,
		"seha.toml": strings.Replace(unitsManifest, "%s", "go", 1)}, routes)
	t.Setenv(unit.TokenEnv, unit.NewToken())
	u, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Unit: "data", Logger: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	if err := mvc.Mount(u, mvc.Options{DB: db, CursorKey: make([]byte, 32)}, map[string]mvc.Controller{"notes": {}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go u.Serve(ctx)
	sock := kernel.SocketPath(root, "data")
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	gw := boot(t, root)
	if err := mvc.Mount(gw, mvc.Options{CursorKey: make([]byte, 32)}, map[string]mvc.Controller{"notes": {}}); err != nil {
		t.Fatal(err)
	}
	if err := gw.Check(); err != nil {
		t.Fatal(err)
	}
	want, got := scenario(t, local), scenario(t, gw)
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Fatalf("answer %d differs:\nlocal: %s\nunit:  %s", i, want[i], got[min(i, len(got)-1)])
		}
	}
}

func quietLog() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

// The gateway refuses a unit that does not serve the operations of its
// model, and a unit that does not answer.
func TestUnitOperationsChecked(t *testing.T) {
	served := strings.Replace(note, "timestamps = true", "timestamps = true\nunit = \"data\"", 1)
	root, _ := project(t, map[string]string{"contract/models/note.toml": served,
		"seha.toml": strings.Replace(unitsManifest, "%s", "go", 1)}, routes)
	t.Setenv(unit.TokenEnv, unit.NewToken())
	gw := boot(t, root)
	err := gw.CheckUnits(context.Background(), 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "data") {
		t.Fatalf("unreachable unit accepted: %v", err)
	}
	u, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Unit: "data", Logger: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go u.Serve(ctx)
	err = gw.CheckUnits(context.Background(), 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "model:note.find") {
		t.Fatalf("unit without the model operations accepted: %v", err)
	}
}
