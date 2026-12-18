// Package contract loads contract/routes.toml and the schemas it references.
//
// Fails closed: a single badly declared route prevents
// the whole contract from loading.
package contract

import (
	"errors"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/model"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/schema"
)

// Access levels.
const (
	AccessPublic  = "public"
	AccessSession = "session"
	AccessScope   = "scope"
)

var (
	idRe      = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
	scopeRe   = regexp.MustCompile(`^[a-z][a-z0-9_]*:[a-z][a-z0-9_]*$`)
	literalRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	paramRe   = regexp.MustCompile(`^\{([a-z][a-z0-9_]*)\}$`)
	versionRe = regexp.MustCompile(`^v[0-9]+$`)
)

// ParamFormats: formats accepted for path parameters.
var ParamFormats = map[string]*regexp.Regexp{
	"uuid": regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`),
	"int":  regexp.MustCompile(`^(0|[1-9][0-9]{0,15})$`),
	"slug": regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,127}$`),
}

var bodyMethods = map[string]bool{"POST": true, "PUT": true, "PATCH": true}
var methods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}

type rawRoute struct {
	ID           string            `toml:"id"`
	Method       string            `toml:"method"`
	Path         string            `toml:"path"`
	Access       string            `toml:"access"`
	PublicReason string            `toml:"public_reason"`
	Scopes       []string          `toml:"scopes"`
	Params       map[string]string `toml:"params"`
	Query        string            `toml:"query"`
	Input        string            `toml:"input"`
	Output       string            `toml:"output"`
	Status       int               `toml:"status"`
	Rate         string            `toml:"rate"`
	Idempotent   bool              `toml:"idempotent"`
	Handler      string            `toml:"handler"`
	Unit         string            `toml:"unit"`
	View         string            `toml:"view"`
	Redirect     string            `toml:"redirect"`
}

type segment struct {
	literal string
	param   string
}

// Route is a validated route.
type Route struct {
	ID           string
	Method       string
	Path         string
	Access       string
	PublicReason string
	Scopes       []string
	Params       map[string]string
	Query        *schema.Schema
	Input        *schema.Schema
	Output       *schema.Schema
	QueryFile    string
	InputFile    string
	OutputFile   string
	Status       int
	Rate         *config.Rate
	Idempotent   bool
	Handler      string
	Unit         string // owning unit; empty = gateway
	View         string // app/views/<View>.matcho; empty for API routes
	Redirect     string // where a page form goes after success

	segs []segment
}

// Contract is the set of routes.
type Contract struct {
	Routes []*Route
	// Models are the models of contract/models/, by name.
	Models model.Set
	// Resources are the [[resource]] tables, in file order.
	Resources []Resource
	byID      map[string]*Route
}

// ByID returns a route by id.
func (c *Contract) ByID(id string) *Route { return c.byID[id] }

// Load lit <root>/contract/routes.toml.
func Load(root string) (*Contract, error) {
	dir := filepath.Join(root, "contract")
	raw, err := os.ReadFile(filepath.Join(dir, "routes.toml"))
	if err != nil {
		return nil, i18n.Errorf("contract: %w", err)
	}
	var doc struct {
		Route    []rawRoute    `toml:"route"`
		Resource []rawResource `toml:"resource"`
	}
	md, err := toml.Decode(string(raw), &doc)
	if err != nil {
		return nil, i18n.Errorf("contract: %w", err)
	}
	if und := md.Undecoded(); len(und) > 0 {
		keys := make([]string, len(und))
		for i, k := range und {
			keys[i] = k.String()
		}
		return nil, i18n.Errorf("contract: unknown keys: %s", strings.Join(keys, ", "))
	}

	models, err := model.Load(root)
	if err != nil {
		return nil, err
	}
	schemas, err := os.OpenRoot(dir) // reads confined to contract/ (no "../")
	if err != nil {
		return nil, err
	}
	defer schemas.Close()
	src := source{root: schemas, models: models}

	c := &Contract{byID: map[string]*Route{}, Models: models}
	seen := map[string]string{}
	var errs []error
	for i, rs := range doc.Resource {
		routes, err := expand(rs, models)
		if err != nil {
			label := rs.Name
			if label == "" {
				label = fmt.Sprintf("#%d", i+1)
			}
			errs = append(errs, i18n.Errorf("resource %s: %w", label, err))
			continue
		}
		doc.Route = append(doc.Route, routes...)
		var acts []string
		for _, a := range Actions {
			for _, w := range rs.Actions {
				if a == w {
					acts = append(acts, a)
				}
			}
		}
		with := append([]string(nil), rs.With...)
		seams := append([]string(nil), rs.Seam...)
		sort.Strings(with)
		sort.Strings(seams)
		c.Resources = append(c.Resources, Resource{Name: rs.Name, Model: rs.Model, Actions: acts, Page: !IsAPIPath(rs.Path), With: with, Seams: seams})
	}
	for i, rr := range doc.Route {
		r, err := build(rr, src)
		if err != nil {
			label := rr.ID
			if label == "" {
				label = fmt.Sprintf("#%d", i+1)
			}
			errs = append(errs, i18n.Errorf("route %s: %w", label, err))
			continue
		}
		if c.byID[r.ID] != nil {
			errs = append(errs, i18n.Errorf("route %s: duplicate id", r.ID))
			continue
		}
		key := r.Method + " " + r.shape()
		if other, dup := seen[key]; dup {
			errs = append(errs, i18n.Errorf("route %s: same method and path as %s", r.ID, other))
			continue
		}
		seen[key] = r.ID
		c.byID[r.ID] = r
		c.Routes = append(c.Routes, r)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	sort.SliceStable(c.Routes, func(i, j int) bool { return c.Routes[i].ID < c.Routes[j].ID })
	return c, nil
}

func build(rr rawRoute, schemas source) (*Route, error) {
	r := &Route{
		ID: rr.ID, Method: rr.Method, Path: rr.Path, Access: rr.Access,
		PublicReason: strings.TrimSpace(rr.PublicReason), Scopes: rr.Scopes,
		Params: rr.Params, Status: rr.Status, Idempotent: rr.Idempotent, Handler: rr.Handler, Unit: rr.Unit,
		QueryFile: rr.Query, InputFile: rr.Input, OutputFile: rr.Output,
		View: rr.View, Redirect: rr.Redirect,
	}
	if !idRe.MatchString(r.ID) {
		return nil, i18n.New("invalid id (resource.action form)")
	}
	if !methods[r.Method] {
		return nil, i18n.Errorf("method %q not accepted", r.Method)
	}

	switch r.Access {
	case "":
		return nil, i18n.New("`access` is required, there is no default")
	case AccessPublic:
		if len(r.PublicReason) < 10 {
			return nil, i18n.New("public route without `public_reason`")
		}
		if len(r.Scopes) > 0 {
			return nil, i18n.New("scopes are forbidden on a public route")
		}
	case AccessSession:
		if len(r.Scopes) > 0 {
			return nil, i18n.New("scopes are reserved for access = \"scope\"")
		}
	case AccessScope:
		if len(r.Scopes) == 0 {
			return nil, i18n.New("access = \"scope\" without `scopes`")
		}
		for _, s := range r.Scopes {
			if !scopeRe.MatchString(s) {
				return nil, i18n.Errorf("invalid scope %q (resource:action form)", s)
			}
		}
	default:
		return nil, i18n.Errorf("unknown access %q (public, session, scope)", r.Access)
	}

	if err := r.parsePath(); err != nil {
		return nil, err
	}

	var err error
	if r.Output, err = load(schemas, rr.Output, true); err != nil {
		return nil, i18n.Errorf("output: %w", err)
	}
	if bodyMethods[r.Method] {
		if r.Input, err = load(schemas, rr.Input, true); err != nil {
			return nil, i18n.Errorf("input: %w", err)
		}
	} else if rr.Input != "" {
		return nil, i18n.Errorf("input is forbidden for %s", r.Method)
	}
	if rr.Query != "" {
		if r.Query, err = load(schemas, rr.Query, false); err != nil {
			return nil, i18n.Errorf("query: %w", err)
		}
		if err := schema.CheckQuerySchema(r.Query); err != nil {
			return nil, err
		}
	}

	switch r.Status {
	case 0:
		r.Status = 200
		if r.Method == "POST" {
			r.Status = 201
		}
	case 200, 201, 202:
	default:
		return nil, i18n.Errorf("status %d is not accepted (200, 201, 202)", r.Status)
	}
	if rr.Rate != "" {
		rate, err := config.ParseRate(rr.Rate)
		if err != nil {
			return nil, err
		}
		r.Rate = &rate
	}
	if r.Idempotent && r.Method != "POST" && r.Method != "PATCH" {
		return nil, i18n.New("idempotent is reserved for POST and PATCH")
	}
	if err := r.checkPage(rr.Status); err != nil {
		return nil, err
	}
	if r.Handler == "" {
		r.Handler = r.ID
	}
	if !idRe.MatchString(r.Handler) {
		return nil, i18n.New("invalid handler")
	}
	return r, nil
}

func (r *Route) parsePath() error {
	if r.Path == "/" && r.View != "" {
		return nil
	}
	if strings.Contains(r.Path, "//") || !strings.HasPrefix(r.Path, "/") || strings.HasSuffix(r.Path, "/") {
		return i18n.Errorf("invalid path %q", r.Path)
	}
	parts := strings.Split(r.Path[1:], "/")
	if r.View != "" {
		if versionRe.MatchString(parts[0]) {
			return i18n.Errorf("page path %q: /vN/ is reserved for the API", r.Path)
		}
	} else if len(parts) < 2 || !versionRe.MatchString(parts[0]) {
		return i18n.Errorf("path %q: /vN/ version prefix is required", r.Path)
	}
	used := map[string]bool{}
	for _, p := range parts {
		if m := paramRe.FindStringSubmatch(p); m != nil {
			name := m[1]
			if used[name] {
				return i18n.Errorf("parameter {%s} repeated", name)
			}
			if _, ok := ParamFormats[r.Params[name]]; !ok {
				return i18n.Errorf("parameter {%s}: declare its format in params (uuid, int, slug)", name)
			}
			used[name] = true
			r.segs = append(r.segs, segment{param: name})
			continue
		}
		if !literalRe.MatchString(p) {
			return i18n.Errorf("invalid segment %q", p)
		}
		r.segs = append(r.segs, segment{literal: p})
	}
	for name := range r.Params {
		if !used[name] {
			return i18n.Errorf("params.%s is declared but missing from the path", name)
		}
	}
	return nil
}

func (r *Route) shape() string {
	var b strings.Builder
	for _, s := range r.segs {
		b.WriteByte('/')
		if s.param != "" {
			b.WriteString("{}")
		} else {
			b.WriteString(s.literal)
		}
	}
	return b.String()
}

// source resolves schema references: files under contract/schemas/ or
// schemas derived from contract/models/.
type source struct {
	root   *os.Root
	models model.Set
}

func load(src source, rel string, required bool) (*schema.Schema, error) {
	if rel == "" {
		if required {
			return nil, i18n.New("schema is required")
		}
		return nil, nil
	}
	if name, kind, ok := model.ParseRef(rel); ok {
		raw, err := src.models.Schema(name, kind)
		if err != nil {
			return nil, err
		}
		data, err := model.Canonical(raw)
		if err != nil {
			return nil, err
		}
		return schema.Compile(data)
	}
	root := src.root
	clean := path.Clean(rel)
	if clean != rel || !strings.HasPrefix(clean, "schemas/") || !strings.HasSuffix(clean, ".json") {
		return nil, i18n.Errorf("%q: schemas/<name>.json path expected", rel)
	}
	f, err := root.Open(filepath.FromSlash(clean))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, err
	}
	s, err := schema.Compile(data)
	if err != nil {
		return nil, i18n.Errorf("%s: %w", rel, err)
	}
	if !s.Has("object") || len(s.Types) != 1 {
		return nil, i18n.Errorf("%s: the root must be of type object", rel)
	}
	return s, nil
}

// Match finds the route for the method and the path (escaped form).
// Without a route for that method, allowed lists the methods accepted on the path.
// Literal segments win over parameters.
func (c *Contract) Match(method, escapedPath string) (*Route, map[string]string, []string) {
	if !strings.HasPrefix(escapedPath, "/") {
		return nil, nil, nil
	}
	raw := strings.Split(escapedPath[1:], "/")
	if escapedPath == "/" {
		raw = nil
	}
	parts := make([]string, len(raw))
	for i, p := range raw {
		u, err := url.PathUnescape(p)
		if err != nil || u == "" || strings.ContainsAny(u, "/\x00") {
			return nil, nil, nil
		}
		parts[i] = u
	}

	var best *Route
	var bestParams map[string]string
	bestScore := -1
	allowedSet := map[string]bool{}
	for _, r := range c.Routes {
		params, score, ok := r.match(parts)
		if !ok {
			continue
		}
		allowedSet[r.Method] = true
		if r.Method == method && score > bestScore {
			best, bestParams, bestScore = r, params, score
		}
	}
	if best != nil {
		return best, bestParams, nil
	}
	allowed := make([]string, 0, len(allowedSet))
	for m := range allowedSet {
		allowed = append(allowed, m)
	}
	sort.Strings(allowed)
	return nil, nil, allowed
}

// match returns the parameters and a score (number of literals).
// A parameter in an invalid format does not match (404, nothing leaks).
func (r *Route) match(parts []string) (map[string]string, int, bool) {
	if len(parts) != len(r.segs) {
		return nil, 0, false
	}
	params := map[string]string{}
	score := 0
	for i, s := range r.segs {
		if s.param == "" {
			if s.literal != parts[i] {
				return nil, 0, false
			}
			score++
			continue
		}
		if !ParamFormats[r.Params[s.param]].MatchString(parts[i]) {
			return nil, 0, false
		}
		params[s.param] = parts[i]
	}
	return params, score, true
}

// IsPage reports an HTML page route.
func (r *Route) IsPage() bool { return r.View != "" }

// IsAPIPath reports a path under /v<N>/, answered in JSON.
func IsAPIPath(p string) bool {
	first, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
	return versionRe.MatchString(first)
}

var (
	viewRe        = regexp.MustCompile(`^[a-z0-9_-]+(/[a-z0-9_-]+)*$`)
	placeholderRe = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)
	redirectRe    = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)
)

// RedirectNames lists the {name} placeholders of the redirect path.
func (r *Route) RedirectNames() []string {
	var out []string
	for _, m := range placeholderRe.FindAllStringSubmatch(r.Redirect, -1) {
		out = append(out, m[1])
	}
	return out
}

func (r *Route) checkPage(status int) error {
	if r.View == "" {
		if r.Redirect != "" {
			return i18n.New("redirect is reserved for page routes (view)")
		}
		return nil
	}
	if !viewRe.MatchString(r.View) {
		return i18n.Errorf("invalid view name %q", r.View)
	}
	if r.Method != "GET" && r.Method != "POST" {
		return i18n.Errorf("a page accepts GET or POST, not %s", r.Method)
	}
	if status != 0 || r.Idempotent {
		return i18n.New("status and idempotent are not used by page routes")
	}
	if r.Method == "GET" {
		if r.Redirect != "" {
			return i18n.New("redirect is only used by POST pages")
		}
		return nil
	}
	r.Status = 303
	if r.Redirect == "" {
		return i18n.New("a POST page requires redirect")
	}
	if err := schema.CheckQuerySchema(r.Input); err != nil {
		return i18n.Errorf("input: %w", err)
	}
	rest := placeholderRe.ReplaceAllString(r.Redirect, "x")
	if !redirectRe.MatchString(rest) || strings.HasPrefix(rest, "//") {
		return i18n.Errorf("redirect %q: local path expected", r.Redirect)
	}
	for _, name := range r.RedirectNames() {
		if _, ok := r.Params[name]; ok {
			continue
		}
		p := r.Output.Properties[name]
		if p == nil || !p.IsScalar() || !(p.Has("string") || p.Has("integer")) {
			return i18n.Errorf("redirect: {%s} is neither a parameter nor a string or integer output field", name)
		}
	}
	return nil
}
