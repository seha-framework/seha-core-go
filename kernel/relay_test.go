package kernel_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/unit"

	"github.com/seha-framework/seha-core-go/internal/repotest"
)

type relayCases struct {
	Unit    string `json:"unit"`
	Missing struct {
		ExtraRoute    string `json:"extra_route"`
		ErrorContains string `json:"error_contains"`
	} `json:"missing_check"`
	Cases []struct {
		Name, Method, Path string
		Body               any    `json:"body"`
		Status             int    `json:"status"`
		Data               any    `json:"data"`
		Kind               string `json:"kind"`
		Page               any    `json:"page"`
		Absent             string `json:"absent"`
	} `json:"cases"`
}

// relayProject copies spec/conformance/routes/project under a short path
// (Unix socket paths are limited to ~104 bytes).
func relayProject(t *testing.T, extra string) string {
	t.Helper()
	src := filepath.Join("..", "..", "..", "spec", "conformance", "routes", "project")
	root, err := os.MkdirTemp("", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	err = filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if rel == filepath.Join("contract", "routes.toml") {
			b = append(b, extra...)
		}
		dst := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// TestRelayConformance runs the shared delegation cases with the Go gateway
// and the Python conformance unit.
func TestRelayConformance(t *testing.T) {
	repotest.Root(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "conformance", "routes", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cs relayCases
	if err := json.Unmarshal(raw, &cs); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{"", cs.Missing.ExtraRoute} {
		root := relayProject(t, extra)
		t.Setenv(unit.TokenEnv, unit.NewToken())
		sock := kernel.SocketPath(root, cs.Unit)
		os.MkdirAll(filepath.Dir(sock), 0o700)
		cmd := exec.Command("python3", "-I", filepath.Join("..", "..", "python", "tests", "conformance_unit.py"))
		cmd.Env = append(os.Environ(), "SEHA_UNIT_SOCKET="+sock)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		gw, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Logger: quiet()})
		if err != nil {
			t.Fatal(err)
		}
		if err := gw.Check(); err != nil {
			t.Fatal(err)
		}
		err = gw.CheckUnits(context.Background(), 10*time.Second)
		if extra != "" {
			if err == nil || !strings.Contains(err.Error(), cs.Missing.ErrorContains) {
				t.Errorf("missing operation not refused: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs.Cases {
			body := ""
			if c.Body != nil {
				b, _ := json.Marshal(c.Body)
				body = string(b)
			}
			r := do(t, gw, c.Method, c.Path, body, "Content-Type", "application/json")
			if r.code != c.Status {
				t.Errorf("%s: status %d %s", c.Name, r.code, r.raw)
				continue
			}
			if c.Data != nil && !reflect.DeepEqual(r.body["data"], c.Data) {
				t.Errorf("%s: data %v", c.Name, r.body["data"])
			}
			if c.Kind != "" {
				if e, _ := r.body["error"].(map[string]any); e == nil || e["kind"] != c.Kind {
					t.Errorf("%s: %s", c.Name, r.raw)
				}
			}
			if c.Page != nil {
				m, _ := r.body["meta"].(map[string]any)
				if m == nil || !reflect.DeepEqual(m["page"], c.Page) {
					t.Errorf("%s: page %s", c.Name, r.raw)
				}
			}
			if c.Absent != "" && strings.Contains(r.raw, c.Absent) {
				t.Errorf("%s: leaked %q", c.Name, c.Absent)
			}
		}
	}
}
