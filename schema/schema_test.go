package schema

import (
	"net/url"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/strictjson"
)

const userIn = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "additionalProperties": false,
  "required": ["email", "name"],
  "properties": {
    "email": { "type": "string", "format": "email" },
    "name":  { "type": "string", "minLength": 1, "maxLength": 5 },
    "age":   { "type": "integer", "minimum": 0, "maximum": 150 },
    "role":  { "type": "string", "enum": ["reader", "editor"] },
    "tags":  { "type": "array", "maxItems": 2, "items": { "type": "string", "maxLength": 8 } },
    "id":    { "type": ["string", "null"], "format": "uuid" }
  }
}`

func mustCompile(t *testing.T, s string) *Schema {
	t.Helper()
	c, err := Compile([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func validate(t *testing.T, s *Schema, doc string) (any, []FieldError) {
	t.Helper()
	v, err := strictjson.Parse([]byte(doc), 32)
	if err != nil {
		t.Fatal(err)
	}
	return s.Validate(v)
}

func TestCompileRefusesLaxSchemas(t *testing.T) {
	bad := map[string]string{
		"mot-clé inconnu":            `{"type":"object","additionalProperties":false,"oneOf":[]}`,
		"sans type":                  `{"additionalProperties":false}`,
		"objet ouvert":               `{"type":"object"}`,
		"objet additionalProps vrai": `{"type":"object","additionalProperties":true}`,
		"chaîne non bornée":          `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string"}}}`,
		"tableau non borné":          `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"array","items":{"type":"integer"}}}}`,
		"required fantôme":           `{"type":"object","additionalProperties":false,"required":["x"]}`,
		"format inconnu":             `{"type":"string","format":"ipv9","maxLength":3}`,
		"pattern invalide":           `{"type":"string","pattern":"(","maxLength":3}`,
		"mauvais draft":              `{"$schema":"http://json-schema.org/draft-04/schema#","type":"integer"}`,
		"deux types":                 `{"type":["string","integer"],"maxLength":3}`,
	}
	for name, s := range bad {
		if _, err := Compile([]byte(s)); err == nil {
			t.Errorf("%s : accepté", name)
		}
	}
}

func TestValidate(t *testing.T) {
	s := mustCompile(t, userIn)
	if _, errs := validate(t, s, `{"email":"a@exemple.fr","name":"Ana","age":30,"role":"editor","tags":["x"],"id":null}`); errs != nil {
		t.Fatalf("document valide refusé : %v", errs)
	}

	_, errs := validate(t, s, `{"email":"pas-un-email","name":"","age":1.5,"role":"admin","tags":["a","b","c"],"is_admin":true}`)
	got := map[string]string{}
	for _, e := range errs {
		got[e.Path] = e.Rule
	}
	want := map[string]string{
		"/email": "format", "/name": "minLength", "/age": "type",
		"/role": "enum", "/tags": "maxItems", "/is_admin": "unknown_field",
	}
	for p, r := range want {
		if got[p] != r {
			t.Errorf("%s : attendu %s, obtenu %q (%v)", p, r, got[p], errs)
		}
	}

	_, errs = validate(t, s, `{}`)
	if len(errs) != 2 || errs[0].Rule != "required" {
		t.Errorf("champs requis : %v", errs)
	}
}

func TestStringRules(t *testing.T) {
	s := mustCompile(t, userIn)
	if _, errs := validate(t, s, `{"email":"a@b.fr","name":"a\u0001"}`); len(errs) != 1 || errs[0].Rule != "control_char" {
		t.Errorf("caractère de contrôle : %v", errs)
	}
	// decomposed "é" (e + U+0301): 2 code points, normalized to 1, fits maxLength 5.
	out, errs := validate(t, s, `{"email":"a@b.fr","name":"René"}`)
	if errs != nil {
		t.Fatalf("NFC : %v", errs)
	}
	if name := out.(map[string]any)["name"]; name != "René" {
		t.Errorf("NFC non appliqué : %q", name)
	}
	if _, errs := validate(t, s, `{"email":"a@b.fr","name":"abcdef"}`); len(errs) != 1 || errs[0].Rule != "maxLength" {
		t.Errorf("maxLength : %v", errs)
	}
	if _, errs := validate(t, s, `{"email":"a@b.fr","name":"a","age":9007199254740993}`); len(errs) != 1 || errs[0].Rule != "range" {
		t.Errorf("entier > 2^53 : %v", errs)
	}
}

func TestErrorCap(t *testing.T) {
	s := mustCompile(t, `{"type":"object","additionalProperties":false}`)
	var b strings.Builder
	b.WriteString("{")
	for i := range 200 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"k` + strings.Repeat("x", i) + `":1`)
	}
	b.WriteString("}")
	if _, errs := validate(t, s, b.String()); len(errs) != MaxErrors {
		t.Errorf("%d erreurs, attendu %d", len(errs), MaxErrors)
	}
}

func TestQuery(t *testing.T) {
	s := mustCompile(t, `{"type":"object","additionalProperties":false,"properties":{
		"limit":{"type":"integer","minimum":1,"maximum":100},
		"active":{"type":"boolean"},
		"tag":{"type":"array","maxItems":3,"items":{"type":"string","maxLength":10}}}}`)
	if err := CheckQuerySchema(s); err != nil {
		t.Fatal(err)
	}
	out, errs, err := CoerceQuery(s, url.Values{"limit": {"20"}, "active": {"true"}, "tag": {"a", "b"}})
	if err != nil || errs != nil {
		t.Fatal(err, errs)
	}
	if out["active"] != true || len(out["tag"].([]any)) != 2 {
		t.Errorf("conversion : %v", out)
	}
	if _, _, err := CoerceQuery(s, url.Values{"limit": {"1", "2"}}); err != ErrParamRepeated {
		t.Errorf("répétition : %v", err)
	}
	for _, v := range []string{"0x10", "Inf", "NaN", "1e400", "500"} {
		if _, errs, _ := CoerceQuery(s, url.Values{"limit": {v}}); errs == nil {
			t.Errorf("limit=%s accepté", v)
		}
	}
	if _, errs, _ := CoerceQuery(s, url.Values{"debug": {"1"}}); len(errs) != 1 || errs[0].Rule != "unknown_field" {
		t.Errorf("paramètre inconnu : %v", errs)
	}
	if _, errs, _ := CoerceQuery(nil, url.Values{"x": {"1"}}); len(errs) != 1 {
		t.Errorf("route sans schéma de requête : %v", errs)
	}
}
