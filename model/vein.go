package model

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/schema"
)

// Has is a "has many" relation: the rows of Model whose ref field By points
// to this model.
type Has struct {
	Name  string `toml:"name"`
	Model string `toml:"model"`
	By    string `toml:"by"`
	Order string `toml:"order"`
	Limit int    `toml:"limit"`
}

// Seam is a named filter: conditions joined by AND.
type Seam struct {
	Name  string           `toml:"name"`
	Where []map[string]any `toml:"where"`
}

// Cond is one checked condition of a seam.
type Cond struct {
	Field string
	Op    string // eq ne lt le gt ge in null
	Value any    // literal (already checked), or nil when Param is set
	Param string // parameter name without "$", or ""
}

// Default and maximum children loaded per parent.
const (
	HasLimit    = 20
	HasMaxLimit = 100
)

var (
	seamOps = map[string]bool{"eq": true, "ne": true, "lt": true, "le": true, "gt": true, "ge": true, "in": true, "null": true}
	paramRe = regexp.MustCompile(`^\$([a-z][a-z0-9_]{0,30})$`)
)

// Belongs returns the "belongs to" relations of m: name (the ref field
// without "_id") to field.
func (m *Model) Belongs() map[string]*Field {
	out := map[string]*Field{}
	for i := range m.Fields {
		f := &m.Fields[i]
		if f.Type == "ref" && !f.Secret && strings.HasSuffix(f.Name, "_id") && len(f.Name) > 3 {
			out[strings.TrimSuffix(f.Name, "_id")] = f
		}
	}
	return out
}

// HasNamed returns the declared "has many" relation, or nil.
func (m *Model) HasNamed(name string) *Has {
	for i := range m.Has {
		if m.Has[i].Name == name {
			return &m.Has[i]
		}
	}
	return nil
}

// SeamNamed returns the declared seam, or nil.
func (m *Model) SeamNamed(name string) *Seam {
	for i := range m.Seams {
		if m.Seams[i].Name == name {
			return &m.Seams[i]
		}
	}
	return nil
}

// Column reports whether name is an output column of m, and its field (nil
// for id and the timestamps).
func (m *Model) Column(name string) (*Field, bool) {
	if name == "id" || (m.Timestamps && (name == "created_at" || name == "updated_at")) {
		return nil, true
	}
	f := m.Field(name)
	return f, f != nil && !f.Secret
}

// checkVein verifies the relations and seams of m against the whole set.
func (s Set) checkVein(m *Model) []error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, i18n.Errorf("model %s: %w", m.Name, i18n.Errorf(format, a...)))
	}
	names := map[string]bool{}
	for n := range m.Belongs() {
		names[n] = true
	}
	for i := range m.Has {
		h := &m.Has[i]
		switch {
		case !nameRe.MatchString(h.Name) || reserved[h.Name] || m.Field(h.Name) != nil || names[h.Name]:
			bad("has %s: invalid name, or already a field or relation", h.Name)
			continue
		case s[h.Model] == nil:
			bad("has %s: unknown model %q", h.Name, h.Model)
			continue
		}
		names[h.Name] = true
		child := s[h.Model]
		if f := child.Field(h.By); f == nil || f.Type != "ref" || f.Model != m.Name || f.Secret {
			bad("has %s: by %q must be a ref field of %s that points to %s", h.Name, h.By, h.Model, m.Name)
		}
		if h.Order == "" {
			h.Order = "id"
		}
		if h.Order != "id" && !allowedName(child.Order, h.Order) {
			bad("has %s: order %q is not in the order list of %s", h.Name, h.Order, h.Model)
		}
		if h.Limit == 0 {
			h.Limit = HasLimit
		}
		if h.Limit < 1 || h.Limit > HasMaxLimit {
			bad("has %s: limit must lie between 1 and 100", h.Name)
		}
		if child.Unit != m.Unit {
			bad("has %s: %s is served by another unit", h.Name, h.Model)
		}
	}
	seen := map[string]bool{}
	for i := range m.Seams {
		sm := &m.Seams[i]
		if !nameRe.MatchString(sm.Name) || seen[sm.Name] {
			bad("seam %s: invalid or repeated name", sm.Name)
			continue
		}
		seen[sm.Name] = true
		if _, err := s.SeamConds(m, sm); err != nil {
			bad("seam %s: %w", sm.Name, err)
		}
	}
	return errs
}

func allowedName(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// SeamConds checks a seam and returns its conditions in declared order.
func (s Set) SeamConds(m *Model, sm *Seam) ([]Cond, error) {
	if len(sm.Where) == 0 {
		return nil, i18n.New("where must not be empty")
	}
	params := map[string]string{}
	out := make([]Cond, 0, len(sm.Where))
	for _, w := range sm.Where {
		name, _ := w["field"].(string)
		f, ok := m.Column(name)
		if !ok {
			return nil, i18n.Errorf("%q is not a declared, non-secret field", name)
		}
		if len(w) != 2 {
			return nil, i18n.Errorf("field %s: exactly one operator expected", name)
		}
		var c Cond
		for k, v := range w {
			if k == "field" {
				continue
			}
			if !seamOps[k] {
				return nil, i18n.Errorf("field %s: unknown operator %q", name, k)
			}
			c = Cond{Field: name, Op: k}
			if p, isStr := v.(string); isStr && paramRe.MatchString(p) {
				if k == "null" {
					return nil, i18n.Errorf("field %s: null takes true or false", name)
				}
				c.Param = p[1:]
				sig := name + "/" + k
				if k != "in" {
					sig = name
				}
				if prev, dup := params[c.Param]; dup && prev != sig {
					return nil, i18n.Errorf("parameter $%s is used with two types", c.Param)
				}
				params[c.Param] = sig
				continue
			}
			val, err := s.CondValue(m, f, name, k, v)
			if err != nil {
				return nil, err
			}
			c.Value = val
		}
		out = append(out, c)
	}
	return out, nil
}

// CondSchema is the JSON Schema a value of the condition must satisfy.
func (s Set) CondSchema(m *Model, f *Field, name, op string) map[string]any {
	var one map[string]any
	switch {
	case f != nil:
		one = s.fieldSchema(f, false)
	case name == "id":
		one = s.keySchema(m.Name)
	default:
		one = map[string]any{"type": "string", "format": "date-time"}
	}
	switch op {
	case "null":
		return map[string]any{"type": "boolean"}
	case "in":
		return map[string]any{"type": "array", "minItems": 1, "maxItems": 100, "items": one}
	}
	return one
}

// CondValue checks a literal or argument against the field and returns it in
// JSON form (numbers as int64).
func (s Set) CondValue(m *Model, f *Field, name, op string, v any) (any, error) {
	raw, err := json.Marshal(s.CondSchema(m, f, name, op))
	if err != nil {
		return nil, err
	}
	sch, err := schema.Compile(raw)
	if err != nil {
		return nil, err
	}
	enc, err := json.Marshal(v)
	if err != nil {
		return nil, i18n.Errorf("field %s: value does not match the type", name)
	}
	dec := json.NewDecoder(strings.NewReader(string(enc)))
	dec.UseNumber()
	var x any
	if err := dec.Decode(&x); err != nil {
		return nil, err
	}
	out, ferrs := sch.Validate(x)
	if len(ferrs) > 0 {
		return nil, i18n.Errorf("field %s: value does not match the type", name)
	}
	return out, nil
}

// SeamParams lists the parameters of the given seams, sorted, with the
// condition that types each one.
func (s Set) SeamParams(m *Model, seams []string) (map[string]Cond, error) {
	out := map[string]Cond{}
	for _, n := range seams {
		sm := m.SeamNamed(n)
		if sm == nil {
			return nil, i18n.Errorf("unknown seam %q", n)
		}
		conds, err := s.SeamConds(m, sm)
		if err != nil {
			return nil, err
		}
		for _, c := range conds {
			if c.Param != "" {
				out[c.Param] = c
			}
		}
	}
	return out, nil
}

// RelSchema returns the output schema of relation rel of m, without $id.
func (s Set) RelSchema(m *Model, rel string) (map[string]any, error) {
	if f := m.Belongs()[rel]; f != nil && f.Model == "account" {
		view := m.AccountView()
		if view == nil {
			return nil, i18n.Errorf("unknown relation %q", rel)
		}
		t, err := Set{"account": view}.Schema("account", "")
		if err != nil {
			return nil, err
		}
		delete(t, "$id")
		return t, nil
	}
	if f := m.Belongs()[rel]; f != nil && f.Model != "account" && s[f.Model] != nil && s[f.Model].Unit == m.Unit {
		t, err := s.Schema(f.Model, "")
		if err != nil {
			return nil, err
		}
		delete(t, "$id")
		return t, nil
	}
	if h := m.HasNamed(rel); h != nil {
		item, err := s.Schema(h.Model, "")
		if err != nil {
			return nil, err
		}
		delete(item, "$id")
		return map[string]any{"type": "array", "maxItems": h.Limit, "items": item}, nil
	}
	return nil, i18n.Errorf("unknown relation %q", rel)
}

// veinSchema derives model:<m>+<rel>..., model:<m>.list+<rel>... and
// model:<m>.query+<seam>....
func (s Set) veinSchema(m *Model, base string, extra []string) (map[string]any, error) {
	id := Ref(m.Name, base) + "+" + strings.Join(extra, "+")
	switch base {
	case "":
		out, err := s.Schema(m.Name, "")
		if err != nil {
			return nil, err
		}
		props := out["properties"].(map[string]any)
		for _, rel := range extra {
			if props[rel] != nil {
				return nil, i18n.Errorf("unknown relation %q", rel)
			}
			r, err := s.RelSchema(m, rel)
			if err != nil {
				return nil, err
			}
			props[rel] = r
		}
		out["$id"] = id
		return out, nil
	case "list":
		item, err := s.veinSchema(m, "", extra)
		if err != nil {
			return nil, err
		}
		delete(item, "$id")
		items := map[string]any{"type": "array", "maxItems": 100, "items": item}
		return object(id, map[string]any{"items": items}, []string{"items"}), nil
	case "query":
		out, err := s.Schema(m.Name, "query")
		if err != nil {
			return nil, err
		}
		props := out["properties"].(map[string]any)
		params, err := s.SeamParams(m, extra)
		if err != nil {
			return nil, err
		}
		for p, c := range params {
			if c.Op == "in" {
				return nil, i18n.Errorf("seam parameter $%s: a list cannot come from the query", p)
			}
			if props[p] != nil {
				return nil, i18n.Errorf("seam parameter $%s: already a query parameter", p)
			}
			f, _ := m.Column(c.Field)
			props[p] = s.CondSchema(m, f, c.Field, c.Op)
		}
		req, _ := out["required"].([]any)
		for _, p := range sortedKeys(params) {
			req = append(req, p)
		}
		out["required"] = req
		out["$id"] = id
		return out, nil
	}
	return nil, i18n.Errorf("unknown derived schema %q", id)
}

func sortedKeys(m map[string]Cond) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
