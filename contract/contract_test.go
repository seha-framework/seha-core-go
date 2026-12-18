package contract_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/internal/fixture"
)

const out = `output = "schemas/health.out.json"`

func route(body string) map[string]string {
	return map[string]string{"contract/routes.toml": "[[route]]\n" + body + "\n"}
}

func TestLoadAndMatch(t *testing.T) {
	c, err := contract.Load(fixture.Write(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Routes) != 4 {
		t.Fatalf("%d routes", len(c.Routes))
	}
	id := "0193a4f0-0000-7000-8000-000000000001"
	r, params, _ := c.Match("GET", "/v1/notes/"+id)
	if r == nil || r.ID != "notes.show" || params["id"] != id {
		t.Fatalf("correspondance : %v %v", r, params)
	}
	if r, _, _ := c.Match("GET", "/v1/notes/pas-un-uuid"); r != nil {
		t.Error("paramètre au mauvais format accepté")
	}
	if r, _, allowed := c.Match("DELETE", "/v1/notes"); r != nil || strings.Join(allowed, ",") != "GET,POST" {
		t.Errorf("méthodes admises : %v", allowed)
	}
	for _, p := range []string{"/v1/health/", "/v1//health", "/v1/%2Fhealth", "/v1/heal%00th", "v1/health"} {
		if r, _, _ := c.Match("GET", p); r != nil {
			t.Errorf("%q accepté", p)
		}
	}
	if r := c.ByID("notes.create"); r.Status != 201 {
		t.Errorf("POST : statut %d, attendu 201", r.Status)
	}
}

func TestFailClosed(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"access absent":         {`id = "a.b"` + "\nmethod = \"GET\"\npath = \"/v1/a\"\n" + out, "access"},
		"public sans raison":    {`id = "a.b"` + "\nmethod = \"GET\"\npath = \"/v1/a\"\naccess = \"public\"\n" + out, "public_reason"},
		"access inconnu":        {`id = "a.b"` + "\nmethod = \"GET\"\npath = \"/v1/a\"\naccess = \"open\"\n" + out, "unknown"},
		"scope sans scopes":     {`id = "a.b"` + "\nmethod = \"GET\"\npath = \"/v1/a\"\naccess = \"scope\"\n" + out, "scopes"},
		"sans version":          {`id = "a.b"` + "\nmethod = \"GET\"\npath = \"/a\"\naccess = \"session\"\n" + out, "version"},
		"param non typé":        {`id = "a.b"` + "\nmethod = \"GET\"\npath = \"/v1/a/{id}\"\naccess = \"session\"\n" + out, "format"},
		"sortie absente":        {`id = "a.b"` + "\nmethod = \"GET\"\npath = \"/v1/a\"\naccess = \"session\"", "output"},
		"POST sans entrée":      {`id = "a.b"` + "\nmethod = \"POST\"\npath = \"/v1/a\"\naccess = \"session\"\n" + out, "input"},
		"clé mal orthographiée": {`id = "a.b"` + "\nmethod = \"GET\"\npath = \"/v1/a\"\nacess = \"public\"\n" + out, "unknown keys"},
		"évasion de dossier":    {`id = "a.b"` + "\nmethod = \"GET\"\npath = \"/v1/a\"\naccess = \"session\"\noutput = \"schemas/../../config/base.toml\"", "schemas/"},
		"méthode inconnue":      {`id = "a.b"` + "\nmethod = \"TRACE\"\npath = \"/v1/a\"\naccess = \"session\"\n" + out, "method"},
	}
	for name, c := range cases {
		_, err := contract.Load(fixture.Write(t, route(c.body)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s : attendu %q, obtenu %v", name, c.want, err)
		}
	}
}

func TestDuplicates(t *testing.T) {
	r := `id = "a.b"` + "\nmethod = \"GET\"\npath = \"/v1/a/{x}\"\nparams = { x = \"int\" }\naccess = \"session\"\n" + out
	r2 := `id = "a.c"` + "\nmethod = \"GET\"\npath = \"/v1/a/{y}\"\nparams = { y = \"slug\" }\naccess = \"session\"\n" + out
	_, err := contract.Load(fixture.Write(t, map[string]string{"contract/routes.toml": "[[route]]\n" + r + "\n[[route]]\n" + r2}))
	if err == nil || !strings.Contains(err.Error(), "same method") {
		t.Errorf("doublon de forme : %v", err)
	}
}

func TestSymlinkEscape(t *testing.T) {
	dir := fixture.Write(t, route(`id = "a.b"`+"\nmethod = \"GET\"\npath = \"/v1/a\"\naccess = \"session\"\noutput = \"schemas/leak.json\""))
	secret := filepath.Join(t.TempDir(), "secret.json")
	os.WriteFile(secret, []byte(`{"type":"object","additionalProperties":false}`), 0o644)
	if err := os.Symlink(secret, filepath.Join(dir, "contract/schemas/leak.json")); err != nil {
		t.Skip("liens symboliques indisponibles")
	}
	if _, err := contract.Load(dir); err == nil {
		t.Error("lien symbolique hors de contract/ suivi")
	}
}
