package kernel_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/internal/fixture"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/unit"
)

const unitRoute = `
[[route]]
id = "notes.echo"
method = "POST"
path = "/v1/echo"
access = "public"
public_reason = "unit delegation test route"
input = "schemas/note.in.json"
output = "schemas/note.out.json"
status = 200
unit = "notes"
`

func unitProject(t *testing.T) string {
	long := fixture.Write(t, map[string]string{
		"seha.toml":            "[project]\nname = \"demo\"\n\n[[unit]]\nname = \"web\"\nlang = \"go\"\ngateway = true\n\n[[unit]]\nname = \"notes\"\nlang = \"python\"\n",
		"contract/routes.toml": fixture.Base["contract/routes.toml"] + unitRoute,
	})
	// Unix socket paths are limited to ~104 bytes.
	short, err := os.MkdirTemp("", "k")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	root := filepath.Join(short, "p")
	if err := os.Symlink(long, root); err != nil {
		t.Fatal(err)
	}
	return root
}

func quiet() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

func TestDelegationToUnit(t *testing.T) {
	root := unitProject(t)
	t.Setenv(unit.TokenEnv, unit.NewToken())

	u, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Unit: "notes", Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	u.Handle("notes.echo", func(c *kernel.Call) (any, error) {
		var in struct {
			Title string `json:"title"`
		}
		c.Bind(&in)
		if in.Title == "long" {
			return map[string]string{"id": noteID, "title": strings.Repeat("x", 100)}, nil
		}
		if in.Title == "gone" {
			return nil, kernel.Fail("resource.not_found", "")
		}
		if in.Title == "paged" {
			c.Paginate("abc.def", 10)
		}
		return map[string]string{"id": noteID, "title": strings.ToUpper(in.Title)}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- u.Serve(ctx) }()
	sock := kernel.SocketPath(root, "notes")
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	gw, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	ok := func(*kernel.Call) (any, error) { return map[string]string{"status": "up"}, nil }
	for _, h := range []string{"system.health", "notes.create", "notes.list", "notes.show"} {
		gw.Handle(h, ok)
	}
	if err := gw.Check(); err != nil {
		t.Fatal(err)
	}

	r := do(t, gw, "POST", "/v1/echo", `{"title":"hi"}`, "Content-Type", "application/json")
	if r.code != 200 || r.body["data"].(map[string]any)["title"] != "HI" {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if r := do(t, gw, "POST", "/v1/echo", `{"title":"paged"}`, "Content-Type", "application/json"); !strings.Contains(r.raw, `"page":{"limit":10,"next":"abc.def"}`) {
		t.Errorf("page lost through the unit: %s", r.raw)
	}
	if r := do(t, gw, "POST", "/v1/echo", `{"title":"hi","admin":true}`, "Content-Type", "application/json"); r.code != 422 {
		t.Errorf("gateway did not validate input: %d", r.code)
	}
	if r := do(t, gw, "POST", "/v1/echo", `{"title":"long"}`, "Content-Type", "application/json"); r.code != 500 {
		t.Errorf("invalid unit output accepted: %d %s", r.code, r.raw)
	}
	if r := do(t, gw, "POST", "/v1/echo", `{"title":"gone"}`, "Content-Type", "application/json"); r.code != 404 {
		t.Errorf("unit error kind not forwarded: %d %s", r.code, r.raw)
	}

	cancel()
	<-done
	if r := do(t, gw, "POST", "/v1/echo", `{"title":"hi"}`, "Content-Type", "application/json"); r.code != 503 {
		t.Errorf("unit down: %d %s", r.code, r.raw)
	}
}

func TestUnitConfigurationRefusals(t *testing.T) {
	root := unitProject(t)
	t.Setenv(unit.TokenEnv, "")
	if _, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Logger: quiet()}); err == nil {
		t.Error("gateway with remote routes booted without a unit token")
	}
	t.Setenv(unit.TokenEnv, unit.NewToken())
	if _, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Unit: "ghost", Logger: quiet()}); err == nil {
		t.Error("undeclared unit accepted")
	}
	gw, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	gw.Handle("notes.echo", func(*kernel.Call) (any, error) { called = true; return nil, nil })
	for _, h := range []string{"system.health", "notes.create", "notes.list", "notes.show"} {
		gw.Handle(h, func(*kernel.Call) (any, error) { return nil, nil })
	}
	if err := gw.Check(); err != nil {
		t.Fatal(err)
	}
	if r := do(t, gw, "POST", "/v1/echo", `{"title":"hi"}`, "Content-Type", "application/json"); called || r.code != 503 {
		t.Errorf("gateway ran another unit's handler locally (code %d)", r.code)
	}
}
