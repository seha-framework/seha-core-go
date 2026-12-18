package contract

import (
	"regexp"
	"sort"
	"strings"

	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/model"
)

// rawResource is one [[resource]] of routes.toml: the routes of a model,
// expanded into ordinary routes.
type rawResource struct {
	Name              string              `toml:"name"`
	Model             string              `toml:"model"`
	Path              string              `toml:"path"`
	Access            string              `toml:"access"`
	PublicReason      string              `toml:"public_reason"`
	PublicWriteReason string              `toml:"public_write_reason"`
	Scopes            map[string][]string `toml:"scopes"`
	Rate              string              `toml:"rate"`
	Actions           []string            `toml:"actions"`
	With              []string            `toml:"with"`
	Seam              []string            `toml:"seam"`
}

// Resource is one [[resource]] table once expanded into routes.
type Resource struct {
	Name    string
	Model   string
	Actions []string // in the order of Actions
	Page    bool     // HTML pages rather than API routes
	With    []string // relations loaded by index and show, sorted
	Seams   []string // named filters of index, sorted
}

// suffix returns "+a+b" for the sorted, distinct names, or "".
func suffix(names []string) (string, bool) {
	s := append([]string(nil), names...)
	sort.Strings(s)
	for i := 1; i < len(s); i++ {
		if s[i] == s[i-1] {
			return "", false
		}
	}
	if len(s) == 0 {
		return "", true
	}
	return "+" + strings.Join(s, "+"), true
}

// Actions lists the resource actions in their fixed order.
var Actions = []string{"index", "show", "create", "update", "delete"}

var (
	resourceRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	pagePathRe = regexp.MustCompile(`^(/[a-z0-9_-]+)+$`)
)

func expand(rs rawResource, models model.Set) ([]rawRoute, error) {
	if !resourceRe.MatchString(rs.Name) {
		return nil, i18n.New("invalid resource name")
	}
	m := models[rs.Model]
	if m == nil {
		return nil, i18n.Errorf("unknown model %q", rs.Model)
	}
	page := !IsAPIPath(rs.Path)
	if page && !pagePathRe.MatchString(rs.Path) || !page && (strings.ContainsAny(rs.Path, "{}") || strings.HasSuffix(rs.Path, "/")) {
		return nil, i18n.New("path: /vN/... or a page path without parameters expected")
	}
	if len(rs.Actions) == 0 {
		return nil, i18n.New("actions is required")
	}
	want := map[string]bool{}
	for _, a := range rs.Actions {
		known := false
		for _, k := range Actions {
			known = known || k == a
		}
		if !known || want[a] {
			return nil, i18n.Errorf("unknown or repeated action %q", a)
		}
		want[a] = true
	}
	for a := range rs.Scopes {
		if !want[a] {
			return nil, i18n.Errorf("scopes.%s: no such action", a)
		}
	}
	rels, ok1 := suffix(rs.With)
	seams, ok2 := suffix(rs.Seam)
	if !ok1 || !ok2 {
		return nil, i18n.New("with and seam: repeated name")
	}
	if len(rs.With) > 0 && !want["index"] && !want["show"] {
		return nil, i18n.New("with needs the index or show action")
	}
	if len(rs.Seam) > 0 && !want["index"] {
		return nil, i18n.New("seam needs the index action")
	}
	idParam := map[string]string{"id": "uuid"}
	if m.Key == "serial" {
		idParam = map[string]string{"id": "int"}
	}
	var out []rawRoute
	for _, a := range Actions {
		if !want[a] {
			continue
		}
		r := rawRoute{ID: rs.Name + "." + a, Access: rs.Access, PublicReason: rs.PublicReason, Rate: rs.Rate}
		switch a {
		case "index":
			r.Method, r.Path, r.Query, r.Output = "GET", rs.Path, model.Ref(rs.Model, "query")+seams, model.Ref(rs.Model, "list")+rels
		case "show":
			r.Method, r.Path, r.Params, r.Output = "GET", rs.Path+"/{id}", idParam, model.Ref(rs.Model, "")+rels
		case "create":
			r.Method, r.Path, r.Input, r.Output = "POST", rs.Path, model.Ref(rs.Model, "create"), model.Ref(rs.Model, "")
		case "update":
			r.Method, r.Path, r.Params, r.Input, r.Output = "PATCH", rs.Path+"/{id}", idParam, model.Ref(rs.Model, "update"), model.Ref(rs.Model, "")
		case "delete":
			r.Method, r.Path, r.Params, r.Output = "DELETE", rs.Path+"/{id}", idParam, model.Ref(rs.Model, "deleted")
		}
		if page {
			r.View = rs.Name + "/" + a
			switch a {
			case "create":
				r.Redirect = rs.Path + "/{id}"
			case "update":
				r.Method, r.Redirect = "POST", rs.Path+"/{id}"
			case "delete":
				r.Method, r.Path, r.Input, r.Redirect = "POST", rs.Path+"/{id}/delete", model.Ref(rs.Model, "delete"), rs.Path
			}
		}
		if sc := rs.Scopes[a]; len(sc) > 0 {
			r.Access, r.Scopes, r.PublicReason = AccessScope, sc, ""
		} else if rs.Access == AccessPublic && a != "index" && a != "show" {
			if len(strings.TrimSpace(rs.PublicWriteReason)) < 10 {
				return nil, i18n.Errorf("action %s: a public resource writes only with `public_write_reason`", a)
			}
			r.PublicReason = rs.PublicWriteReason
		}
		out = append(out, r)
	}
	return out, nil
}
