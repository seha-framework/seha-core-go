package cut

import (
	"encoding/json"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/model"

	"github.com/seha-framework/seha-core-go/internal/repotest"
)

func TestCutModel(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	files, err := Model(root, "post", []string{"title:string:120:required", "status:enum:draft|published", "views:int:0..100", "author_id:ref:account:readonly", "body:text"}, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"contract/models/post.toml", "data/strata/20261217_010203_create_posts/strata.toml", "app/models/post.go"}
	if strings.Join(files, ",") != strings.Join(want, ",") {
		t.Fatalf("files %v", files)
	}
	src, err := os.ReadFile(filepath.Join(root, "app", "models", "post.go"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "post.go", src, 0); err != nil {
		t.Fatalf("generated Go does not parse: %v\n%s", err, src)
	}
	if formatted, err := format.Source(src); err != nil || string(formatted) != string(src) {
		t.Errorf("generated Go is not gofmt-clean:\n%s", src)
	}
	for _, line := range []string{"Title     string", "Views     *int64", "AuthorID  *string"} {
		if !strings.Contains(string(src), line) {
			t.Errorf("missing %s in\n%s", line, src)
		}
	}
	set, err := model.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if s := StaleModels(root, set); len(s) != 0 {
		t.Fatalf("fresh code reported stale: %v", s)
	}
	p := filepath.Join(root, "contract", "models", "post.toml")
	raw, _ := os.ReadFile(p)
	if err := os.WriteFile(p, append(raw, "\n[[field]]\nname = \"pinned\"\ntype = \"bool\"\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := StaleModels(root, set); len(s) != 1 {
		t.Fatalf("edited model not reported: %v", s)
	}
	if _, err := SyncModel(root, "post"); err != nil {
		t.Fatal(err)
	}
	if s := StaleModels(root, set); len(s) != 0 {
		t.Fatalf("after --sync: %v", s)
	}
	if _, err := Model(root, "post", []string{"x:bool"}, now); err == nil {
		t.Error("existing model overwritten")
	}
	if _, err := Model(root, "tag", []string{"name:string"}, now); err == nil {
		t.Error("string without length accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "contract", "models", "tag.toml")); err == nil {
		t.Error("refused model left a file")
	}
}

func TestCutController(t *testing.T) {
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
	write("go.mod", "module demo\n")
	write("seha.toml", "[project]\nname = \"demo\"\n[ui]\nkind = \"matcho\"\n")
	write("contract/routes.toml", "")
	if _, err := Model(root, "post", []string{"title:string:120:required", "secret_note:string:40:secret"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(root, "contract", "routes.toml"))
	if _, err := Controller(root, ControllerSpec{Name: "ghosts"}); err == nil {
		t.Fatal("unknown model accepted")
	}
	if after, _ := os.ReadFile(filepath.Join(root, "contract", "routes.toml")); string(after) != string(before) {
		t.Fatal("refused cut left changes")
	}
	files, err := Controller(root, ControllerSpec{Name: "posts", Page: true, Actions: []string{"index", "show", "update", "delete"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "contract/routes.toml,app/controllers/controllers.go,app/controllers/posts.go,app/views/posts/index.matcho,app/views/posts/show.matcho,app/views/posts/update.matcho,app/views/posts/delete.matcho"
	if strings.Join(files, ",") != want {
		t.Fatalf("files %v", files)
	}
	for _, f := range []string{"controllers.go", "posts.go"} {
		src, _ := os.ReadFile(filepath.Join(root, "app", "controllers", f))
		if formatted, err := format.Source(src); err != nil || string(formatted) != string(src) {
			t.Errorf("%s is not gofmt-clean:\n%s", f, src)
		}
	}
	show, _ := os.ReadFile(filepath.Join(root, "app", "views", "posts", "show.matcho"))
	if strings.Contains(string(show), "secret_note }") || !strings.Contains(string(show), `type="password" name="secret_note">`) {
		t.Errorf("secret field shown or prefilled:\n%s", show)
	}
	if _, err := Controller(root, ControllerSpec{Name: "posts"}); err == nil {
		t.Error("second resource with the same name accepted")
	}
}

// The views of spec/conformance/cut, written by every core's cut controller.
// SEHA_WRITE_CUT_CASES=1 writes them.
func TestCutViewConformance(t *testing.T) {
	repotest.Root(t)
	dir := filepath.Join("..", "..", "..", "spec", "conformance", "cut")
	set, err := model.Load(dir)
	if err != nil {
		t.Skip("cases not found:", err)
	}
	s := ControllerSpec{Name: "posts", Path: "/posts", Page: true}
	want := map[string]bool{}
	for _, a := range []string{"index", "show", "create", "update", "delete"} {
		want[a] = true
	}
	for a := range want {
		got := pageView(s, set["post"], a, want)
		p := filepath.Join(dir, "expected", a+".matcho")
		if os.Getenv("SEHA_WRITE_CUT_CASES") == "1" {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if b, err := os.ReadFile(p); err != nil || string(b) != got {
			t.Errorf("%s differs", p)
		}
	}
}

// The model file and first stratum of spec/conformance/cut/case.json, written
// by every core's cut model. SEHA_WRITE_CUT_CASES=1 writes them.
func TestCutModelConformance(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "spec", "conformance", "cut")
	raw, err := os.ReadFile(filepath.Join(dir, "case.json"))
	if err != nil {
		t.Skip("cases not found:", err)
	}
	var c struct {
		Model  string   `json:"model"`
		Fields []string `json:"fields"`
		Now    string   `json:"now"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	now, _ := time.Parse(time.RFC3339, c.Now)
	root := t.TempDir()
	files, err := Model(root, c.Model, c.Fields, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files[:2] {
		got, _ := os.ReadFile(filepath.Join(root, f))
		p := filepath.Join(dir, "expected", filepath.Base(f))
		if os.Getenv("SEHA_WRITE_CUT_CASES") == "1" {
			if err := os.WriteFile(p, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if want, err := os.ReadFile(p); err != nil || string(want) != string(got) {
			t.Errorf("%s differs", p)
		}
	}
}

func TestCutGallery(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module demo\n")
	write("seha.toml", "[project]\nname = \"demo\"\n[ui]\nkind = \"matcho\"\n")
	write("app/handlers/handlers.go", "package handlers\n\nimport \"github.com/seha-framework/seha-core-go/kernel\"\n\nfunc Register(k *kernel.Kernel) {\n\t_ = k\n}\n")
	write("contract/routes.toml", "")
	if _, err := Model(root, "post", []string{"title:string:120:required", "body:text"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := Model(root, "member", []string{"name:string:80:required", "pin:string:40:secret"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := Gallery(root, "ghost"); err == nil {
		t.Fatal("unknown model accepted")
	}
	files, err := Gallery(root, "post")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(files, ","), "app/views/gallery_posts/index.matcho") || !strings.Contains(strings.Join(files, ","), "public/gallery.css") {
		t.Errorf("files %v", files)
	}
	routes, _ := os.ReadFile(filepath.Join(root, "contract", "routes.toml"))
	for _, s := range []string{`path    = "/gallery/posts"`, `index = ["gallery_post:read"]`, `delete = ["gallery_post:write"]`} {
		if !strings.Contains(string(routes), s) {
			t.Errorf("routes.toml lacks %s:\n%s", s, routes)
		}
	}
	c, err := contract.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"gallery_posts.index", "gallery_posts.show", "gallery_posts.create", "gallery_posts.update", "gallery_posts.delete"} {
		r := c.ByID(id)
		if r == nil || r.Access != contract.AccessScope || len(r.Scopes) != 1 {
			t.Errorf("%s: %+v", id, r)
		}
	}
	// A secret field cannot be written by the default actions: read and delete only.
	if _, err := Gallery(root, "member"); err != nil {
		t.Fatal(err)
	}
	if c, _ = contract.Load(root); c.ByID("gallery_members.create") != nil || c.ByID("gallery_members.index") == nil {
		t.Error("member gallery actions")
	}
	show, _ := os.ReadFile(filepath.Join(root, "app", "views", "gallery_members", "show.matcho"))
	if strings.Contains(string(show), "pin") {
		t.Errorf("secret field in view:\n%s", show)
	}
	if _, err := Gallery(root, "post"); err == nil {
		t.Error("second gallery for the same model accepted")
	}
	reg, _ := os.ReadFile(filepath.Join(root, "app", "handlers", "handlers.go"))
	if strings.Count(string(reg), "GallerySignInSend") != 1 || strings.Count(string(reg), "GallerySignOut") != 1 {
		t.Errorf("registry:\n%s", reg)
	}
	home, _ := os.ReadFile(filepath.Join(root, "app", "views", "gallery", "home.matcho"))
	if !strings.Contains(string(home), `href="/gallery/posts"`) || !strings.Contains(string(home), `href="/gallery/members"`) {
		t.Errorf("home:\n%s", home)
	}
	if r := c.ByID("gallery.sign_in_send"); r == nil || r.Rate == nil {
		t.Errorf("sign-in route %+v", r)
	}
}
