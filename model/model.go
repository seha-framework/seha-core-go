// Package model loads contract/models/*.toml and derives, from each model,
// its JSON Schemas and the create_table operation of its first stratum.
package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/seha-framework/seha-core-go/i18n"
)

// Field is one declared column.
type Field struct {
	Name      string   `toml:"name"`
	Type      string   `toml:"type"`
	Length    int      `toml:"length"`
	MinLength int      `toml:"min_length"`
	MaxLength int      `toml:"max_length"`
	Pattern   string   `toml:"pattern"`
	Min       *int64   `toml:"min"`
	Max       *int64   `toml:"max"`
	Values    []string `toml:"values"`
	Model     string   `toml:"model"`
	OnDelete  string   `toml:"on_delete"`
	Required  bool     `toml:"required"`
	Unique    bool     `toml:"unique"`
	Default   any      `toml:"default"`
	Secret    bool     `toml:"secret"`
	Readonly  bool     `toml:"readonly"`
	Index     bool     `toml:"index"`
	Public    bool     `toml:"public"`
}

// Model is one file of contract/models/.
type Model struct {
	Name       string   `toml:"model"`
	Table      string   `toml:"table"`
	Key        string   `toml:"key"`
	Timestamps bool     `toml:"timestamps"`
	Order      []string `toml:"order"`
	Filter     []string `toml:"filter"`
	Unit       string   `toml:"unit"`
	VerifiedBy string   `toml:"verified_by"`
	Fields     []Field  `toml:"field"`
	Has        []Has    `toml:"has"`
	Seams      []Seam   `toml:"seam"`
	// Account is the account as contract/account.toml extends it.
	Account *Model `toml:"-"`
}

// Set holds the models of a project, by name.
type Set map[string]*Model

var (
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	reserved = map[string]bool{"id": true, "created_at": true, "updated_at": true}
	types    = map[string]bool{"string": true, "text": true, "int": true, "bool": true, "timestamp": true, "enum": true, "ref": true}
	onDelete = map[string]bool{"restrict": true, "cascade": true, "set_null": true}
)

// queryNames are the list parameters of model:<m>.query.
var queryNames = map[string]bool{"cursor": true, "limit": true, "order": true, "desc": true}

// TextMax is the default max_length of a text field.
const TextMax = 65535

// Load reads every model of <root>/contract/models. A missing folder is an empty set.
func Load(root string) (Set, error) {
	dir := filepath.Join(root, "contract", "models")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return Set{}, nil
	}
	if err != nil {
		return nil, err
	}
	set := Set{}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".toml") {
			errs = append(errs, i18n.Errorf("model %s: only <model>.toml files are accepted", name))
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		m, err := Parse(raw)
		if err == nil && m.Name+".toml" != name {
			err = i18n.Errorf("the file must be named %s.toml", m.Name)
		}
		if err != nil {
			errs = append(errs, i18n.Errorf("model %s: %w", strings.TrimSuffix(name, ".toml"), err))
			continue
		}
		set[m.Name] = m
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	acc, err := LoadAccount(root)
	if err != nil {
		return nil, err
	}
	for _, m := range set {
		m.Account = acc
	}
	return set, set.check()
}

// Parse decodes and checks one model on its own.
func Parse(raw []byte) (*Model, error) {
	var m Model
	md, err := toml.Decode(string(raw), &m)
	if err != nil {
		return nil, err
	}
	if und := md.Undecoded(); len(und) > 0 {
		keys := make([]string, len(und))
		for i, k := range und {
			keys[i] = k.String()
		}
		return nil, i18n.Errorf("unknown keys: %s", strings.Join(keys, ", "))
	}
	if m.Table == "" {
		m.Table = m.Name + "s"
	}
	if m.Key == "" {
		m.Key = "uuid"
	}
	return &m, m.validate()
}

func (m *Model) validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, i18n.Errorf(format, a...)) }
	if !nameRe.MatchString(m.Name) || strings.HasPrefix(m.Name, "seha_") {
		bad("invalid model name %q", m.Name)
	}
	if !nameRe.MatchString(m.Table) || strings.HasPrefix(m.Table, "seha_") {
		bad("invalid table name %q", m.Table)
	}
	if m.Key != "uuid" && m.Key != "serial" {
		bad("key %q: uuid or serial expected", m.Key)
	}
	if m.VerifiedBy != "" && m.VerifiedBy != "sql" {
		bad("verified_by %q: only \"sql\" is accepted", m.VerifiedBy)
	}
	if m.Unit != "" && !nameRe.MatchString(m.Unit) {
		bad("invalid unit %q", m.Unit)
	}
	if len(m.Fields) == 0 {
		bad("at least one [[field]] is required")
	}
	seen := map[string]bool{}
	for i := range m.Fields {
		f := &m.Fields[i]
		if err := f.validate(); err != nil {
			errs = append(errs, i18n.Errorf("field %s: %w", f.Name, err))
		}
		if f.Public {
			bad("field %s: public is accepted only in contract/account.toml", f.Name)
		}
		if seen[f.Name] {
			bad("field %s: declared twice", f.Name)
		}
		seen[f.Name] = true
	}
	listed := func(kind string, names []string) {
		for _, n := range names {
			f := m.Field(n)
			if (f == nil || f.Secret) && n != "id" && !(m.Timestamps && (n == "created_at" || n == "updated_at")) {
				bad("%s: %q is not a declared, non-secret field", kind, n)
			}
		}
	}
	listed("order", m.Order)
	for _, n := range m.Filter {
		if queryNames[n] {
			bad("filter: %q is a reserved query parameter", n)
		}
	}
	for _, n := range m.Order {
		if f := m.Field(n); f != nil && !f.Required && f.Default == nil {
			bad("order: %q can be null", n)
		}
	}
	listed("filter", m.Filter)
	return errors.Join(errs...)
}

func (f *Field) validate() error {
	if !nameRe.MatchString(f.Name) || reserved[f.Name] || strings.HasPrefix(f.Name, "seha_") {
		return i18n.New("invalid or reserved name")
	}
	if !types[f.Type] {
		return i18n.Errorf("unknown type %q", f.Type)
	}
	only := func(ok bool, key string) error {
		if !ok {
			return i18n.Errorf("%s is not accepted for type %s", key, f.Type)
		}
		return nil
	}
	checks := []error{
		only(f.Length == 0 || f.Type == "string", "length"),
		only(f.MinLength == 0 || f.Type == "string", "min_length"),
		only(f.Pattern == "" || f.Type == "string", "pattern"),
		only(f.MaxLength == 0 || f.Type == "text", "max_length"),
		only((f.Min == nil && f.Max == nil) || f.Type == "int", "min/max"),
		only(len(f.Values) == 0 || f.Type == "enum", "values"),
		only((f.Model == "" && f.OnDelete == "") || f.Type == "ref", "model/on_delete"),
	}
	if err := errors.Join(checks...); err != nil {
		return err
	}
	switch f.Type {
	case "string":
		if f.Length < 1 || f.Length > 10485760 {
			return i18n.New("length is required (1 to 10485760)")
		}
		if f.MinLength < 0 || f.MinLength > f.Length {
			return i18n.New("min_length must lie between 0 and length")
		}
		if f.Pattern != "" {
			if _, err := regexp.Compile(f.Pattern); err != nil {
				return i18n.Errorf("invalid pattern: %v", err)
			}
		}
	case "text":
		if f.MaxLength == 0 {
			f.MaxLength = TextMax
		}
		if f.MaxLength < 1 || f.MaxLength > 10485760 {
			return i18n.New("max_length must lie between 1 and 10485760")
		}
	case "int":
		if f.Min == nil || f.Max == nil || *f.Min > *f.Max {
			return i18n.New("min and max are required, min <= max")
		}
	case "enum":
		if len(f.Values) == 0 {
			return i18n.New("values must not be empty")
		}
		dup := map[string]bool{}
		for _, v := range f.Values {
			if len(v) < 1 || len(v) > 64 || dup[v] {
				return i18n.Errorf("invalid or repeated value %q", v)
			}
			dup[v] = true
		}
	case "ref":
		if !nameRe.MatchString(f.Model) {
			return i18n.New("ref needs a model")
		}
		if f.OnDelete == "" {
			f.OnDelete = "restrict"
		}
		if !onDelete[f.OnDelete] {
			return i18n.Errorf("on_delete %q: restrict, cascade or set_null expected", f.OnDelete)
		}
		if f.OnDelete == "set_null" && f.Required {
			return i18n.New("on_delete = \"set_null\" needs a field that is not required")
		}
	}
	if f.Default != nil {
		if err := f.checkDefault(); err != nil {
			return err
		}
	}
	if f.Secret && f.Unique {
		return i18n.New("a secret field cannot be unique")
	}
	return nil
}

func (f *Field) checkDefault() error {
	ok := false
	switch v := f.Default.(type) {
	case string:
		switch f.Type {
		case "string":
			ok = len([]rune(v)) <= f.Length
		case "text":
			ok = len([]rune(v)) <= f.MaxLength
		case "enum":
			for _, e := range f.Values {
				ok = ok || e == v
			}
		case "timestamp":
			ok = v == "now"
		}
	case int64:
		ok = f.Type == "int" && v >= *f.Min && v <= *f.Max
	case bool:
		ok = f.Type == "bool"
	}
	if !ok {
		return i18n.New("default does not match the type")
	}
	return nil
}

// With returns a copy of the set with m added, checked as a whole.
func (s Set) With(m *Model) (Set, error) {
	out := Set{}
	for k, v := range s {
		out[k] = v
	}
	if m.Account == nil {
		for _, o := range s {
			m.Account = o.Account
			break
		}
	}
	out[m.Name] = m
	return out, out.check()
}

// check verifies relations across models.
func (s Set) check() error {
	var errs []error
	for _, name := range s.names() {
		m := s[name]
		for _, f := range m.Fields {
			if f.Type == "ref" && f.Model != "account" && s[f.Model] == nil {
				errs = append(errs, i18n.Errorf("model %s: field %s: unknown model %q", m.Name, f.Name, f.Model))
			}
		}
	}
	for _, name := range s.names() {
		errs = append(errs, s.checkVein(s[name])...)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	// A cascade cycle could delete a whole graph from one row.
	state := map[string]int{}
	var visit func(string) bool
	visit = func(n string) bool {
		if state[n] == 1 {
			return true
		}
		if state[n] == 2 || s[n] == nil {
			return false
		}
		state[n] = 1
		for _, f := range s[n].Fields {
			if f.Type == "ref" && f.OnDelete == "cascade" && visit(f.Model) {
				return true
			}
		}
		state[n] = 2
		return false
	}
	for _, n := range s.names() {
		if visit(n) {
			return i18n.Errorf("model %s: cycle of on_delete = \"cascade\" references", n)
		}
	}
	return nil
}

func (s Set) names() []string {
	out := make([]string, 0, len(s))
	for n := range s {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Field returns the declared field, or nil.
func (m *Model) Field(name string) *Field {
	for i := range m.Fields {
		if m.Fields[i].Name == name {
			return &m.Fields[i]
		}
	}
	return nil
}

// Kinds lists the derived schemas, in the order of the spec.
var Kinds = []string{"", "create", "update", "list", "deleted", "query", "delete"}

// Ref is the contract name of a derived schema: "model:post", "model:post.create".
func Ref(model, kind string) string {
	if kind == "" {
		return "model:" + model
	}
	return "model:" + model + "." + kind
}

// ParseRef splits "model:post.create" into ("post", "create"). Relations or
// seams follow a "+": "model:post.list+comments" gives ("post", "list+comments").
func ParseRef(ref string) (model, kind string, ok bool) {
	rest, found := strings.CutPrefix(ref, "model:")
	if !found {
		return "", "", false
	}
	main, extra, plus := strings.Cut(rest, "+")
	model, kind, _ = strings.Cut(main, ".")
	if plus && kind != "" && kind != "list" && kind != "query" {
		return "", "", false
	}
	if plus {
		prev := ""
		for _, x := range strings.Split(extra, "+") {
			if !nameRe.MatchString(x) || x <= prev {
				return "", "", false
			}
			prev = x
		}
	}
	for _, k := range Kinds {
		if k == kind && nameRe.MatchString(model) {
			if plus {
				kind += "+" + extra
			}
			return model, kind, true
		}
	}
	return "", "", false
}

func (s Set) keySchema(target string) map[string]any {
	if m := s[target]; m != nil && m.Key == "serial" {
		return map[string]any{"type": "integer", "minimum": 1}
	}
	return map[string]any{"type": "string", "format": "uuid"}
}

func (s Set) fieldSchema(f *Field, input bool) map[string]any {
	var out map[string]any
	switch f.Type {
	case "string":
		out = map[string]any{"type": "string", "maxLength": f.Length}
		if f.MinLength > 0 {
			out["minLength"] = f.MinLength
		}
		if f.Pattern != "" {
			out["pattern"] = f.Pattern
		}
	case "text":
		out = map[string]any{"type": "string", "maxLength": f.MaxLength}
	case "int":
		out = map[string]any{"type": "integer", "minimum": *f.Min, "maximum": *f.Max}
	case "bool":
		out = map[string]any{"type": "boolean"}
	case "timestamp":
		out = map[string]any{"type": "string", "format": "date-time"}
	case "enum":
		vals := make([]any, len(f.Values))
		for i, v := range f.Values {
			vals[i] = v
		}
		out = map[string]any{"type": "string", "enum": vals}
	case "ref":
		out = s.keySchema(f.Model)
	}
	if input && f.Secret {
		out["x-seha-secret"] = true
	}
	return out
}

func object(id string, props map[string]any, required []string) map[string]any {
	sort.Strings(required)
	req := make([]any, len(required))
	for i, r := range required {
		req[i] = r
	}
	return map[string]any{
		"$id": id, "type": "object", "additionalProperties": false,
		"properties": props, "required": req,
	}
}

// Schema returns the derived schema of the given kind as a JSON object.
func (s Set) Schema(name, kind string) (map[string]any, error) {
	m := s[name]
	if m == nil {
		return nil, i18n.Errorf("unknown model %q", name)
	}
	if base, extra, ok := strings.Cut(kind, "+"); ok {
		return s.veinSchema(m, base, strings.Split(extra, "+"))
	}
	id := Ref(name, kind)
	switch kind {
	case "":
		props := map[string]any{"id": s.keySchema(name)}
		required := []string{"id"}
		if m.Timestamps {
			for _, t := range []string{"created_at", "updated_at"} {
				props[t] = map[string]any{"type": "string", "format": "date-time"}
				required = append(required, t)
			}
		}
		for i := range m.Fields {
			f := &m.Fields[i]
			if f.Secret {
				continue
			}
			props[f.Name] = s.fieldSchema(f, false)
			if f.Required || f.Default != nil {
				required = append(required, f.Name)
			}
		}
		return object(id, props, required), nil
	case "create", "update":
		props := map[string]any{}
		required := []string{}
		for i := range m.Fields {
			f := &m.Fields[i]
			if f.Readonly {
				continue
			}
			props[f.Name] = s.fieldSchema(f, true)
			if kind == "create" && f.Required && f.Default == nil {
				required = append(required, f.Name)
			}
		}
		return object(id, props, required), nil
	case "list":
		item, _ := s.Schema(name, "")
		delete(item, "$id")
		items := map[string]any{"type": "array", "maxItems": 100, "items": item}
		return object(id, map[string]any{"items": items}, []string{"items"}), nil
	case "deleted":
		return object(id, map[string]any{"id": s.keySchema(name)}, []string{"id"}), nil
	case "delete":
		return object(id, map[string]any{}, nil), nil
	case "query":
		orders := []any{"id"}
		for _, o := range m.Order {
			if o != "id" {
				orders = append(orders, o)
			}
		}
		props := map[string]any{
			"cursor": map[string]any{"type": "string", "maxLength": 2048},
			"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
			"order":  map[string]any{"type": "string", "enum": orders},
			"desc":   map[string]any{"type": "boolean"},
		}
		for _, n := range m.Filter {
			switch {
			case n == "id":
				props[n] = s.keySchema(name)
			case n == "created_at" || n == "updated_at":
				props[n] = map[string]any{"type": "string", "format": "date-time"}
			default:
				props[n] = s.fieldSchema(m.Field(n), false)
			}
		}
		return object(id, props, nil), nil
	}
	return nil, i18n.Errorf("unknown derived schema %q", id)
}

// Canonical encodes v with sorted keys, no spaces and no HTML escaping: the
// form every core must produce byte for byte.
func Canonical(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// Column is one column of the create_table operation.
type Column struct {
	Name     string
	Type     string
	Length   int
	Primary  bool
	Unique   bool
	Nullable bool
	Default  any
	Secret   bool
	Ref      string // referenced table
	OnDelete string
}

// Columns returns the columns of the model's table, in declaration order.
func (s Set) Columns(name string) []Column {
	m := s[name]
	key := Column{Name: "id", Type: "uuid", Primary: true}
	if m.Key == "serial" {
		key.Type = "bigint"
	}
	cols := []Column{key}
	for _, f := range m.Fields {
		c := Column{Name: f.Name, Unique: f.Unique, Nullable: !f.Required && f.Default == nil, Default: f.Default, Secret: f.Secret}
		switch f.Type {
		case "string":
			c.Type, c.Length = "string", f.Length
		case "text":
			c.Type = "text"
		case "int":
			c.Type = "bigint"
		case "bool":
			c.Type = "boolean"
		case "timestamp":
			c.Type = "timestamp"
		case "enum":
			c.Type, c.Length = "string", 64
		case "ref":
			c.Type = "uuid"
			if t := s[f.Model]; t != nil && t.Key == "serial" {
				c.Type = "bigint"
			}
			c.Ref, c.OnDelete = s.table(f.Model), f.OnDelete
		}
		cols = append(cols, c)
	}
	if m.Timestamps {
		cols = append(cols,
			Column{Name: "created_at", Type: "timestamp", Default: "now"},
			Column{Name: "updated_at", Type: "timestamp", Default: "now"})
	}
	return cols
}

func (s Set) table(model string) string {
	if m := s[model]; m != nil {
		return m.Table
	}
	return model + "s"
}

// StratumTOML renders the first stratum of the model: create_table, then one
// create_index per indexed or referencing field.
func (s Set) StratumTOML(name, id string) string {
	m := s[name]
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by lode cut model from contract/models/%s.toml.\n", name)
	fmt.Fprintf(&b, "id          = %q\ndescription = %q\nreversible  = true\n\n", id, "Table "+m.Table)
	fmt.Fprintf(&b, "[[op]]\ncreate_table = %q\ncolumns = [\n", m.Table)
	for _, c := range s.Columns(name) {
		parts := []string{fmt.Sprintf("name = %q", c.Name), fmt.Sprintf("type = %q", c.Type)}
		if c.Length > 0 {
			parts = append(parts, fmt.Sprintf("length = %d", c.Length))
		}
		if c.Primary {
			parts = append(parts, "primary = true")
		}
		if c.Unique {
			parts = append(parts, "unique = true")
		}
		if c.Nullable {
			parts = append(parts, "nullable = true")
		}
		if c.Secret {
			parts = append(parts, "secret = true")
		}
		if c.Default != nil {
			parts = append(parts, "default = "+tomlValue(c.Default))
		}
		if c.Ref != "" {
			parts = append(parts, fmt.Sprintf("references = %q", c.Ref+".id"), fmt.Sprintf("on_delete = %q", c.OnDelete))
		}
		fmt.Fprintf(&b, "  { %s },\n", strings.Join(parts, ", "))
	}
	b.WriteString("]\n")
	for _, f := range m.Fields {
		if (f.Index || f.Type == "ref") && !f.Unique {
			fmt.Fprintf(&b, "\n[[op]]\ncreate_index = %q\ntable = %q\nkeys = [%q]\n", m.Table+"_"+f.Name+"_idx", m.Table, f.Name)
		}
	}
	return b.String()
}

func tomlValue(v any) string {
	switch x := v.(type) {
	case string:
		return fmt.Sprintf("%q", x)
	case bool:
		return fmt.Sprintf("%t", x)
	default:
		return fmt.Sprintf("%v", x)
	}
}
