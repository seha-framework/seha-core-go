package cut

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/i18n"
)

type galleryCases struct {
	Comment string            `json:"comment"`
	Models  map[string]string `json:"models"`
	Order   []string          `json:"order"`
	Routes  []galleryRoute    `json:"routes"`
	Files   map[string]string `json:"files"`
}

type galleryRoute struct {
	ID       string   `json:"id"`
	Method   string   `json:"method"`
	Path     string   `json:"path"`
	Access   string   `json:"access"`
	Scopes   []string `json:"scopes,omitempty"`
	View     string   `json:"view,omitempty"`
	Redirect string   `json:"redirect,omitempty"`
}

// galleryNeutral lists the generated files that are the same in every core.
func galleryNeutral(root string) (map[string]string, error) {
	out := map[string]string{}
	for _, dir := range []string{"app/views", "public"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if filepath.Ext(rel) != ".matcho" && filepath.Ext(rel) != ".css" {
				return nil
			}
			b, err := os.ReadFile(p)
			out[rel] = string(b)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	schemas, err := filepath.Glob(filepath.Join(root, "contract", "schemas", "gallery.*.json"))
	if err != nil {
		return nil, err
	}
	for _, p := range schemas {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		out["contract/schemas/"+filepath.Base(p)] = string(b)
	}
	return out, nil
}

func TestGalleryShared(t *testing.T) {
	path := filepath.Join("..", "..", "..", "spec", "conformance", "gallery", "cases.json")
	write := os.Getenv("SEHA_WRITE_CASES") == "1"
	var c galleryCases
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
	} else if !write {
		t.Skip("spec/conformance/gallery not found")
	}
	i18n.SetLocale("en")
	root := t.TempDir()
	put := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("go.mod", "module demo\n")
	put("seha.toml", "[project]\nname = \"demo\"\n[ui]\nkind = \"matcho\"\n")
	put("app/handlers/handlers.go", "package handlers\n\nimport \"github.com/seha-framework/seha-core-go/kernel\"\n\nfunc Register(k *kernel.Kernel) {\n\t_ = k\n}\n")
	put("contract/routes.toml", "")
	if write {
		c.Comment = "Shared case for lode cut gallery. Each core writes models/<name>.toml into contract/models/, runs the gallery generator for each name of order, then must produce these routes and, byte for byte, these files (English texts). Written by the Go core: go test ./cut -run TestGalleryShared, SEHA_WRITE_CASES=1 rewrites it."
		c.Order = []string{"post", "member"}
		specs := map[string][]string{
			"post":   {"title:string:120:required", "body:text", "done:bool", "kind:enum:note|task", "rank:int:0..100"},
			"member": {"name:string:80:required", "pin:string:40:secret"},
		}
		c.Models = map[string]string{}
		for _, name := range c.Order {
			if _, err := Model(root, name, specs[name], time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(root, "contract", "models", name+".toml"))
			if err != nil {
				t.Fatal(err)
			}
			c.Models[name] = string(b)
		}
	} else {
		for name, body := range c.Models {
			put("contract/models/"+name+".toml", body)
		}
	}
	for _, name := range c.Order {
		if _, err := Gallery(root, name); err != nil {
			t.Fatal(err)
		}
	}
	ct, err := contract.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	var routes []galleryRoute
	for _, r := range ct.Routes {
		if r.ID[:8] != "gallery." && r.ID[:8] != "gallery_" {
			continue
		}
		routes = append(routes, galleryRoute{ID: r.ID, Method: r.Method, Path: r.Path, Access: r.Access,
			Scopes: slices.Clone(r.Scopes), View: r.View, Redirect: r.Redirect})
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].ID < routes[j].ID })
	files, err := galleryNeutral(root)
	if err != nil {
		t.Fatal(err)
	}
	if write {
		c.Routes, c.Files = routes, files
		os.MkdirAll(filepath.Dir(path), 0o755)
		raw, _ := json.MarshalIndent(c, "", " ")
		if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, _ := json.MarshalIndent(routes, "", " ")
	want, _ := json.MarshalIndent(c.Routes, "", " ")
	if string(got) != string(want) {
		t.Errorf("routes:\n%s\nwant:\n%s", got, want)
	}
	for rel, body := range c.Files {
		if files[rel] != body {
			t.Errorf("%s:\n%s\nwant:\n%s", rel, files[rel], body)
		}
	}
	for rel := range files {
		if _, ok := c.Files[rel]; !ok {
			t.Errorf("unexpected file %s", rel)
		}
	}
}
