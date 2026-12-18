package project

import (
	"os"
	"path/filepath"
	"testing"
)

func load(t *testing.T, body string) error {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "seha.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(root)
	return err
}

func TestLocale(t *testing.T) {
	for body, ok := range map[string]bool{
		"[project]\nname = \"a\"\nlang = \"go\"\n":                     true,
		"[project]\nname = \"a\"\nlang = \"go\"\nlocale = \"fr\"\n":    true,
		"[project]\nname = \"a\"\nlang = \"go\"\nlocale = \"en\"\n":    true,
		"[project]\nname = \"a\"\nlang = \"go\"\nlocale = \"de\"\n":    false,
		"[project]\nname = \"a\"\nlang = \"go\"\nlocale = \"fr_FR\"\n": false,
		"[project]\nname = \"a\"\nlang = \"go\"\nlocal = \"fr\"\n":     false,
	} {
		if err := load(t, body); (err == nil) != ok {
			t.Errorf("%q: %v", body, err)
		}
	}
}
