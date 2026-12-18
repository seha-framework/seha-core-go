package model

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/strata"

	"github.com/seha-framework/seha-core-go/internal/repotest"
)

// The generated strata compile with the strata engine of this core.
func TestStratumCompiles(t *testing.T) {
	repotest.Root(t)
	base := filepath.Join("..", "..", "..", "spec", "conformance", "models", "serial_and_refs")
	set, err := Load(base)
	if err != nil {
		t.Skip(err)
	}
	root := t.TempDir()
	for i, name := range []string{"board", "topic"} {
		id := "20261217_00000" + string(rune('0'+i)) + "_create_" + set[name].Table
		dir := filepath.Join(root, "data", "strata", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "strata.toml"), []byte(set.StratumTOML(name, id)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	all, err := strata.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, driver := range []string{"postgres", "sqlite"} {
		d, err := data.DialectFor(driver)
		if err != nil {
			t.Fatal(err)
		}
		var up []string
		for _, s := range all {
			p, err := s.Compile(d)
			if err != nil {
				t.Fatal(driver, err)
			}
			up = append(up, p.Up...)
		}
		sql := strings.Join(up, "\n")
		for _, want := range []string{`REFERENCES "boards" ("id") ON DELETE CASCADE`, `REFERENCES "board_topics" ("id") ON DELETE SET NULL`, `"name"`} {
			if !strings.Contains(sql, want) {
				t.Errorf("%s: missing %s in\n%s", driver, want, sql)
			}
		}
	}
}

func TestCheckStrata(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	model := "model = \"note\"\ntimestamps = true\n[[field]]\nname = \"title\"\ntype = \"string\"\nlength = 80\nrequired = true\n"
	write("contract/models/note.toml", model)
	set, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	const id = "20261217_000000_create_notes"
	write("data/strata/"+id+"/strata.toml", set.StratumTOML("note", id))
	check := func() error {
		set, err := Load(root)
		if err != nil {
			t.Fatal(err)
		}
		all, err := strata.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		return set.CheckStrata(all)
	}
	if err := check(); err != nil {
		t.Fatalf("generated stratum disagrees: %v", err)
	}
	write("contract/models/note.toml", model+"[[field]]\nname = \"pinned\"\ntype = \"bool\"\n")
	if err := check(); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Errorf("new field without stratum: %v", err)
	}
	write("data/strata/20261217_000001_add_pinned/strata.toml", "id = \"20261217_000001_add_pinned\"\nreversible = true\n\n[[op]]\nadd_column = \"notes\"\ncolumn = { name = \"pinned\", type = \"boolean\", nullable = true }\n")
	if err := check(); err != nil {
		t.Errorf("after add_column: %v", err)
	}
	write("contract/models/note.toml", model+"[[field]]\nname = \"pinned\"\ntype = \"bool\"\nrequired = true\n")
	if err := check(); err == nil {
		t.Error("nullable column accepted for a required field")
	}
	write("data/strata/20261217_000001_add_pinned/up.sqlite.sql", "ALTER TABLE notes ADD COLUMN pinned BOOLEAN;\n")
	if err := check(); err == nil || !strings.Contains(err.Error(), "verified_by") {
		t.Errorf("SQL stratum not reported: %v", err)
	}
	write("contract/models/note.toml", "verified_by = \"sql\"\n"+model)
	if err := check(); err != nil {
		t.Errorf("verified_by = sql: %v", err)
	}
}
