package seed

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
)

type fakeHasher struct{}

func (fakeHasher) Hash(pw string) (string, error) { return "$argon2id$fake$" + pw, nil }

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for n, c := range files {
		p := filepath.Join(root, n)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(c), 0o644)
	}
	return root
}

const ore = `model = "account"
table = "accounts"

[fields]
id            = "uuid7()"
email         = "email()"
password_hash = "argon2id(random(24))"
role          = "pick(admin, member)"
created_at    = "date_between(-365d, now)"
updated_at    = "same(created_at)"
`

var base = map[string]string{
	"data/ore/account.toml":        ore,
	"data/deposits/reference.toml": "reference = true\ndepends = []\n\n[[records]]\ntable = \"roles\"\nvalues = { name = \"admin\" }\n\n[[records]]\ntable = \"roles\"\nvalues = { name = \"member\" }\n",
	"data/deposits/demo.toml":      "reference = false\ndepends = [\"reference\"]\n\n[[produce]]\nore = \"account\"\ncount = 5\n",
}

func db(t *testing.T) *data.DB {
	d, err := data.Open(t.TempDir(), config.Database{Driver: "sqlite", URL: "sqlite:var/t.sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	_, err = d.Exec(context.Background(), data.SQL(`CREATE TABLE roles (name TEXT PRIMARY KEY);
CREATE TABLE accounts (id TEXT PRIMARY KEY, email TEXT UNIQUE, password_hash TEXT, role TEXT, created_at TIMESTAMP, updated_at TIMESTAMP)`))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func dump(t *testing.T, d *data.DB) []string {
	var out []string
	d.All(context.Background(), data.SQL(`SELECT id, email, password_hash, role, created_at, updated_at FROM accounts ORDER BY email`), func(r *sql.Rows) error {
		var id, email, hash, role string
		var c, u time.Time
		r.Scan(&id, &email, &hash, &role, &c, &u)
		if !c.Equal(u) {
			t.Error("same(created_at) differs")
		}
		if !strings.HasPrefix(hash, "$argon2id$") || !strings.HasSuffix(email, "@example.org") {
			t.Errorf("row %s %s", email, hash)
		}
		out = append(out, id+email+role)
		return nil
	})
	return out
}

func TestRunOrderedAndReproducible(t *testing.T) {
	s, err := Load(project(t, base))
	if err != nil {
		t.Fatal(err)
	}
	deps, err := s.Order([]string{"demo"})
	if err != nil || len(deps) != 2 || deps[0].Name != "reference" {
		t.Fatalf("order: %v", err)
	}
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	var runs [][]string
	for range 2 {
		d := db(t)
		res, err := s.Run(context.Background(), d, deps, Options{Seed: 42, Hasher: fakeHasher{}, Now: now})
		if err != nil || res[1].Rows != 5 {
			t.Fatalf("%v %v", res, err)
		}
		runs = append(runs, dump(t, d))
	}
	if strings.Join(runs[0], "|") != strings.Join(runs[1], "|") || len(runs[0]) != 5 {
		t.Error("same seed produced different data")
	}
}

func TestProdOnlyReference(t *testing.T) {
	s, _ := Load(project(t, base))
	deps, _ := s.Order(nil)
	if _, err := s.Run(context.Background(), db(t), deps, Options{Prod: true, Hasher: fakeHasher{}}); err == nil {
		t.Fatal("demo deposit ran in prod")
	}
	ref, _ := s.Order([]string{"reference"})
	if _, err := s.Run(context.Background(), db(t), ref, Options{Prod: true}); err != nil {
		t.Errorf("reference refused in prod: %v", err)
	}
}

func TestFailureRollsBack(t *testing.T) {
	files := map[string]string{"data/deposits/bad.toml": "[[records]]\ntable = \"roles\"\nvalues = { name = \"a\" }\n\n[[records]]\ntable = \"roles\"\nvalues = { name = \"a\" }\n"}
	s, err := Load(project(t, files))
	if err != nil {
		t.Fatal(err)
	}
	d := db(t)
	deps, _ := s.Order(nil)
	if _, err := s.Run(context.Background(), d, deps, Options{}); err == nil {
		t.Fatal("duplicate key accepted")
	}
	var n int
	d.One(context.Background(), data.SQL(`SELECT count(*) FROM roles`), &n)
	if n != 0 {
		t.Error("partial deposit kept")
	}
}

func TestLoadRefusals(t *testing.T) {
	cases := map[string]map[string]string{
		"unknown generator": {"data/ore/a.toml": "table = \"a\"\n[fields]\nx = \"exec(rm)\"\n"},
		"injected column":   {"data/ore/a.toml": "table = \"a\"\n[fields]\n\"x; drop\" = \"uuid7()\"\n"},
		"injected table":    {"data/ore/a.toml": "table = \"a; drop\"\n[fields]\nx = \"uuid7()\"\n"},
		"same unknown":      {"data/ore/a.toml": "table = \"a\"\n[fields]\nx = \"same(y)\"\n"},
		"bad int":           {"data/ore/a.toml": "table = \"a\"\n[fields]\nx = \"int(5, 1)\"\n"},
		"unknown key":       {"data/deposits/d.toml": "referense = true\n"},
		"unknown ore":       {"data/deposits/d.toml": "[[produce]]\nore = \"ghost\"\ncount = 1\n"},
		"count too high":    {"data/ore/account.toml": ore, "data/deposits/d.toml": "[[produce]]\nore = \"account\"\ncount = 1000000\n"},
		"unknown depends":   {"data/deposits/d.toml": "depends = [\"x\"]\n"},
		"bad file name":     {"data/deposits/Demo Data.toml": ""},
	}
	for name, files := range cases {
		if _, err := Load(project(t, files)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s, _ := Load(project(t, map[string]string{
		"data/deposits/a.toml": "depends = [\"b\"]\n", "data/deposits/b.toml": "depends = [\"a\"]\n",
	}))
	if _, err := s.Order(nil); err == nil {
		t.Error("cycle accepted")
	}
}
