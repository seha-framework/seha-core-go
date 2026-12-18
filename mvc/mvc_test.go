package mvc_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/internal/fixture"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/model"
	"github.com/seha-framework/seha-core-go/mvc"
	"github.com/seha-framework/seha-core-go/strata"
)

const note = `model = "note"
timestamps = true
order = ["rank"]
filter = ["rank"]

[[field]]
name = "title"
type = "string"
length = 80
required = true

[[field]]
name = "rank"
type = "int"
min = 0
max = 9
default = 0
`

const routes = `
[[route]]
id = "system.health"
method = "GET"
path = "/v1/health"
access = "public"
public_reason = "Health probe for the load balancer."
output = "schemas/health.out.json"

[[resource]]
name = "notes"
model = "note"
path = "/v1/notes"
access = "public"
public_reason = "Notes are public in this test."
public_write_reason = "Anyone may write notes in this test."
actions = ["index", "show", "create", "update", "delete"]
`

func project(t *testing.T, extraModels map[string]string, rt string) (string, data.Querier) {
	t.Helper()
	files := map[string]string{"contract/routes.toml": rt, "contract/models/note.toml": note}
	for k, v := range extraModels {
		files[k] = v
	}
	root := fixture.Write(t, files)
	set, err := model.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range []string{"note"} {
		id := "20261217_00000" + string(rune('0'+i)) + "_create_" + set[n].Table
		p := filepath.Join(root, "data", "strata", id, "strata.toml")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(set.StratumTOML(n, id)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	db, err := data.Open(root, config.Database{Driver: "sqlite", URL: "sqlite:test.db", StatementTimeout: config.Duration(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	all, err := strata.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, s := range all {
		p, err := s.Compile(db.Dialect())
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range p.Up {
			if _, err := conn.ExecContext(ctx, q); err != nil {
				t.Fatal(q, err)
			}
		}
	}
	return root, db
}

func boot(t *testing.T, root string) *kernel.Kernel {
	t.Helper()
	k, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	k.Handle("system.health", func(*kernel.Call) (any, error) { return map[string]string{"status": "up"}, nil })
	return k
}

type resp struct {
	code int
	body map[string]any
	raw  string
}

func do(t *testing.T, k *kernel.Kernel, method, target, body string) resp {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rd)
	req.RemoteAddr = "203.0.113.7:5000"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	k.ServeHTTP(w, req)
	r := resp{code: w.Code, raw: w.Body.String()}
	_ = json.Unmarshal(w.Body.Bytes(), &r.body)
	return r
}

func TestDefaultActions(t *testing.T) {
	root, db := project(t, nil, routes)
	k := boot(t, root)
	if err := mvc.Mount(k, mvc.Options{DB: db, CursorKey: make([]byte, 32)}, map[string]mvc.Controller{"notes": {}}); err != nil {
		t.Fatal(err)
	}
	if err := k.Check(); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, title := range []string{"a", "b", "c"} {
		r := do(t, k, "POST", "/v1/notes", `{"title":"`+title+`","rank":`+string(rune('0'+i))+`}`)
		if r.code != 201 {
			t.Fatalf("create: %d %s", r.code, r.raw)
		}
		ids = append(ids, r.body["data"].(map[string]any)["id"].(string))
	}
	r := do(t, k, "GET", "/v1/notes?limit=2&order=rank", "")
	page := r.body["meta"].(map[string]any)["page"].(map[string]any)
	if r.code != 200 || len(r.body["data"].(map[string]any)["items"].([]any)) != 2 || page["limit"] != float64(2) {
		t.Fatalf("index: %d %s", r.code, r.raw)
	}
	r = do(t, k, "GET", "/v1/notes?limit=2&order=rank&cursor="+page["next"].(string), "")
	items := r.body["data"].(map[string]any)["items"].([]any)
	if r.code != 200 || len(items) != 1 || items[0].(map[string]any)["title"] != "c" || strings.Contains(r.raw, `"next"`) {
		t.Fatalf("second page: %d %s", r.code, r.raw)
	}
	if r := do(t, k, "GET", "/v1/notes?order=rank&rank=1", ""); !strings.Contains(r.raw, `"title":"b"`) || strings.Contains(r.raw, `"title":"a"`) {
		t.Errorf("filter: %s", r.raw)
	}
	if r := do(t, k, "GET", "/v1/notes/"+ids[1], ""); r.code != 200 || r.body["data"].(map[string]any)["title"] != "b" {
		t.Errorf("show: %d %s", r.code, r.raw)
	}
	if r := do(t, k, "PATCH", "/v1/notes/"+ids[1], `{"title":"B"}`); r.code != 200 || r.body["data"].(map[string]any)["title"] != "B" {
		t.Errorf("update: %d %s", r.code, r.raw)
	}
	if r := do(t, k, "DELETE", "/v1/notes/"+ids[1], ""); r.code != 200 || r.body["data"].(map[string]any)["id"] != ids[1] {
		t.Errorf("delete: %d %s", r.code, r.raw)
	}
	if r := do(t, k, "GET", "/v1/notes/"+ids[1], ""); r.code != 404 {
		t.Errorf("deleted row still found: %d", r.code)
	}
	if r := do(t, k, "POST", "/v1/notes", `{"title":"x","id":"forged"}`); r.code != 422 {
		t.Errorf("unknown field accepted: %d", r.code)
	}
}

func TestWrittenAction(t *testing.T) {
	root, db := project(t, nil, routes)
	k := boot(t, root)
	ctl := mvc.Controller{Show: func(c *kernel.Call) (any, error) {
		return map[string]any{"id": c.Params["id"], "title": "written", "rank": 0,
			"created_at": "2026-12-17T00:00:00Z", "updated_at": "2026-12-17T00:00:00Z"}, nil
	}}
	if err := mvc.Mount(k, mvc.Options{DB: db, CursorKey: make([]byte, 32)}, map[string]mvc.Controller{"notes": ctl}); err != nil {
		t.Fatal(err)
	}
	if err := k.Check(); err != nil {
		t.Fatal(err)
	}
	if r := do(t, k, "GET", "/v1/notes/0193a000-0000-7000-8000-000000000001", ""); !strings.Contains(r.raw, "written") {
		t.Errorf("written action not used: %s", r.raw)
	}
}

func TestMountRefusals(t *testing.T) {
	root, db := project(t, nil, routes)
	opts := mvc.Options{DB: db, CursorKey: make([]byte, 32)}
	noop := func(*kernel.Call) (any, error) { return nil, nil }
	for name, c := range map[string]struct {
		opts mvc.Options
		ctls map[string]mvc.Controller
		want string
	}{
		"missing controller": {opts, map[string]mvc.Controller{}, "no controller"},
		"unknown resource":   {opts, map[string]mvc.Controller{"notes": {}, "ghost": {}}, "ghost"},
		"no database":        {mvc.Options{}, map[string]mvc.Controller{"notes": {}}, "no database"},
	} {
		k := boot(t, root)
		err := mvc.Mount(k, c.opts, c.ctls)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}

	limited := strings.Replace(routes, `["index", "show", "create", "update", "delete"]`, `["index"]`, 1)
	root2, db2 := project(t, nil, limited)
	k := boot(t, root2)
	err := mvc.Mount(k, mvc.Options{DB: db2, CursorKey: make([]byte, 32)}, map[string]mvc.Controller{"notes": {Delete: noop}})
	if err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Errorf("undeclared action: %v", err)
	}

	secret := strings.Replace(note, `name = "rank"`, "name = \"token\"\ntype = \"string\"\nlength = 40\nsecret = true\n\n[[field]]\nname = \"rank\"", 1)
	root3, db3 := project(t, map[string]string{"contract/models/note.toml": secret}, routes)
	k = boot(t, root3)
	err = mvc.Mount(k, mvc.Options{DB: db3, CursorKey: make([]byte, 32)}, map[string]mvc.Controller{"notes": {}})
	if err == nil || !strings.Contains(err.Error(), "secret field token") {
		t.Errorf("secret field: %v", err)
	}
}
