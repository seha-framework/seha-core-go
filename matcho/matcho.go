// Package matcho is the SEHA view engine: .matcho files under app/views,
// rendered from data the controller returns, with mandatory escaping.
package matcho

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/model"
)

// MaxFileSize bounds one view file.
const MaxFileSize = 256 << 10

// Set holds the compiled views of a project.
type Set struct {
	t map[string]*template
}

// Load compiles every .matcho file under dir (app/views).
func Load(dir string) (*Set, error) { return LoadModels(dir, nil) }

// LoadModels compiles every .matcho file under dir, with the models that
// bound forms (<form model="...">) refer to.
func LoadModels(dir string, models model.Set) (*Set, error) {
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		rel = filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			return i18n.Errorf("%s: symbolic links are not allowed", rel)
		}
		if d.IsDir() || !strings.HasSuffix(rel, ".matcho") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > MaxFileSize {
			return i18n.Errorf("%s: file larger than 256 KiB", rel)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[strings.TrimSuffix(rel, ".matcho")] = string(raw)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return CompileModels(files, models)
}

// Compile builds a set from view sources keyed by name (without .matcho).
func Compile(files map[string]string) (*Set, error) { return CompileModels(files, nil) }

// CompileModels builds a set from view sources keyed by name, with the
// models that bound forms refer to.
func CompileModels(files map[string]string, models model.Set) (*Set, error) {
	s := &Set{t: map[string]*template{}}
	for name, src := range files {
		if !viewNameRe.MatchString(name) {
			return nil, i18n.Errorf("%s: invalid view name", name+".matcho")
		}
		if !utf8.ValidString(src) || strings.HasPrefix(src, "\uFEFF") {
			return nil, i18n.Errorf("%s: not valid UTF-8 or starts with a BOM", name+".matcho")
		}
		src = strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n")
		src, fields, err := expandFields(name, src, models)
		if err != nil {
			return nil, err
		}
		t, err := parse(name, src)
		if err != nil {
			return nil, err
		}
		t.fields = fields
		s.t[name] = t
	}
	for _, name := range sortedKeys(s.t) {
		t := s.t[name]
		if t.layout != "" {
			if _, ok := s.t["layouts/"+t.layout]; !ok {
				return nil, i18n.Errorf("%s:%d: unknown layout %q", t.file(), t.useLine, t.layout)
			}
		}
		if err := s.partRefs(t, t.body); err != nil {
			return nil, err
		}
		for _, f := range sortedKeys(t.fills) {
			if err := s.partRefs(t, t.fills[f]); err != nil {
				return nil, err
			}
		}
	}
	for _, name := range sortedKeys(s.t) {
		if strings.HasPrefix(name, "parts/") || isFragment(name) {
			if err := s.cycle(name, map[string]bool{}); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

// Has reports whether a page of that name exists.
func (s *Set) Has(view string) bool {
	t, ok := s.t[view]
	return ok && t.kind == kindPage
}

func walk(nodes []node, fn func(node) error) error {
	for _, n := range nodes {
		if err := fn(n); err != nil {
			return err
		}
		switch x := n.(type) {
		case *ifNode:
			for _, b := range x.branches {
				if err := walk(b.body, fn); err != nil {
					return err
				}
			}
			if err := walk(x.els, fn); err != nil {
				return err
			}
		case *each:
			if err := walk(x.body, fn); err != nil {
				return err
			}
			if err := walk(x.empty, fn); err != nil {
				return err
			}
		case *zone:
			if err := walk(x.def, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Set) partRefs(t *template, nodes []node) error {
	return walk(nodes, func(n node) error {
		if p, ok := n.(*part); ok {
			if _, ok := s.t[partKey(p.name)]; !ok {
				return i18n.Errorf("%s:%d: unknown part %q", t.file(), p.line, p.name)
			}
		}
		return nil
	})
}

func (s *Set) cycle(name string, seen map[string]bool) error {
	if seen[name] {
		return i18n.Errorf("%s: part includes itself", name+".matcho")
	}
	seen[name] = true
	defer delete(seen, name)
	return walk(s.t[name].body, func(n node) error {
		if p, ok := n.(*part); ok {
			return s.cycle(partKey(p.name), seen)
		}
		return nil
	})
}

// ErrUnknownView is returned by Render for a name that is not a page.
var ErrUnknownView = errors.New("unknown view")

// Render writes the HTML of a page. data holds the top-level names; csrf is
// the token written into each post form.
func (s *Set) Render(view string, data map[string]any, csrf string) ([]byte, error) {
	t, ok := s.t[view]
	if !ok || t.kind != kindPage {
		return nil, ErrUnknownView
	}
	r := &renderer{set: s, csrf: csrf, env: &env{root: data}}
	if t.layout == "" {
		if err := r.nodes(t, t.body, &r.out); err != nil {
			return nil, err
		}
		return r.out.Bytes(), nil
	}
	var main bytes.Buffer
	if err := r.nodes(t, t.body, &main); err != nil {
		return nil, err
	}
	fills := map[string][]byte{}
	for _, name := range sortedKeys(t.fills) {
		var b bytes.Buffer
		if err := r.nodes(t, t.fills[name], &b); err != nil {
			return nil, err
		}
		fills[name] = b.Bytes()
	}
	r.main, r.fills = main.Bytes(), fills
	l := s.t["layouts/"+t.layout]
	if err := r.nodes(l, l.body, &r.out); err != nil {
		return nil, err
	}
	return r.out.Bytes(), nil
}

type binding struct {
	name string
	v    any
}

type env struct {
	root   map[string]any
	locals []binding
}

func (e *env) lookup(path []string) (any, bool) {
	var cur any
	found := false
	for i := len(e.locals) - 1; i >= 0; i-- {
		if e.locals[i].name == path[0] {
			cur, found = e.locals[i].v, true
			break
		}
	}
	if !found {
		cur, found = e.root[path[0]]
	}
	if !found {
		return nil, false
	}
	for _, seg := range path[1:] {
		switch x := cur.(type) {
		case map[string]any:
			cur, found = x[seg]
		case []any:
			i, err := strconv.Atoi(seg)
			found = err == nil && i >= 0 && i < len(x)
			if found {
				cur = x[i]
			}
		default:
			found = false
		}
		if !found {
			return nil, false
		}
	}
	return cur, true
}

type renderer struct {
	set   *Set
	csrf  string
	env   *env
	out   bytes.Buffer
	main  []byte
	fills map[string][]byte
}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

func (r *renderer) scalar(t *template, path []string, line int) (string, error) {
	v, ok := r.env.lookup(path)
	if !ok {
		return "", nil
	}
	s, ok := scalarText(v)
	if !ok {
		return "", i18n.Errorf("%s:%d: { %s } is an object or an array", t.file(), line, strings.Join(path, "."))
	}
	return s, nil
}

func scalarText(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", true
	case string:
		return x, true
	case bool:
		if x {
			return "true", true
		}
		return "false", true
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return strconv.FormatInt(i, 10), true
		}
		f, err := x.Float64()
		if err != nil {
			return "", false
		}
		return formatFloat(f), true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case float64:
		return formatFloat(x), true
	}
	return "", false
}

// formatFloat writes a number as JavaScript and Go's encoding/json do.
func formatFloat(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return ""
	}
	b, _ := json.Marshal(f)
	return string(b)
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

func truthy(v any, found bool) bool {
	if !found {
		return false
	}
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	if f, ok := toFloat(v); ok {
		return f != 0
	}
	return true
}

func (r *renderer) test(c *cond) bool {
	v, found := r.env.lookup(c.path)
	if c.op == "" {
		return truthy(v, found) != c.not
	}
	eq := false
	switch l := c.lit.(type) {
	case nil:
		eq = !found || v == nil
	case string:
		s, ok := v.(string)
		eq = found && ok && s == l
	case bool:
		b, ok := v.(bool)
		eq = found && ok && b == l
	case int64:
		f, ok := toFloat(v)
		eq = found && ok && f == float64(l)
	}
	return eq == (c.op == "==")
}

func safeURL(u string) bool {
	if strings.HasPrefix(u, "/") {
		return !strings.HasPrefix(u, "//") && !strings.HasPrefix(u, `/\`)
	}
	l := strings.ToLower(u)
	return strings.HasPrefix(l, "http:") || strings.HasPrefix(l, "https:") || strings.HasPrefix(l, "mailto:")
}

func (r *renderer) nodes(t *template, nodes []node, w *bytes.Buffer) error {
	for _, n := range nodes {
		switch x := n.(type) {
		case *text:
			w.WriteString(x.s)
		case *value:
			s, err := r.scalar(t, x.path, x.line)
			if err != nil {
				return err
			}
			htmlEscaper.WriteString(w, s)
		case *tag:
			for _, p := range x.parts {
				switch y := p.(type) {
				case string:
					w.WriteString(y)
				case *attr:
					var b strings.Builder
					for _, pc := range y.pieces {
						if pc.path == nil {
							b.WriteString(pc.lit)
							continue
						}
						s, err := r.scalar(t, pc.path, y.line)
						if err != nil {
							return err
						}
						b.WriteString(s)
					}
					v := b.String()
					if y.url && !safeURL(v) {
						v = "about:invalid"
					}
					htmlEscaper.WriteString(w, v)
				}
			}
			if x.csrf {
				w.WriteString(`<input type="hidden" name="_csrf" value="`)
				htmlEscaper.WriteString(w, r.csrf)
				w.WriteString(`">`)
			}
		case *ifNode:
			done := false
			for _, b := range x.branches {
				if r.test(b.cond) {
					if err := r.nodes(t, b.body, w); err != nil {
						return err
					}
					done = true
					break
				}
			}
			if !done {
				if err := r.nodes(t, x.els, w); err != nil {
					return err
				}
			}
		case *each:
			v, found := r.env.lookup(x.path)
			var items []any
			if found && v != nil {
				a, ok := v.([]any)
				if !ok {
					return i18n.Errorf("%s:%d: <each> on %s, which is not an array", t.file(), x.line, strings.Join(x.path, "."))
				}
				items = a
			}
			if len(items) == 0 {
				if err := r.nodes(t, x.empty, w); err != nil {
					return err
				}
				continue
			}
			for i, it := range items {
				loop := map[string]any{"number": i + 1, "first": i == 0, "last": i == len(items)-1}
				r.env.locals = append(r.env.locals, binding{"loop", loop}, binding{x.name, it})
				err := r.nodes(t, x.body, w)
				r.env.locals = r.env.locals[:len(r.env.locals)-2]
				if err != nil {
					return err
				}
			}
		case *zone:
			if x.name == "" {
				w.Write(r.main)
			} else if f, ok := r.fills[x.name]; ok {
				w.Write(f)
			} else if err := r.nodes(t, x.def, w); err != nil {
				return err
			}
		case *part:
			p := r.set.t[partKey(x.name)]
			if err := r.nodes(p, p.body, w); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

// Forms reports whether a page, its layout or its parts hold a post form,
// which needs a CSRF token.
func (s *Set) Forms(view string) bool {
	t, ok := s.t[view]
	if !ok {
		return false
	}
	found := false
	var visit func(nodes []node)
	visit = func(nodes []node) {
		_ = walk(nodes, func(n node) error {
			switch x := n.(type) {
			case *tag:
				found = found || x.csrf
			case *part:
				visit(s.t[partKey(x.name)].body)
			}
			return nil
		})
	}
	visit(t.body)
	for _, f := range t.fills {
		visit(f)
	}
	if t.layout != "" {
		visit(s.t["layouts/"+t.layout].body)
	}
	return found
}
