// Package cut generates code from the contract: a new route with its schemas
// and handler, or the handler of an existing route, in the language of the
// unit that serves it.
package cut

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/project"
)

// Spec describes a new route.
type Spec struct {
	ID       string
	Method   string
	Path     string
	Access   string
	Scopes   []string
	Reason   string
	Unit     string // empty: gateway
	Rate     string
	Status   int
	View     string // page routes: view name
	Redirect string // POST pages
}

var (
	idRe     = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
	paramRe  = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)
	register = regexp.MustCompile(`(?m)^func Register\(k \*kernel\.Kernel\) \{\n`)
)

// FuncName turns "notes.create" into "NotesCreate".
func FuncName(id string) string {
	var b strings.Builder
	for _, p := range strings.FieldsFunc(id, func(r rune) bool { return r == '.' || r == '_' }) {
		b.WriteString(strings.ToUpper(p[:1]) + p[1:])
	}
	return b.String()
}

// journal records written files so a failed generation can be undone.
type journal struct {
	root     string
	created  []string
	restored map[string][]byte
}

func (j *journal) path(rel string) string { return filepath.Join(j.root, filepath.FromSlash(rel)) }

func (j *journal) create(rel string, data []byte) error {
	p := j.path(rel)
	if _, err := os.Lstat(p); err == nil {
		return fmt.Errorf("%s exists already", rel)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	j.created = append(j.created, rel)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (j *journal) rewrite(rel string, data []byte) error {
	p := j.path(rel)
	old, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if _, seen := j.restored[rel]; !seen {
		j.restored[rel] = old
	}
	return os.WriteFile(p, data, 0o644)
}

func (j *journal) undo() {
	for i := len(j.created) - 1; i >= 0; i-- {
		os.Remove(j.path(j.created[i]))
	}
	for rel, old := range j.restored {
		os.WriteFile(j.path(rel), old, 0o644)
	}
}

// Route appends a route to contract/routes.toml, creates its schemas and its
// handler, and checks that the contract still loads. On any error every change
// is undone. It returns the files created or modified.
func Route(root string, s Spec) ([]string, error) {
	if !idRe.MatchString(s.ID) {
		return nil, errors.New("id must look like resource.action")
	}
	s.Method = strings.ToUpper(s.Method)
	m, err := project.Load(root)
	if err != nil {
		return nil, err
	}
	unit := m.Gateway()
	if s.Unit == "" && m.Project.Lang != "" && m.Project.Lang != "go" {
		// Projects created for another language serve business routes from "app".
		if u, ok := m.Unit("app"); ok {
			s.Unit = u.Name
		}
	}
	if s.Unit != "" {
		u, ok := m.Unit(s.Unit)
		if !ok {
			return nil, fmt.Errorf("unknown unit %q", s.Unit)
		}
		unit = u
	}
	c, err := contract.Load(root)
	if err != nil {
		return nil, fmt.Errorf("contract must load before cutting: %w", err)
	}
	if c.ByID(s.ID) != nil {
		return nil, fmt.Errorf("route %s exists already", s.ID)
	}

	j := &journal{root: root, restored: map[string][]byte{}}
	files, err := addRoute(j, s, unit)
	if err == nil {
		_, err = contract.Load(root)
	}
	if err == nil {
		var more []string
		more, err = handler(j, root, s.ID, unit, s.Method != "GET" && s.Method != "DELETE")
		files = append(files, more...)
	}
	if err != nil {
		j.undo()
		return nil, err
	}
	return files, nil
}

// Handler creates the handler of an existing route that has none yet.
func Handler(root, id string) ([]string, error) {
	m, err := project.Load(root)
	if err != nil {
		return nil, err
	}
	c, err := contract.Load(root)
	if err != nil {
		return nil, err
	}
	r := c.ByID(id)
	if r == nil {
		return nil, fmt.Errorf("no route %s in the contract", id)
	}
	unit := m.Gateway()
	if r.Unit != "" {
		unit, _ = m.Unit(r.Unit)
	}
	j := &journal{root: root, restored: map[string][]byte{}}
	files, err := handler(j, root, r.Handler, unit, r.Input != nil)
	if err != nil {
		j.undo()
		return nil, err
	}
	return files, nil
}

func addRoute(j *journal, s Spec, unit project.Unit) ([]string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "\n[[route]]\nid            = %q\nmethod        = %q\npath          = %q\naccess        = %q\n", s.ID, s.Method, s.Path, s.Access)
	if s.Access == contract.AccessPublic {
		fmt.Fprintf(&b, "public_reason = %q\n", s.Reason)
	}
	if len(s.Scopes) > 0 {
		q := make([]string, len(s.Scopes))
		for i, sc := range s.Scopes {
			q[i] = fmt.Sprintf("%q", sc)
		}
		fmt.Fprintf(&b, "scopes        = [%s]\n", strings.Join(q, ", "))
	}
	if ps := paramRe.FindAllStringSubmatch(s.Path, -1); len(ps) > 0 {
		kv := make([]string, len(ps))
		for i, p := range ps {
			kv[i] = p[1] + " = \"uuid\""
		}
		fmt.Fprintf(&b, "params        = { %s }\n", strings.Join(kv, ", "))
	}
	files := []string{"contract/routes.toml"}
	body := s.Method == "POST" || s.Method == "PUT" || s.Method == "PATCH"
	if body {
		in := "schemas/" + s.ID + ".in.json"
		fmt.Fprintf(&b, "input         = %q\n", in)
		if err := j.create("contract/"+in, schemaFile(s.ID+".in")); err != nil {
			return nil, err
		}
		files = append(files, "contract/"+in)
	}
	out := "schemas/" + s.ID + ".out.json"
	fmt.Fprintf(&b, "output        = %q\n", out)
	if err := j.create("contract/"+out, schemaFile(s.ID+".out")); err != nil {
		return nil, err
	}
	files = append(files, "contract/"+out)
	if s.Status != 0 {
		fmt.Fprintf(&b, "status        = %d\n", s.Status)
	}
	if s.Rate != "" {
		fmt.Fprintf(&b, "rate          = %q\n", s.Rate)
	}
	if !unit.Gateway {
		fmt.Fprintf(&b, "unit          = %q\n", unit.Name)
	}
	if s.View != "" {
		fmt.Fprintf(&b, "view          = %q\n", s.View)
	}
	if s.Redirect != "" {
		fmt.Fprintf(&b, "redirect      = %q\n", s.Redirect)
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
	return files, nil
}

func schemaFile(id string) []byte {
	return []byte(fmt.Sprintf(`{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": %q,
  "type": "object",
  "additionalProperties": false,
  "required": [],
  "properties": {}
}
`, id))
}

func handler(j *journal, root, id string, unit project.Unit, hasInput bool) ([]string, error) {
	switch unit.Lang {
	case "go":
		return goHandler(j, root, id)
	case "php":
		return phpHandler(j, id, unit.Name, hasInput)
	case "python":
		return pyHandler(j, id, unit.Name, hasInput)
	}
	return nil, fmt.Errorf("no generator for %s units yet", unit.Lang)
}

func goHandler(j *journal, root, id string) ([]string, error) {
	fn := FuncName(id)
	file := "app/handlers/" + strings.ReplaceAll(id, ".", "_") + ".go"
	src := fmt.Sprintf(`package handlers

import "github.com/seha-framework/seha-core-go/kernel"

// %s serves the route %s. The input, if any, was validated against the
// contract before this call: read it with c.Bind.
func %s(c *kernel.Call) (any, error) {
	return map[string]any{}, nil
}
`, fn, id, fn)
	if err := j.create(file, []byte(src)); err != nil {
		return nil, err
	}
	reg, err := findRegister(root)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(j.path(reg))
	if err != nil {
		return nil, err
	}
	loc := register.FindIndex(b)
	end := bytes.Index(b[loc[1]:], []byte("\n}\n"))
	if end < 0 {
		return nil, fmt.Errorf("%s: end of Register not found", reg)
	}
	at := loc[1] + end + 1
	line := fmt.Sprintf("\tk.Handle(%q, %s)\n", id, fn)
	out := append(append(append([]byte{}, b[:at]...), line...), b[at:]...)
	if err := j.rewrite(reg, out); err != nil {
		return nil, err
	}
	return []string{file, reg}, nil
}

func findRegister(root string) (string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "app", "handlers"))
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".go" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, "app", "handlers", e.Name()))
		if err == nil && register.Match(b) {
			return "app/handlers/" + e.Name(), nil
		}
	}
	return "", errors.New("app/handlers: no func Register(k *kernel.Kernel)")
}

func phpHandler(j *journal, id, unit string, hasInput bool) ([]string, error) {
	file := "units/" + unit + "/handlers/" + id + ".php"
	input := "null"
	if hasInput {
		input = fmt.Sprintf("'schemas/%s.in.json'", id)
	}
	src := fmt.Sprintf(`<?php

declare(strict_types=1);

use Seha\Unit\Request;

// Route %s. Loaded by Server::loadHandlers(); the input, if any, was
// validated by the gateway and is validated again here against the contract.
return [
    'op' => '%s',
    'input' => %s,
    'handle' => function (Request $r): array {
        return [];
    },
];
`, id, id, input)
	if err := j.create(file, []byte(src)); err != nil {
		return nil, err
	}
	return []string{file}, nil
}

func pyHandler(j *journal, id, unit string, hasInput bool) ([]string, error) {
	file := "units/" + unit + "/handlers/" + strings.ReplaceAll(id, ".", "_") + ".py"
	input := "None"
	if hasInput {
		input = fmt.Sprintf("%q", "schemas/"+id+".in.json")
	}
	src := fmt.Sprintf(`"""Route %s. Loaded by seha.unit.Server.load_handlers(); the input, if any,
was validated by the gateway and is validated again here against the contract."""

OP = %q
INPUT = %s


def handle(r):
    return {}
`, id, id, input)
	if err := j.create(file, []byte(src)); err != nil {
		return nil, err
	}
	return []string{file}, nil
}

// Page adds a page route (Route with a view) and creates its view when the
// file does not exist yet.
func Page(root string, s Spec) ([]string, error) {
	if s.View == "" {
		s.View = strings.ReplaceAll(s.ID, ".", "/")
	}
	s.Method = strings.ToUpper(s.Method)
	if s.Method == "" {
		s.Method = "GET"
	}
	view := "app/views/" + s.View + ".matcho"
	_, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(view)))
	files, err := Route(root, s)
	if err != nil || statErr == nil {
		return files, err
	}
	var b strings.Builder
	if _, err := os.Stat(filepath.Join(root, "app", "views", "layouts", "main.matcho")); err == nil {
		b.WriteString("<use layout=\"main\">\n")
	}
	if s.Method == "POST" && !strings.Contains(s.Path, "{") {
		fmt.Fprintf(&b, "<form method=\"post\" action=\"%s\">\n  <button>OK</button>\n</form>\n", s.Path)
	} else {
		fmt.Fprintf(&b, "<h1>%s</h1>\n", s.ID)
	}
	j := &journal{root: root, restored: map[string][]byte{}}
	if err := j.create(view, []byte(b.String())); err != nil {
		return files, err
	}
	return append(files, view), nil
}
