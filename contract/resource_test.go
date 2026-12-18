package contract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The shared cases of spec/conformance/resources. SEHA_WRITE_RESOURCE_CASES=1
// writes the expected files from this core.
func TestResourceConformance(t *testing.T) {
	base := filepath.Join("..", "..", "..", "spec", "conformance", "resources")
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Skip("cases not found:", err)
	}
	write := os.Getenv("SEHA_WRITE_RESOURCE_CASES") == "1"
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n++
		dir := filepath.Join(base, e.Name())
		var c struct {
			Refused bool `json:"refused"`
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "case.json"))
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(e.Name(), err)
		}
		ct, err := Load(dir)
		if c.Refused {
			if err == nil {
				t.Errorf("%s: accepted", e.Name())
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", e.Name(), err)
			continue
		}
		api, err := ct.OpenAPI("conformance", "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		ts, err := ct.TypeScript()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string][]byte{"openapi.json": api, "client.d.ts": ts, "routes.json": routeTable(ct)}
		for f, body := range got {
			p := filepath.Join(dir, "expected", f)
			if write {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, body, 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(p)
			if err != nil || string(want) != string(body) {
				t.Errorf("%s/%s differs", e.Name(), f)
			}
		}
	}
	if n == 0 {
		t.Fatal("no case")
	}
}

// routeTable is the shared listing of the expanded routes: one object per
// route in contract order, empty members left out, keys sorted.
func routeTable(c *Contract) []byte {
	var rows []map[string]any
	for _, r := range c.Routes {
		row := map[string]any{"id": r.ID, "method": r.Method, "path": r.Path, "access": r.Access, "status": r.Status}
		for k, v := range map[string]string{"query": r.QueryFile, "input": r.InputFile, "output": r.OutputFile, "view": r.View, "redirect": r.Redirect} {
			if v != "" {
				row[k] = v
			}
		}
		if len(r.Scopes) > 0 {
			row["scopes"] = r.Scopes
		}
		if len(r.Params) > 0 {
			row["params"] = r.Params
		}
		rows = append(rows, row)
	}
	b, _ := json.Marshal(rows)
	return append(b, '\n')
}
