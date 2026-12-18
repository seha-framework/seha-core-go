package schema

import (
	"encoding/json"
	"github.com/seha-framework/seha-core-go/i18n"
	"net/url"
	"regexp"
	"sort"
)

// jsonNumber: JSON number grammar (RFC 8259), no hexadecimal, Inf or NaN.
var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// ErrParamRepeated reports a repeated parameter not declared as an array.
var ErrParamRepeated = i18n.Sentinel("repeated parameter")

// CheckQuerySchema checks that a schema fits query parameters:
// an object whose properties are scalars or arrays of scalars.
func CheckQuerySchema(s *Schema) error {
	if !s.Has("object") {
		return i18n.New("query schema: object expected")
	}
	for name, p := range s.Properties {
		if p.Has("array") {
			if !p.Items.IsScalar() {
				return i18n.Errorf("query schema: %s: array of scalars expected", name)
			}
			continue
		}
		if !p.IsScalar() {
			return i18n.Errorf("query schema: %s: scalar expected", name)
		}
	}
	return nil
}

// CoerceQuery converts text parameters according to the schema, then validates them.
// s may be nil: every parameter is then refused.
func CoerceQuery(s *Schema, vals url.Values) (map[string]any, []FieldError, error) {
	if len(vals) == 0 && (s == nil || len(s.Required) == 0) {
		return map[string]any{}, nil, nil
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	if s == nil {
		var errs []FieldError
		for _, k := range keys {
			errs = append(errs, FieldError{Path: "/" + EscapePointer(k), Rule: "unknown_field"})
		}
		return nil, errs, nil
	}

	raw := make(map[string]any, len(vals))
	for _, k := range keys {
		vs := vals[k]
		p := s.Properties[k]
		if p == nil {
			raw[k] = vs[0] // reported as unknown_field by Validate
			continue
		}
		if p.Has("array") {
			arr := make([]any, len(vs))
			for i, x := range vs {
				arr[i] = scalar(p.Items, x)
			}
			raw[k] = arr
			continue
		}
		if len(vs) > 1 {
			return nil, nil, ErrParamRepeated
		}
		raw[k] = scalar(p, vs[0])
	}
	out, errs := s.Validate(raw)
	if errs != nil {
		return nil, errs, nil
	}
	return out.(map[string]any), nil, nil
}

func scalar(s *Schema, x string) any {
	switch {
	case s.Has("integer") || s.Has("number"):
		if jsonNumber.MatchString(x) {
			return json.Number(x)
		}
	case s.Has("boolean"):
		switch x {
		case "true":
			return true
		case "false":
			return false
		}
	}
	return x
}
