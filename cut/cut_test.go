package cut_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/cut"
	"github.com/seha-framework/seha-core-go/internal/fixture"
)

const registerSrc = `package handlers

import "github.com/seha-framework/seha-core-go/kernel"

func Register(k *kernel.Kernel) {
	k.Handle("system.health", Health)
}
`

func project(t *testing.T, manifest string) string {
	root := fixture.Write(t, map[string]string{
		"seha.toml":                manifest,
		"app/handlers/handlers.go": registerSrc,
	})
	return root
}

func TestRouteGo(t *testing.T) {
	root := project(t, "[project]\nname = \"demo\"\nlang = \"go\"\n")
	files, err := cut.Route(root, cut.Spec{ID: "invoices.create", Method: "post", Path: "/v1/invoices", Access: "scope", Scopes: []string{"invoices:write"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 5 {
		t.Errorf("files: %v", files)
	}
	c, err := contract.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	r := c.ByID("invoices.create")
	if r == nil || r.Input == nil || r.Access != "scope" || r.Status != 201 {
		t.Fatalf("route: %+v", r)
	}
	reg, _ := os.ReadFile(filepath.Join(root, "app/handlers/handlers.go"))
	if !strings.Contains(string(reg), "\tk.Handle(\"system.health\", Health)\n\tk.Handle(\"invoices.create\", InvoicesCreate)\n}") {
		t.Errorf("register:\n%s", reg)
	}
	if _, err := os.Stat(filepath.Join(root, "app/handlers/invoices_create.go")); err != nil {
		t.Error(err)
	}

	// With a path parameter, on GET.
	if _, err := cut.Route(root, cut.Spec{ID: "invoices.show", Method: "GET", Path: "/v1/invoices/{id}", Access: "session"}); err != nil {
		t.Fatal(err)
	}
	if c, _ := contract.Load(root); c.ByID("invoices.show").Params["id"] != "uuid" {
		t.Error("param not declared")
	}
}

func TestRouteUndo(t *testing.T) {
	root := project(t, "[project]\nname = \"demo\"\nlang = \"go\"\n")
	before, _ := os.ReadFile(filepath.Join(root, "contract/routes.toml"))
	cases := []cut.Spec{
		{ID: "x.y", Method: "GET", Path: "/v1/x", Access: "public"},                         // no reason
		{ID: "x.z", Method: "GET", Path: "/v1/health", Access: "session"},                   // same path
		{ID: "x.w", Method: "GET", Path: "/v1/w", Access: "scope", Scopes: []string{"bad"}}, // bad scope
		{ID: "system.health", Method: "GET", Path: "/v1/h2", Access: "session"},             // exists
		{ID: "Bad", Method: "GET", Path: "/v1/b", Access: "session"},
	}
	for _, s := range cases {
		if _, err := cut.Route(root, s); err == nil {
			t.Errorf("%s accepted", s.ID)
		}
		after, _ := os.ReadFile(filepath.Join(root, "contract/routes.toml"))
		if string(after) != string(before) {
			t.Fatalf("%s: routes.toml not restored", s.ID)
		}
		if _, err := os.Stat(filepath.Join(root, "contract/schemas/"+s.ID+".out.json")); err == nil && s.ID != "system.health" {
			t.Errorf("%s: schema left behind", s.ID)
		}
	}
}

func TestRouteUnits(t *testing.T) {
	m := "[project]\nname = \"demo\"\nlang = \"go\"\n\n[[unit]]\nname = \"web\"\nlang = \"go\"\ngateway = true\n\n[[unit]]\nname = \"billing\"\nlang = \"php\"\n\n[[unit]]\nname = \"ml\"\nlang = \"python\"\n"
	root := project(t, m)
	files, err := cut.Route(root, cut.Spec{ID: "bills.create", Method: "POST", Path: "/v1/bills", Access: "session", Unit: "billing"})
	if err != nil {
		t.Fatal(err)
	}
	php, _ := os.ReadFile(filepath.Join(root, "units/billing/handlers/bills.create.php"))
	if !strings.Contains(string(php), "'op' => 'bills.create'") || !strings.Contains(string(php), "'schemas/bills.create.in.json'") {
		t.Errorf("php handler (%v):\n%s", files, php)
	}
	if _, err := cut.Route(root, cut.Spec{ID: "scores.show", Method: "GET", Path: "/v1/scores", Access: "session", Unit: "ml"}); err != nil {
		t.Fatal(err)
	}
	py, _ := os.ReadFile(filepath.Join(root, "units/ml/handlers/scores_show.py"))
	if !strings.Contains(string(py), `OP = "scores.show"`) || !strings.Contains(string(py), "INPUT = None") {
		t.Errorf("python handler:\n%s", py)
	}
	c, _ := contract.Load(root)
	if c.ByID("bills.create").Unit != "billing" {
		t.Error("unit not recorded")
	}
}

func TestPage(t *testing.T) {
	root := project(t, "[project]\nname = \"demo\"\nlang = \"go\"\n[ui]\nkind = \"matcho\"\n")
	if err := os.MkdirAll(filepath.Join(root, "app/views/layouts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "app/views/layouts/main.matcho"), []byte("<zone>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := cut.Page(root, cut.Spec{ID: "contact.new", Path: "/contact", Access: "public", Reason: "Contact form."})
	if err != nil || files[len(files)-1] != "app/views/contact/new.matcho" {
		t.Fatal(files, err)
	}
	files, err = cut.Page(root, cut.Spec{ID: "contact.send", Method: "post", Path: "/contact", Access: "public", Reason: "Contact form.",
		View: "contact/new", Redirect: "/"})
	if err != nil || strings.Contains(strings.Join(files, " "), ".matcho") {
		t.Fatal(files, err)
	}
	c, err := contract.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if r := c.ByID("contact.send"); r == nil || r.View != "contact/new" || r.Redirect != "/" || r.Status != 303 {
		t.Fatalf("%+v", r)
	}
	b, _ := os.ReadFile(filepath.Join(root, "app/views/contact/new.matcho"))
	if string(b) != "<use layout=\"main\">\n<h1>contact.new</h1>\n" {
		t.Fatalf("%q", b)
	}
	if _, err := cut.Page(root, cut.Spec{ID: "bad.page", Path: "/v1/x", Access: "public", Reason: "x"}); err == nil {
		t.Fatal("page under /v1/ accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "app/views/bad/page.matcho")); err == nil {
		t.Fatal("view left behind")
	}
}
