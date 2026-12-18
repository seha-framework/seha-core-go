package strata

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
)

const accounts = `id = "20261215_100000_create_accounts"
description = "accounts"
reversible = true

[[op]]
create_table = "accounts"
columns = [
  { name = "id", type = "uuid", primary = true },
  { name = "email", type = "string", length = 254, unique = true },
  { name = "disabled", type = "boolean", default = false },
  { name = "created_at", type = "timestamp", default = "now" },
]

[[op]]
create_index = "accounts_created_idx"
table = "accounts"
keys = ["created_at"]
`

const notes = `id = "20261215_110000_add_notes"
reversible = true

[[op]]
create_table = "notes"
columns = [
  { name = "id", type = "uuid", primary = true },
  { name = "owner", type = "uuid", references = "accounts.id" },
  { name = "body", type = "text", nullable = true },
]

[[op]]
add_column = "accounts"
column = { name = "nickname", type = "string", length = 40, nullable = true }
`

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		p := filepath.Join(root, Dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func engine(t *testing.T, root string) *Engine {
	t.Helper()
	st, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := data.Open(root, config.Database{Driver: "sqlite", URL: "sqlite:var/test.sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &Engine{DB: db, Strata: st}
}

func TestLayLiftCycle(t *testing.T) {
	root := project(t, map[string]string{
		"20261215_100000_create_accounts/strata.toml": accounts,
		"20261215_110000_add_notes/strata.toml":       notes,
	})
	e := engine(t, root)
	ctx := context.Background()

	steps, err := e.Lay(ctx, "", true)
	if err != nil || len(steps) != 2 {
		t.Fatalf("dry run: %v %v", steps, err)
	}
	if !strings.Contains(steps[0].SQL[0], `"email" TEXT CHECK (length("email") <= 254) NOT NULL UNIQUE`) {
		t.Errorf("compiled SQL: %s", steps[0].SQL[0])
	}
	if st, _ := e.Status(ctx); st[0].Applied != nil {
		t.Fatal("dry run applied something")
	}

	if _, err := e.Lay(ctx, "20261215_100000_create_accounts", false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Lay(ctx, "", false); err != nil {
		t.Fatal(err)
	}
	st, _ := e.Status(ctx)
	if st[0].Applied == nil || st[1].Applied == nil || st[0].Applied.Batch != 1 || st[1].Applied.Batch != 2 {
		t.Fatalf("status: %+v %+v", st[0].Applied, st[1].Applied)
	}
	if again, _ := e.Lay(ctx, "", false); len(again) != 0 {
		t.Error("lay is not idempotent")
	}

	if _, err := e.Lift(ctx, LiftOptions{Batch: true}); err != nil {
		t.Fatal(err)
	}
	st, _ = e.Status(ctx)
	if st[0].Applied == nil || st[1].Applied != nil {
		t.Fatal("lift --batch reverted the wrong strata")
	}
	if _, err := e.Lift(ctx, LiftOptions{Steps: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Lay(ctx, "", false); err != nil {
		t.Fatalf("re-lay after full lift: %v", err)
	}
}

func TestChecksumAndMissing(t *testing.T) {
	root := project(t, map[string]string{"20261215_100000_create_accounts/strata.toml": accounts})
	e := engine(t, root)
	ctx := context.Background()
	if _, err := e.Lay(ctx, "", false); err != nil {
		t.Fatal(err)
	}

	p := filepath.Join(root, Dir, "20261215_100000_create_accounts", "strata.toml")
	os.WriteFile(p, []byte(accounts+"\n# edited\n"), 0o644)
	e.Strata, _ = Load(root)
	if _, err := e.Lay(ctx, "", false); !errors.Is(err, ErrChecksum) {
		t.Errorf("modified stratum: %v", err)
	}

	os.RemoveAll(filepath.Dir(p))
	e.Strata, _ = Load(root)
	if _, err := e.Lay(ctx, "", false); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("missing stratum: %v", err)
	}
}

func TestFailedStratumRollsBack(t *testing.T) {
	root := project(t, map[string]string{
		"20261215_100000_create_accounts/strata.toml": accounts,
		"20261215_120000_broken/strata.toml":          "id = \"20261215_120000_broken\"\n",
		"20261215_120000_broken/up.sqlite.sql":        "CREATE TABLE half (id INTEGER PRIMARY KEY);\nINSERT INTO nowhere VALUES (1);\n",
	})
	e := engine(t, root)
	ctx := context.Background()
	if _, err := e.Lay(ctx, "", false); err == nil {
		t.Fatal("broken stratum applied")
	}
	st, _ := e.Status(ctx)
	if st[0].Applied == nil || st[1].Applied != nil {
		t.Fatal("history is wrong after a failure")
	}
	var n int
	e.DB.One(ctx, data.SQL(`SELECT count(*) FROM sqlite_master WHERE name = 'half'`), &n)
	if n != 0 {
		t.Error("partial DDL was kept")
	}
	if _, err := e.Lift(ctx, LiftOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestIrreversible(t *testing.T) {
	root := project(t, map[string]string{
		"20261215_100000_create_accounts/strata.toml": accounts,
		"20261215_130000_drop/strata.toml":            "id = \"20261215_130000_drop\"\nreversible = true\n\n[[op]]\ndrop_table = \"accounts\"\n",
	})
	e := engine(t, root)
	ctx := context.Background()
	if _, err := e.Lay(ctx, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Lift(ctx, LiftOptions{}); err == nil || !strings.Contains(err.Error(), "not reversible") {
		t.Errorf("drop_table without columns reverted: %v", err)
	}
}

func TestLoadRefusals(t *testing.T) {
	cases := map[string]map[string]string{
		"bad dir name":  {"create_accounts/strata.toml": accounts},
		"id mismatch":   {"20261215_100001_create_accounts/strata.toml": accounts},
		"unknown key":   {"20261215_100000_x/strata.toml": "id = \"20261215_100000_x\"\nrevertible = true\n[[op]]\ndrop_table = \"a\"\n"},
		"stray file":    {"20261215_100000_create_accounts/strata.toml": accounts, "20261215_100000_create_accounts/notes.txt": "x"},
		"no operations": {"20261215_100000_x/strata.toml": "id = \"20261215_100000_x\"\n"},
	}
	for name, files := range cases {
		if _, err := Load(project(t, files)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCompileRefusals(t *testing.T) {
	d := testDialect(t)
	cases := map[string]Op{
		"two verbs":           {CreateTable: "a", DropTable: "b"},
		"injected table":      {CreateTable: `a"; DROP TABLE x; --`, Columns: []data.Column{{Name: "id", Type: "uuid", Primary: true}}},
		"no primary key":      {CreateTable: "a", Columns: []data.Column{{Name: "x", Type: "text"}}},
		"string no length":    {CreateTable: "a", Columns: []data.Column{{Name: "id", Type: "string", Primary: true}}},
		"bad reference":       {CreateTable: "a", Columns: []data.Column{{Name: "id", Type: "uuid", Primary: true, References: "x"}}},
		"not null no default": {AddColumn: "a", Column: &data.Column{Name: "x", Type: "text"}},
		"collection on SQL":   {CreateCollection: "a"},
	}
	for name, op := range cases {
		if _, _, err := compileOp(d, op); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	up, _, err := compileOp(d, Op{CreateTable: "a", Columns: []data.Column{{Name: "id", Type: "uuid", Primary: true}, {Name: "label", Type: "text", Default: "it's"}}})
	if err != nil || !strings.Contains(up[0], `DEFAULT 'it''s'`) {
		t.Errorf("default escaping: %v %v", up, err)
	}
}

func testDialect(t *testing.T) data.Dialect {
	db, err := data.Open(t.TempDir(), config.Database{Driver: "sqlite", URL: "sqlite::memory:"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db.Dialect()
}

func TestSplitSQL(t *testing.T) {
	got := SplitSQL("CREATE TABLE a (x text DEFAULT ';');\n-- note; here\nINSERT INTO a VALUES ('b;c');\n")
	if len(got) != 2 || !strings.HasSuffix(got[1], "('b;c')") {
		t.Errorf("%q", got)
	}
}
