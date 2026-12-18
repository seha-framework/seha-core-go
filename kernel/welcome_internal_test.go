package kernel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/seha-framework/seha-core-go/internal/repotest"
)

func TestWelcomeConformance(t *testing.T) {
	repotest.Root(t)
	dirs, err := filepath.Glob("../../../spec/conformance/welcome/*")
	if err != nil || len(dirs) == 0 {
		t.Fatal("no welcome case")
	}
	for _, dir := range dirs {
		raw, err := os.ReadFile(filepath.Join(dir, "case.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		var routes []map[string]any
		for _, r := range m["routes"].([]any) {
			routes = append(routes, r.(map[string]any))
		}
		got, err := renderWelcome(welcomePage, welcomeContext(m["accept_language"].(string), m["project"].(string),
			m["addr"].(string), m["core"].(string), m["core_id"].(string), int(m["min_length"].(float64)),
			m["login"].(bool), m["signup"].(bool), routes))
		if err != nil {
			t.Fatal(err)
		}
		want, _ := os.ReadFile(filepath.Join(dir, "expected.html"))
		if got != string(want) {
			t.Errorf("%s: page differs", filepath.Base(dir))
		}
		if welcomeCSP != m["csp"] {
			t.Errorf("%s: csp differs", filepath.Base(dir))
		}
	}
}
