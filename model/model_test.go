package model

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/schema"
)

const post = `
model      = "post"
timestamps = true
order      = ["created_at", "title"]
filter     = ["status", "author_id"]

[[field]]
name     = "title"
type     = "string"
length   = 120
required = true

[[field]]
name    = "status"
type    = "enum"
values  = ["draft", "published"]
default = "draft"

[[field]]
name     = "views"
type     = "int"
min      = 0
max      = 1000000

[[field]]
name     = "author_id"
type     = "ref"
model    = "account"
readonly = true
required = true

[[field]]
name   = "token"
type   = "string"
length = 64
secret = true
`

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "contract", "models")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for n, body := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestDerivedSchemas(t *testing.T) {
	set, err := Load(project(t, map[string]string{"post.toml": post}))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"":        `{"$id":"model:post","additionalProperties":false,"properties":{"author_id":{"format":"uuid","type":"string"},"created_at":{"format":"date-time","type":"string"},"id":{"format":"uuid","type":"string"},"status":{"enum":["draft","published"],"type":"string"},"title":{"maxLength":120,"type":"string"},"updated_at":{"format":"date-time","type":"string"},"views":{"maximum":1000000,"minimum":0,"type":"integer"}},"required":["author_id","created_at","id","status","title","updated_at"],"type":"object"}`,
		"create":  `{"$id":"model:post.create","additionalProperties":false,"properties":{"status":{"enum":["draft","published"],"type":"string"},"title":{"maxLength":120,"type":"string"},"token":{"maxLength":64,"type":"string","x-seha-secret":true},"views":{"maximum":1000000,"minimum":0,"type":"integer"}},"required":["title"],"type":"object"}`,
		"update":  `{"$id":"model:post.update","additionalProperties":false,"properties":{"status":{"enum":["draft","published"],"type":"string"},"title":{"maxLength":120,"type":"string"},"token":{"maxLength":64,"type":"string","x-seha-secret":true},"views":{"maximum":1000000,"minimum":0,"type":"integer"}},"required":[],"type":"object"}`,
		"deleted": `{"$id":"model:post.deleted","additionalProperties":false,"properties":{"id":{"format":"uuid","type":"string"}},"required":["id"],"type":"object"}`,
	}
	for _, kind := range Kinds {
		raw, err := set.Schema("post", kind)
		if err != nil {
			t.Fatal(kind, err)
		}
		b, err := Canonical(raw)
		if err != nil {
			t.Fatal(err)
		}
		if w, ok := want[kind]; ok && string(b) != w {
			t.Errorf("%s:\n got %s\nwant %s", Ref("post", kind), b, w)
		}
		if _, err := schema.Compile(b); err != nil {
			t.Errorf("%s does not compile: %v", Ref("post", kind), err)
		}
	}
}

func TestStratum(t *testing.T) {
	set, err := Load(project(t, map[string]string{"post.toml": post}))
	if err != nil {
		t.Fatal(err)
	}
	got := set.StratumTOML("post", "20261217_010000_create_posts")
	for _, line := range []string{
		`create_table = "posts"`,
		`{ name = "id", type = "uuid", primary = true },`,
		`{ name = "title", type = "string", length = 120 },`,
		`{ name = "status", type = "string", length = 64, default = "draft" },`,
		`{ name = "views", type = "bigint", nullable = true },`,
		`{ name = "author_id", type = "uuid", references = "accounts.id", on_delete = "restrict" },`,
		`{ name = "token", type = "string", length = 64, nullable = true, secret = true },`,
		`{ name = "created_at", type = "timestamp", default = "now" },`,
		`create_index = "posts_author_id_idx"`,
	} {
		if !strings.Contains(got, line) {
			t.Errorf("missing %s in\n%s", line, got)
		}
	}
}

func TestRefused(t *testing.T) {
	for name, body := range map[string]string{
		"unknown key":     "model = \"a\"\ncolour = 1\n[[field]]\nname = \"x\"\ntype = \"bool\"\n",
		"reserved field":  "model = \"a\"\n[[field]]\nname = \"id\"\ntype = \"bool\"\n",
		"string length":   "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"string\"\n",
		"int bounds":      "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"int\"\nmin = 0\n",
		"empty enum":      "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"enum\"\n",
		"twice":           "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"bool\"\n[[field]]\nname = \"x\"\ntype = \"bool\"\n",
		"no field":        "model = \"a\"\n",
		"secret order":    "model = \"a\"\norder = [\"x\"]\n[[field]]\nname = \"x\"\ntype = \"text\"\nsecret = true\n",
		"bad default":     "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"bool\"\ndefault = \"yes\"\n",
		"length on text":  "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"text\"\nlength = 3\n",
		"unknown ref":     "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"ref\"\nmodel = \"ghost\"\n",
		"set_null req":    "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"ref\"\nmodel = \"account\"\non_delete = \"set_null\"\nrequired = true\n",
		"bad key":         "model = \"a\"\nkey = \"int\"\n[[field]]\nname = \"x\"\ntype = \"bool\"\n",
		"seha_ table":     "model = \"a\"\ntable = \"seha_a\"\n[[field]]\nname = \"x\"\ntype = \"bool\"\n",
		"invalid pattern": "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"string\"\nlength = 4\npattern = \"(\"\n",
	} {
		if _, err := Load(project(t, map[string]string{"a.toml": body})); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Load(project(t, map[string]string{"b.toml": "model = \"a\"\n[[field]]\nname = \"x\"\ntype = \"bool\"\n"})); err == nil {
		t.Error("file name differing from model accepted")
	}
	cycle := map[string]string{
		"a.toml": "model = \"a\"\n[[field]]\nname = \"b_id\"\ntype = \"ref\"\nmodel = \"b\"\non_delete = \"cascade\"\n",
		"b.toml": "model = \"b\"\n[[field]]\nname = \"a_id\"\ntype = \"ref\"\nmodel = \"a\"\non_delete = \"cascade\"\n",
	}
	if _, err := Load(project(t, cycle)); err == nil {
		t.Error("cascade cycle accepted")
	}
}

func TestParseRef(t *testing.T) {
	for ref, ok := range map[string]bool{
		"model:post": true, "model:post.create": true, "model:post.list": true,
		"model:post.other": false, "model:": false, "schemas/x.json": false, "model:Post": false,
	} {
		if _, _, got := ParseRef(ref); got != ok {
			t.Errorf("%s: %v", ref, got)
		}
	}
}
