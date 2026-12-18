package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/seha-framework/seha-core-go/strata"
)

// The shared cases of spec/conformance/agree. SEHA_WRITE_AGREE_CASES=1
// writes the expected files from this core.
func TestAgreeConformance(t *testing.T) {
	base := filepath.Join("..", "..", "..", "spec", "conformance", "agree")
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Skip("cases not found:", err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n++
		dir := filepath.Join(base, e.Name())
		set, err := Load(dir)
		if err != nil {
			t.Fatal(e.Name(), err)
		}
		all, err := strata.Load(dir)
		if err != nil {
			t.Fatal(e.Name(), err)
		}
		got := set.Disagreements(all)
		if got == nil {
			got = []Disagreement{}
		}
		body, _ := json.Marshal(got)
		body = append(body, '\n')
		p := filepath.Join(dir, "expected.json")
		if os.Getenv("SEHA_WRITE_AGREE_CASES") == "1" {
			if err := os.WriteFile(p, body, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if want, err := os.ReadFile(p); err != nil || string(want) != string(body) {
			t.Errorf("%s: got %s", e.Name(), body)
		}
	}
	if n == 0 {
		t.Fatal("no case")
	}
}
