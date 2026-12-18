package matcho

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/seha-framework/seha-core-go/model"
	"github.com/seha-framework/seha-core-go/schema"
	"github.com/seha-framework/seha-core-go/strictjson"

	"github.com/seha-framework/seha-core-go/internal/repotest"
)

// TestConformance runs the cases shared by every core.
func TestConformance(t *testing.T) {
	repotest.Root(t)
	root := filepath.Join("..", "..", "..", "spec", "conformance", "views")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no case")
	}
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		t.Run(e.Name(), func(t *testing.T) { runCase(t, dir) })
	}
}

func runCase(t *testing.T, dir string) {
	var meta struct {
		View   string `json:"view"`
		CSRF   string `json:"csrf"`
		Fails  string `json:"fails"`
		Output string `json:"output"`
		Input  string `json:"input"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "case.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	models, err := model.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	set, err := LoadModels(filepath.Join(dir, "views"), models)
	if meta.Fails == "compile" {
		if err == nil {
			t.Fatal("compiled, want a refusal")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	load := func(name string) *schema.Schema {
		if name == "" {
			return nil
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		s, err := schema.Compile(b)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if meta.Output != "" || meta.Input != "" {
		err := set.Check(meta.View, []Use{{Output: load(meta.Output), Input: load(meta.Input)}})
		if meta.Fails == "check" {
			if err == nil {
				t.Fatal("check passed, want a refusal")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err = os.ReadFile(filepath.Join(dir, "data.json"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := strictjson.Parse(raw, 64)
	if err != nil {
		t.Fatal(err)
	}
	got, err := set.Render(meta.View, v.(map[string]any), meta.CSRF)
	if meta.Fails == "render" {
		if err == nil {
			t.Fatalf("rendered %q, want an error", got)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(dir, "expected.html"))
	if err != nil {
		t.Fatalf("%v; rendered:\n%s", err, got)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}
