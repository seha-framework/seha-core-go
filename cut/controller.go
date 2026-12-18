package cut

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/model"
	"github.com/seha-framework/seha-core-go/project"
)

// ControllerSpec describes a resource to add to contract/routes.toml.
type ControllerSpec struct {
	Name        string
	Model       string   // default: Name without its final "s"
	Path        string   // default: /v1/<name>, or /<name> with Page
	Page        bool     // HTML pages instead of API routes
	Access      string   // default: session
	Reason      string   // public_reason
	WriteReason string   // public_write_reason
	Actions     []string // default: every action
	Scopes      map[string][]string
	// View writes the page of one action; nil uses the plain generated view.
	View func(s ControllerSpec, mo *model.Model, action string, want map[string]bool) string
}

// Controller adds a [[resource]] to the contract, then writes the controller
// of a Go project and, for pages, one view per action. Any error undoes every
// change.
func Controller(root string, s ControllerSpec) ([]string, error) {
	c, err := contract.Load(root)
	if err != nil {
		return nil, i18n.Errorf("contract must load before cutting: %w", err)
	}
	if s.Model == "" {
		s.Model = strings.TrimSuffix(s.Name, "s")
	}
	if c.Models[s.Model] == nil {
		return nil, i18n.Errorf("unknown model %q (lode cut model %s ...)", s.Model, s.Model)
	}
	if s.Path == "" {
		s.Path = "/v1/" + s.Name
		if s.Page {
			s.Path = "/" + s.Name
		}
	}
	if s.Access == "" {
		s.Access = contract.AccessSession
	}
	if len(s.Actions) == 0 {
		s.Actions = contract.Actions
	}
	m, err := project.Load(root)
	if err != nil {
		return nil, err
	}

	j := &journal{root: root, restored: map[string][]byte{}}
	ok := false
	defer func() {
		if !ok {
			j.undo()
		}
	}()
	var b strings.Builder
	fmt.Fprintf(&b, "\n[[resource]]\nname    = %q\nmodel   = %q\npath    = %q\naccess  = %q\n", s.Name, s.Model, s.Path, s.Access)
	if s.Reason != "" {
		fmt.Fprintf(&b, "public_reason = %q\n", s.Reason)
	}
	if s.WriteReason != "" {
		fmt.Fprintf(&b, "public_write_reason = %q\n", s.WriteReason)
	}
	q := make([]string, len(s.Actions))
	for i, a := range s.Actions {
		q[i] = fmt.Sprintf("%q", a)
	}
	fmt.Fprintf(&b, "actions = [%s]\n", strings.Join(q, ", "))
	if len(s.Scopes) > 0 {
		var parts []string
		declared := map[string]bool{}
		for _, a := range s.Actions {
			declared[a] = true
		}
		for _, a := range contract.Actions {
			if sc := s.Scopes[a]; len(sc) > 0 && declared[a] {
				qs := make([]string, len(sc))
				for i, x := range sc {
					qs[i] = fmt.Sprintf("%q", x)
				}
				parts = append(parts, fmt.Sprintf("%s = [%s]", a, strings.Join(qs, ", ")))
			}
		}
		fmt.Fprintf(&b, "scopes  = { %s }\n", strings.Join(parts, ", "))
	}
	old, err := os.ReadFile(j.path("contract/routes.toml"))
	if err != nil {
		return nil, err
	}
	if !bytes.HasSuffix(old, []byte("\n")) {
		old = append(old, '\n')
	}
	if err := j.rewrite("contract/routes.toml", append(old, b.String()...)); err != nil {
		return nil, err
	}
	files := []string{"contract/routes.toml"}
	if c, err = contract.Load(root); err != nil {
		return nil, err
	}

	if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
		reg := "app/controllers/controllers.go"
		if _, err := os.Stat(j.path(reg)); err != nil {
			if err := j.create(reg, []byte(goRegistry)); err != nil {
				return nil, err
			}
			files = append(files, reg)
		}
		rel := "app/controllers/" + s.Name + ".go"
		if err := j.create(rel, []byte(fmt.Sprintf(goController, s.Name, s.Model, s.Name))); err != nil {
			return nil, err
		}
		files = append(files, rel)
	}
	if s.Page && m.UI.Kind == "matcho" {
		want := map[string]bool{}
		for _, a := range s.Actions {
			want[a] = true
		}
		mo := c.Models[s.Model]
		for _, a := range contract.Actions {
			if !want[a] {
				continue
			}
			rel := "app/views/" + s.Name + "/" + a + ".matcho"
			view := pageView
			if s.View != nil {
				view = s.View
			}
			if err := j.create(rel, []byte(view(s, mo, a, want))); err != nil {
				return nil, err
			}
			files = append(files, rel)
		}
	}
	ok = true
	return files, nil
}

const goRegistry = `// Package controllers holds the actions of the resources declared in
// contract/routes.toml, one file per resource.
package controllers

import "github.com/seha-framework/seha-core-go/mvc"

var all = map[string]mvc.Controller{}

func register(resource string, c mvc.Controller) { all[resource] = c }

// All returns the controllers by resource name.
func All() map[string]mvc.Controller { return all }
`

const goController = `package controllers

import "github.com/seha-framework/seha-core-go/mvc"

// Actions of the %s resource. An action left out gets the default behaviour:
// the operation of the same name on the repository of model %s.
func init() {
	register(%q, mvc.Controller{})
}
`

// Where the values of a generated form come from.
const (
	emptyForm = iota
	rowValues
	formValues
)

// formFields writes one input per field of the create or update input.
func formFields(b *strings.Builder, mo *model.Model, from int) {
	for _, f := range mo.Fields {
		if f.Readonly {
			continue
		}
		typ := "text"
		switch {
		case f.Secret:
			typ = "password"
		case f.Type == "int":
			typ = "number"
		}
		val := ""
		switch {
		case f.Secret:
		case from == formValues:
			val = fmt.Sprintf(` value="{ form.values.%s }"`, f.Name)
		case from == rowValues:
			val = fmt.Sprintf(` value="{ %s }"`, f.Name)
		}
		fmt.Fprintf(b, "  <p><label>%s <input type=%q name=%q%s></label></p>\n", f.Name, typ, f.Name, val)
		if from == formValues {
			fmt.Fprintf(b, "  <if form.errors.%s><p>{ form.messages.%s }</p></if>\n", f.Name, f.Name)
		}
	}
}

func pageView(s ControllerSpec, mo *model.Model, action string, want map[string]bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<use layout=\"main\">\n<fill zone=\"title\">%s</fill>\n", s.Name)
	switch action {
	case "index":
		fmt.Fprintf(&b, "<h1>%s</h1>\n<each item in items>\n<p><a href=\"%s/{ item.id }\">{ item.id }</a></p>\n<empty>\n<p>-</p>\n</each>\n", s.Name, s.Path)
		if want["create"] {
			b.WriteString("<form method=\"post\">\n")
			formFields(&b, mo, emptyForm)
			b.WriteString("  <button>Create</button>\n</form>\n")
		}
	case "show":
		fmt.Fprintf(&b, "<h1>{ id }</h1>\n<dl>\n")
		for _, col := range mo.Fields {
			if !col.Secret {
				fmt.Fprintf(&b, "  <dt>%s</dt><dd>{ %s }</dd>\n", col.Name, col.Name)
			}
		}
		b.WriteString("</dl>\n")
		if want["update"] {
			b.WriteString("<form method=\"post\">\n")
			formFields(&b, mo, rowValues)
			b.WriteString("  <button>Save</button>\n</form>\n")
		}
		if want["delete"] {
			fmt.Fprintf(&b, "<form method=\"post\">\n  <button formaction=\"%s/{ id }/delete\">Delete</button>\n</form>\n", s.Path)
		}
		if want["index"] {
			fmt.Fprintf(&b, "<p><a href=\"%s\">%s</a></p>\n", s.Path, s.Name)
		}
	case "create", "update":
		fmt.Fprintf(&b, "<h1>%s</h1>\n<form method=\"post\">\n", s.Name)
		formFields(&b, mo, formValues)
		b.WriteString("  <button>Send</button>\n</form>\n")
	case "delete":
		fmt.Fprintf(&b, "<h1>%s</h1>\n<p>Not deleted.</p>\n", s.Name)
	}
	return b.String()
}
