package i18n

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"testing"
)

var verb = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z%]`)

func TestCatalogueVerbs(t *testing.T) {
	for k, v := range catalogs["fr"] {
		if !slices.Equal(verb.FindAllString(k, -1), verb.FindAllString(v, -1)) {
			t.Errorf("format verbs differ:\n  %q\n  %q", k, v)
		}
	}
}

// The catalogue is shared by every core; spec/i18n/fr.json is the source.
func TestCatalogueMatchesSpec(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Dir(file)
	for d := dir; d != filepath.Dir(d); d = filepath.Dir(d) {
		src, err := os.ReadFile(filepath.Join(d, "spec", "i18n", "fr.json"))
		if err != nil {
			continue
		}
		var a, b map[string]string
		if json.Unmarshal(src, &a) != nil || json.Unmarshal(frJSON, &b) != nil || !bytes.Equal(src, frJSON) {
			t.Fatalf("fr.json differs from %s: run spec/i18n/sync.py", filepath.Join(d, "spec", "i18n", "fr.json"))
		}
		return
	}
	t.Skip("spec/i18n not found (separate repository)")
}

func TestTranslate(t *testing.T) {
	defer SetLocale("en")
	catalogs["fr"]["test %d"] = "essai %d"
	defer delete(catalogs["fr"], "test %d")
	if Sprintf("test %d", 1) != "test 1" {
		t.Error("English must be the default")
	}
	SetLocale("fr_FR.UTF-8")
	if Locale() != "fr" || Sprintf("test %d", 2) != "essai 2" || T("not in catalogue") != "not in catalogue" {
		t.Errorf("French: %q", Sprintf("test %d", 2))
	}
	SetLocale("de")
	if Locale() != "en" {
		t.Error("unsupported locale must fall back to English")
	}
	err := Sentinel("test %d")
	SetLocale("fr")
	if err.Error() != "essai %d" {
		t.Errorf("sentinel not translated when shown: %q", err)
	}
}

func TestProject(t *testing.T) {
	t.Setenv("SEHA_LOCALE", "")
	root := t.TempDir()
	if Project(root) != "en" {
		t.Error("no seha.toml: English")
	}
	os.WriteFile(filepath.Join(root, "seha.toml"), []byte("[project]\nname = \"x\"\nlocale = \"fr\"\n\n[ui]\nlocale = \"en\"\n"), 0o644)
	if Project(root) != "fr" {
		t.Error("[project] locale ignored")
	}
	t.Setenv("SEHA_LOCALE", "en")
	if Project(root) != "en" {
		t.Error("SEHA_LOCALE must win")
	}
}
