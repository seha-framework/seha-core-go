package contract_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/internal/fixture"
)

func TestOpenAPI(t *testing.T) {
	c, err := contract.Load(fixture.Write(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.OpenAPI("demo", "1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		b, _ := c.OpenAPI("demo", "1.2.3")
		if !bytes.Equal(a, b) {
			t.Fatal("output is not deterministic")
		}
	}
	if !bytes.HasSuffix(a, []byte("}\n")) || bytes.Contains(a, []byte(`<`)) {
		t.Error("not canonical")
	}
	var doc struct {
		OpenAPI string                               `json:"openapi"`
		Info    map[string]string                    `json:"info"`
		Paths   map[string]map[string]map[string]any `json:"paths"`
		Comp    struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(a, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" || doc.Info["version"] != "1.2.3" {
		t.Errorf("header: %v %v", doc.OpenAPI, doc.Info)
	}
	for _, r := range c.Routes {
		op := doc.Paths[r.Path][strings.ToLower(r.Method)]
		if op == nil || op["operationId"] != r.ID || op["x-seha-access"] != r.Access {
			t.Errorf("%s missing or wrong: %v", r.ID, op)
			continue
		}
		sec, _ := op["security"].([]any)
		if r.Access == contract.AccessPublic && len(sec) != 0 {
			t.Errorf("%s: public route requires security", r.ID)
		}
		if r.Access != contract.AccessPublic && len(sec) == 0 {
			t.Errorf("%s: protected route without security", r.ID)
		}
		resp, _ := op["responses"].(map[string]any)
		if resp["429"] == nil || resp["500"] == nil {
			t.Errorf("%s: error responses missing", r.ID)
		}
	}
	for name, s := range doc.Comp.Schemas {
		if _, ok := s["$schema"]; ok {
			t.Errorf("%s keeps $schema", name)
		}
	}
	show := doc.Paths["/v1/notes/{id}"]["get"]
	p, _ := show["parameters"].([]any)
	if len(p) != 1 || p[0].(map[string]any)["in"] != "path" {
		t.Errorf("path parameter: %v", p)
	}
}

func TestTypeScript(t *testing.T) {
	c, err := contract.Load(fixture.Write(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.TypeScript()
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"export interface Routes {", `"notes.show": { method: "GET"; path: "/v1/notes/{id}"`, "params: { id: string }", "export type RouteId"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	if contract.TypeName("schemas/auth.login_x.in.json") != "AuthLoginXIn" {
		t.Error(contract.TypeName("schemas/auth.login_x.in.json"))
	}
}
