package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

type typedCases struct {
	Comment string            `json:"comment"`
	Models  map[string]string `json:"models"`
	Account string            `json:"account"`
	Want    map[string]struct {
		Digest string `json:"digest"`
		Shape  Shape  `json:"shape"`
	} `json:"want"`
}

var typedModels = map[string]string{
	"author":    "model      = \"author\"\ntable      = \"authors\"\nkey        = \"serial\"\ntimestamps = false\n\n[[field]]\nname = \"name\"\ntype = \"string\"\nlength = 80\nrequired = true\n\n[[field]]\nname = \"pin\"\ntype = \"string\"\nlength = 40\nsecret = true\n\n[[has]]\nname = \"posts\"\nmodel = \"blog_post\"\nby = \"author_id\"\nlimit = 5\n",
	"blog_post": "model      = \"blog_post\"\ntable      = \"blog_posts\"\nkey        = \"uuid\"\ntimestamps = true\n\n[[field]]\nname = \"title\"\ntype = \"string\"\nlength = 120\nrequired = true\n\n[[field]]\nname = \"body\"\ntype = \"text\"\n\n[[field]]\nname = \"done\"\ntype = \"bool\"\ndefault = false\n\n[[field]]\nname = \"kind\"\ntype = \"enum\"\nvalues = [\"note\", \"task\"]\n\n[[field]]\nname = \"rank\"\ntype = \"int\"\nmin = 0\nmax = 100\n\n[[field]]\nname = \"author_id\"\ntype = \"ref\"\nmodel = \"author\"\nrequired = true\n\n[[field]]\nname = \"published_at\"\ntype = \"timestamp\"\n\n[[field]]\nname = \"owner_id\"\ntype = \"ref\"\nmodel = \"account\"\n\n[[seam]]\nname = \"recent\"\nwhere = [{ field = \"done\", eq = false }, { field = \"rank\", ge = \"$min\" }, { field = \"created_at\", gt = \"$since\" }]\n\n[[seam]]\nname = \"among\"\nwhere = [{ field = \"kind\", in = \"$kinds\" }, { field = \"published_at\", null = false }]\n",
}

const typedAccount = "[[field]]\nname = \"display_name\"\ntype = \"string\"\nlength = 60\npublic = true\n\n[[field]]\nname = \"joined\"\ntype = \"timestamp\"\npublic = true\n\n[[field]]\nname = \"phone\"\ntype = \"string\"\nlength = 20\n"

func TestShapeShared(t *testing.T) {
	path := filepath.Join("..", "..", "..", "spec", "conformance", "typed", "cases.json")
	write := os.Getenv("SEHA_WRITE_CASES") == "1"
	var c typedCases
	if write {
		c.Comment = "Shared case for the typed model code (app/models/). Each core writes models/<name>.toml into contract/models/, loads the set, then must compute for each model this digest (SHA-256 of the file) and this shape: type name, table, and the fields of the generated code (key first, timestamps last; kind string, int, bool or time; optional = may be absent; hidden = secret, never serialised); the relations, sorted, absent until loaded (type of the target, many for [[has]], fields only for the account view: id then public fields); the seams, sorted, with their parameters (sorted, list for the in operator). The account text goes to contract/account.toml. Written by the Go core: go test ./model -run TestShapeShared, SEHA_WRITE_CASES=1 rewrites it."
		c.Models = typedModels
		c.Account = typedAccount
	} else {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Skip("spec/conformance/typed not found")
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "contract", "models"), 0o755)
	if err := os.WriteFile(filepath.Join(root, "contract", "account.toml"), []byte(c.Account), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range c.Models {
		if err := os.WriteFile(filepath.Join(root, "contract", "models", name+".toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	got := map[string]struct {
		Digest string `json:"digest"`
		Shape  Shape  `json:"shape"`
	}{}
	for _, n := range names {
		d, err := Digest(root, n)
		if err != nil {
			t.Fatal(err)
		}
		got[n] = struct {
			Digest string `json:"digest"`
			Shape  Shape  `json:"shape"`
		}{d, set.Shape(n)}
		if GoDigest([]byte(set.GoSource(n, d))) != d {
			t.Errorf("%s: digest line missing from the generated code", n)
		}
	}
	if write {
		c.Want = got
		raw, _ := json.MarshalIndent(c, "", " ")
		if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !reflect.DeepEqual(got, c.Want) {
		g, _ := json.MarshalIndent(got, "", " ")
		t.Errorf("got:\n%s", g)
	}
}
