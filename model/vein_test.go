package model

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const veinPost = `model = "post"
order = ["rank"]

[[field]]
name = "title"
type = "string"
length = 40
required = true

[[field]]
name = "rank"
type = "int"
min = 0
max = 9
default = 0

[[field]]
name = "token"
type = "string"
length = 40
secret = true
`

const veinComment = `model = "comment"
order = ["rank"]

[[field]]
name = "post_id"
type = "ref"
model = "post"
required = true

[[field]]
name = "rank"
type = "int"
min = 0
max = 9
default = 0
`

func loadVein(t *testing.T, post, comment string) error {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "contract", "models")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "post.toml"), []byte(veinPost+post), 0o644)
	os.WriteFile(filepath.Join(dir, "comment.toml"), []byte(comment+veinComment), 0o644)
	_, err := Load(root)
	return err
}

func TestVeinDeclarations(t *testing.T) {
	good := "\n[[has]]\nname = \"comments\"\nmodel = \"comment\"\nby = \"post_id\"\norder = \"rank\"\n" +
		"\n[[seam]]\nname = \"top\"\nwhere = [{ field = \"rank\", in = [1, 2] }, { field = \"title\", eq = \"$t\" }, { field = \"id\", null = false }]\n"
	if err := loadVein(t, good, ""); err != nil {
		t.Fatalf("valid declarations refused: %v", err)
	}
	for name, c := range map[string]struct{ post, want string }{
		"unknown model": {"[[has]]\nname = \"x\"\nmodel = \"nope\"\nby = \"post_id\"\n", "unknown model"},
		"bad by":        {"[[has]]\nname = \"x\"\nmodel = \"comment\"\nby = \"rank\"\n", "must be a ref field"},
		"field name":    {"[[has]]\nname = \"title\"\nmodel = \"comment\"\nby = \"post_id\"\n", "invalid name"},
		"order":         {"[[has]]\nname = \"x\"\nmodel = \"comment\"\nby = \"post_id\"\norder = \"post_id\"\n", "not in the order list"},
		"limit":         {"[[has]]\nname = \"x\"\nmodel = \"comment\"\nby = \"post_id\"\nlimit = 101\n", "limit"},
		"op":            {"[[seam]]\nname = \"s\"\nwhere = [{ field = \"rank\", like = \"1\" }]\n", "unknown operator"},
		"two ops":       {"[[seam]]\nname = \"s\"\nwhere = [{ field = \"rank\", eq = 1, ne = 2 }]\n", "exactly one operator"},
		"secret":        {"[[seam]]\nname = \"s\"\nwhere = [{ field = \"token\", eq = \"x\" }]\n", "non-secret"},
		"literal":       {"[[seam]]\nname = \"s\"\nwhere = [{ field = \"rank\", eq = 10 }]\n", "does not match"},
		"param types":   {"[[seam]]\nname = \"s\"\nwhere = [{ field = \"rank\", eq = \"$p\" }, { field = \"title\", eq = \"$p\" }]\n", "two types"},
		"empty":         {"[[seam]]\nname = \"s\"\nwhere = []\n", "must not be empty"},
		"repeated":      {"[[seam]]\nname = \"s\"\nwhere = [{ field = \"rank\", eq = 1 }]\n[[seam]]\nname = \"s\"\nwhere = [{ field = \"rank\", eq = 2 }]\n", "repeated"},
	} {
		err := loadVein(t, "\n"+c.post, "")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if err := loadVein(t, "", "unit = \"data\"\n"); err != nil {
		t.Fatalf("unit model alone: %v", err)
	}
	if err := loadVein(t, "\n[[has]]\nname = \"c\"\nmodel = \"comment\"\nby = \"post_id\"\n", "unit = \"data\"\n"); err == nil || !strings.Contains(err.Error(), "another unit") {
		t.Errorf("relation across units: %v", err)
	}
}

func TestVeinSchemas(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "contract", "models")
	os.MkdirAll(dir, 0o755)
	post := veinPost + "\n[[has]]\nname = \"comments\"\nmodel = \"comment\"\nby = \"post_id\"\nlimit = 3\n" +
		"\n[[seam]]\nname = \"top\"\nwhere = [{ field = \"rank\", ge = \"$min\" }]\n" +
		"\n[[seam]]\nname = \"some\"\nwhere = [{ field = \"rank\", in = \"$ranks\" }]\n"
	os.WriteFile(filepath.Join(dir, "post.toml"), []byte(post), 0o644)
	os.WriteFile(filepath.Join(dir, "comment.toml"), []byte(veinComment), 0o644)
	set, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for ref, ok := range map[string]bool{
		"model:post+comments": true, "model:post.list+comments": true, "model:post.query+top": true,
		"model:comment+post": true, "model:post.create+comments": false, "model:post+b+a": false, "model:post+a+a": false,
	} {
		if _, _, got := ParseRef(ref); got != ok {
			t.Errorf("ParseRef(%s) = %v", ref, got)
		}
	}
	s, err := set.Schema("post", "list+comments")
	if err != nil {
		t.Fatal(err)
	}
	item := s["properties"].(map[string]any)["items"].(map[string]any)["items"].(map[string]any)
	rel := item["properties"].(map[string]any)["comments"].(map[string]any)
	if rel["maxItems"] != 3 || s["$id"] != "model:post.list+comments" {
		t.Errorf("list+comments: %v", s)
	}
	c, err := set.Schema("comment", "+post")
	if err != nil || c["properties"].(map[string]any)["post"].(map[string]any)["properties"].(map[string]any)["token"] != nil {
		t.Errorf("comment+post leaks a secret or failed: %v %v", c, err)
	}
	q, err := set.Schema("post", "query+top")
	req := q["required"].([]any)
	if err != nil || len(req) != 1 || req[0] != "min" {
		t.Errorf("query+top: %v %v", q, err)
	}
	for _, kind := range []string{"query+some", "+nope", "list+nope", "query+nope"} {
		if _, err := set.Schema("post", kind); err == nil {
			t.Errorf("%s accepted", kind)
		}
	}
}

func TestAccountColumns(t *testing.T) {
	for body, ok := range map[string]bool{
		"[[field]]\nname = \"display_name\"\ntype = \"string\"\nlength = 60\npublic = true\n":       true,
		"[[field]]\nname = \"email\"\ntype = \"string\"\nlength = 60\n":                             false,
		"[[field]]\nname = \"team_id\"\ntype = \"ref\"\nmodel = \"team\"\n":                         false,
		"[[field]]\nname = \"nick\"\ntype = \"string\"\nlength = 9\npublic = true\nunique = true\n": false,
		"[[field]]\nname = \"bio\"\ntype = \"text\"\nrequired = true\n":                             false,
		"color = 1\n": false,
	} {
		if _, err := ParseAccount([]byte(body)); (err == nil) != ok {
			t.Errorf("%q: err = %v", body, err)
		}
	}
	root := t.TempDir()
	dir := filepath.Join(root, "contract", "models")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "note.toml"), []byte("model = \"note\"\ntable = \"notes\"\nkey = \"uuid\"\n\n[[field]]\nname = \"author_id\"\ntype = \"ref\"\nmodel = \"account\"\nrequired = true\n"), 0o644)
	set, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Schema("note", "+author"); err == nil {
		t.Error("author relation accepted without a public account field")
	}
	os.WriteFile(filepath.Join(root, "contract", "account.toml"), []byte("[[field]]\nname = \"display_name\"\ntype = \"string\"\nlength = 60\npublic = true\n\n[[field]]\nname = \"phone\"\ntype = \"string\"\nlength = 20\n"), 0o644)
	if set, err = Load(root); err != nil {
		t.Fatal(err)
	}
	s, err := set.Schema("note", "+author")
	if err != nil {
		t.Fatal(err)
	}
	props := s["properties"].(map[string]any)["author"].(map[string]any)["properties"].(map[string]any)
	if props["display_name"] == nil || props["phone"] != nil || props["email"] != nil {
		t.Errorf("author shows %v", props)
	}
}
