package matcho

import (
	"errors"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/schema"
)

// ErrorPageCodes are the statuses that app/views/errors/<code>.matcho may render.
var ErrorPageCodes = map[int]bool{400: true, 401: true, 403: true, 404: true, 405: true, 413: true, 415: true, 429: true, 500: true, 503: true}

// LoadProject loads app/views of a project and checks every view against the
// schemas of the page routes that use it, and the error pages. It returns
// nil when the contract declares no page.
func LoadProject(root string, c *contract.Contract) (*Set, error) {
	uses := map[string][]Use{}
	for _, r := range c.Routes {
		if !r.IsPage() {
			continue
		}
		u := Use{}
		if r.Method == http.MethodGet {
			u.Output = r.Output
		} else {
			u.Input = r.Input
		}
		uses[r.View] = append(uses[r.View], u)
	}
	if len(uses) == 0 {
		return nil, nil
	}
	set, err := LoadModels(filepath.Join(root, "app", "views"), c.Models)
	if err != nil {
		return nil, i18n.Errorf("app/views: %w", err)
	}
	var errs []error
	for _, view := range sortedKeys(uses) {
		if !set.Has(view) {
			errs = append(errs, i18n.Errorf("view %q: app/views/%s.matcho is missing", view, view))
			continue
		}
		if err := set.Check(view, uses[view]); err != nil {
			errs = append(errs, err)
		}
	}
	errOut := &schema.Schema{Types: []string{"object"}, Properties: map[string]*schema.Schema{
		"status": {Types: []string{"integer"}}, "message": {Types: []string{"string"}},
	}}
	for _, code := range slices.Sorted(maps.Keys(ErrorPageCodes)) {
		v := "errors/" + strconv.Itoa(code)
		if set.Has(v) {
			if err := set.Check(v, []Use{{Output: errOut}}); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return set, nil
}
