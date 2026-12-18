package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The shared cases of spec/conformance/models. SEHA_WRITE_MODEL_CASES=1
// writes the expected files from this core.
func TestConformance(t *testing.T) {
	base := filepath.Join("..", "..", "..", "spec", "conformance", "models")
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Skip("conformance cases not found:", err)
	}
	write := os.Getenv("SEHA_WRITE_MODEL_CASES") == "1"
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
		raw, err := os.ReadFile(filepath.Join(dir, "case.json"))
		if err != nil || json.Unmarshal(raw, &c) != nil {
			t.Fatalf("%s: case.json: %v", e.Name(), err)
		}
		set, err := Load(dir)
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
		got := map[string]string{}
		for _, name := range set.names() {
			for _, kind := range Kinds {
				s, err := set.Schema(name, kind)
				if err != nil {
					t.Fatal(err)
				}
				b, err := Canonical(s)
				if err != nil {
					t.Fatal(err)
				}
				got[strings.Replace(Ref(name, kind), ":", ".", 1)+".json"] = string(b)
			}
			got["stratum."+name+".toml"] = set.StratumTOML(name, "20261217_000000_create_"+set[name].Table)
		}
		exp := filepath.Join(dir, "expected")
		if write {
			if err := os.MkdirAll(exp, 0o755); err != nil {
				t.Fatal(err)
			}
			for f, body := range got {
				if err := os.WriteFile(filepath.Join(exp, f), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			continue
		}
		files, _ := os.ReadDir(exp)
		if len(files) != len(got) {
			t.Errorf("%s: %d expected files, %d derived", e.Name(), len(files), len(got))
		}
		for f, body := range got {
			want, err := os.ReadFile(filepath.Join(exp, f))
			if err != nil || string(want) != body {
				t.Errorf("%s/%s:\n got %s\nwant %s", e.Name(), f, body, want)
			}
		}
	}
	if n == 0 {
		t.Fatal("no case")
	}
}
