package schema

import (
	"encoding/json"
	"math"
	"net/mail"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// MaxErrors bounds the number of errors returned (no amplification).
const MaxErrors = 50

// maxSafeInt: larger integers must travel as strings.
const maxSafeInt = 1<<53 - 1

// FieldError names a faulty field by JSON Pointer, with the rule it breaks.
type FieldError struct {
	Path string `json:"path"`
	Rule string `json:"rule"`
}

type validator struct{ errs []FieldError }

func (v *validator) add(path, rule string) {
	if len(v.errs) < MaxErrors {
		v.errs = append(v.errs, FieldError{Path: path, Rule: rule})
	}
}

// Validate checks x and returns the normalized value (strings in NFC).
func (s *Schema) Validate(x any) (any, []FieldError) {
	v := &validator{}
	out := v.check(s, x, "")
	sort.SliceStable(v.errs, func(i, j int) bool { return v.errs[i].Path < v.errs[j].Path })
	if len(v.errs) > 0 {
		return nil, v.errs
	}
	return out, nil
}

func typeOf(x any) string {
	switch t := x.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if _, err := t.Int64(); err == nil {
			return "integer"
		}
		return "number"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	}
	return "unknown"
}

func (v *validator) check(s *Schema, x any, path string) any {
	t := typeOf(x)
	ok := s.Has(t) || (t == "integer" && s.Has("number"))
	if !ok {
		v.add(path, "type")
		return nil
	}
	if s.Enum != nil && !inEnum(s.Enum, x) {
		v.add(path, "enum")
		return nil
	}
	switch t {
	case "object":
		return v.object(s, x.(map[string]any), path)
	case "array":
		return v.array(s, x.([]any), path)
	case "string":
		return v.str(s, x.(string), path)
	case "integer", "number":
		v.number(s, x.(json.Number), t, path)
	}
	return x
}

func (v *validator) object(s *Schema, m map[string]any, path string) any {
	out := make(map[string]any, len(m))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		sub, ok := s.Properties[k]
		p := path + "/" + EscapePointer(k)
		if !ok {
			v.add(p, "unknown_field") //: affectation de masse
			continue
		}
		out[k] = v.check(sub, m[k], p)
	}
	for _, r := range s.Required {
		if _, ok := m[r]; !ok {
			v.add(path+"/"+EscapePointer(r), "required")
		}
	}
	return out
}

func (v *validator) array(s *Schema, a []any, path string) any {
	if s.MinItems != nil && len(a) < *s.MinItems {
		v.add(path, "minItems")
	}
	if s.MaxItems != nil && len(a) > *s.MaxItems {
		v.add(path, "maxItems")
		return nil
	}
	out := make([]any, len(a))
	for i, e := range a {
		out[i] = v.check(s.Items, e, path+"/"+strconv.Itoa(i))
	}
	return out
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (v *validator) str(s *Schema, str, path string) any {
	for _, r := range str {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			v.add(path, "control_char")
			return nil
		}
	}
	if !norm.NFC.IsNormalString(str) {
		str = norm.NFC.String(str)
	}
	n := utf8.RuneCountInString(str)
	if s.MinLength != nil && n < *s.MinLength {
		v.add(path, "minLength")
	}
	max := s.MaxLength
	if max == nil {
		if b, ok := boundedFormats[s.Format]; ok {
			max = &b
		}
	}
	if max != nil && n > *max {
		v.add(path, "maxLength")
		return nil
	}
	if s.Pattern != nil && !s.Pattern.MatchString(str) {
		v.add(path, "pattern")
	}
	if s.Format != "" && !validFormat(s.Format, str) {
		v.add(path, "format")
	}
	return str
}

func validFormat(f, s string) bool {
	switch f {
	case "uuid":
		return uuidRe.MatchString(s)
	case "date-time":
		_, err := time.Parse(time.RFC3339, s)
		return err == nil
	case "date":
		_, err := time.Parse(time.DateOnly, s)
		return err == nil
	case "email":
		a, err := mail.ParseAddress(s)
		at := strings.LastIndexByte(s, '@')
		return err == nil && a.Address == s && a.Name == "" && at > 0 && at <= 64 &&
			strings.Contains(s[at+1:], ".") && !strings.ContainsAny(s, " <>\"")
	case "uri":
		u, err := url.Parse(s)
		return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
	}
	return false
}

func (v *validator) number(s *Schema, num json.Number, t, path string) {
	f, err := num.Float64()
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		v.add(path, "type")
		return
	}
	if t == "integer" && math.Abs(f) > maxSafeInt {
		v.add(path, "range")
		return
	}
	if s.Minimum != nil && f < *s.Minimum {
		v.add(path, "minimum")
	}
	if s.Maximum != nil && f > *s.Maximum {
		v.add(path, "maximum")
	}
}

func inEnum(enum []any, x any) bool {
	for _, e := range enum {
		if en, ok := e.(json.Number); ok {
			if xn, ok := x.(json.Number); ok {
				a, _ := en.Float64()
				b, _ := xn.Float64()
				if a == b {
					return true
				}
			}
			continue
		}
		if reflect.DeepEqual(e, x) {
			return true
		}
	}
	return false
}
