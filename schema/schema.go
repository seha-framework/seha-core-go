// Package schema implements the "SEHA dialect" of JSON Schema 2020-12:
// a closed subset, the same in every core.
//
// Compilation rules (a failure prevents start-up):
//   - unknown keyword: error (no keyword is silently ignored);
//   - `type` is required everywhere;
//   - object: `additionalProperties: false` is required;
//   - string: `maxLength` is required, except with `enum` or a bounded format;
//   - array: `items` and `maxItems` are required.
package schema

import (
	"encoding/json"
	"github.com/seha-framework/seha-core-go/i18n"
	"regexp"
	"sort"
	"strings"

	"github.com/seha-framework/seha-core-go/strictjson"
)

// Draft is the only value accepted for $schema.
const Draft = "https://json-schema.org/draft/2020-12/schema"

var allowed = map[string]bool{
	"$schema": true, "$id": true, "title": true, "description": true,
	"type": true, "enum": true, "format": true,
	"properties": true, "required": true, "additionalProperties": true,
	"items": true, "minItems": true, "maxItems": true,
	"minLength": true, "maxLength": true, "pattern": true,
	"minimum": true, "maximum": true,
	"x-seha-secret": true,
}

var types = map[string]bool{
	"object": true, "array": true, "string": true, "integer": true,
	"number": true, "boolean": true, "null": true,
}

// bounded formats: the maximum length is implicit.
var boundedFormats = map[string]int{"uuid": 36, "date-time": 35, "date": 10, "email": 254}

var knownFormats = map[string]bool{"uuid": true, "date-time": true, "date": true, "email": true, "uri": true}

// Schema is a compiled schema.
type Schema struct {
	Types       []string
	Properties  map[string]*Schema
	Required    []string
	Items       *Schema
	MinItems    *int
	MaxItems    *int
	MinLength   *int
	MaxLength   *int
	Pattern     *regexp.Regexp
	Format      string
	Enum        []any
	Minimum     *float64
	Maximum     *float64
	Secret      bool
	Description string

	// Raw is the source document, kept for the OpenAPI export.
	Raw map[string]any
}

// Has reports whether type t is accepted.
func (s *Schema) Has(t string) bool {
	for _, x := range s.Types {
		if x == t {
			return true
		}
	}
	return false
}

// Compile reads and checks a JSON schema.
func Compile(data []byte) (*Schema, error) {
	v, err := strictjson.Parse(data, 64)
	if err != nil {
		return nil, err
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, i18n.New("the schema must be a JSON object")
	}
	if d, ok := root["$schema"]; ok && d != Draft {
		return nil, i18n.Errorf("$schema must be %q", Draft)
	}
	return compile(root, "#")
}

func compile(n map[string]any, at string) (*Schema, error) {
	s := &Schema{Raw: n}
	keys := make([]string, 0, len(n))
	for k := range n {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !allowed[k] {
			return nil, i18n.Errorf("%s: keyword %q is not accepted by the SEHA dialect", at, k)
		}
	}

	switch t := n["type"].(type) {
	case string:
		s.Types = []string{t}
	case []any:
		for _, x := range t {
			str, ok := x.(string)
			if !ok {
				return nil, i18n.Errorf("%s: invalid type", at)
			}
			s.Types = append(s.Types, str)
		}
	case nil:
		return nil, i18n.Errorf("%s: `type` is required", at)
	default:
		return nil, i18n.Errorf("%s: invalid `type`", at)
	}
	if len(s.Types) == 0 || len(s.Types) > 2 {
		return nil, i18n.Errorf("%s: one type, or one type and null", at)
	}
	for _, t := range s.Types {
		if !types[t] {
			return nil, i18n.Errorf("%s: unknown type %q", at, t)
		}
	}
	if len(s.Types) == 2 && !s.Has("null") {
		return nil, i18n.Errorf("%s: two types only as [T, \"null\"]", at)
	}

	var err error
	if s.MinItems, err = intKw(n, "minItems", at); err != nil {
		return nil, err
	}
	if s.MaxItems, err = intKw(n, "maxItems", at); err != nil {
		return nil, err
	}
	if s.MinLength, err = intKw(n, "minLength", at); err != nil {
		return nil, err
	}
	if s.MaxLength, err = intKw(n, "maxLength", at); err != nil {
		return nil, err
	}
	if s.Minimum, err = numKw(n, "minimum", at); err != nil {
		return nil, err
	}
	if s.Maximum, err = numKw(n, "maximum", at); err != nil {
		return nil, err
	}
	if v, ok := n["description"].(string); ok {
		s.Description = v
	}
	if v, ok := n["x-seha-secret"]; ok {
		b, isBool := v.(bool)
		if !isBool {
			return nil, i18n.Errorf("%s: x-seha-secret must be a boolean", at)
		}
		s.Secret = b
	}
	if v, ok := n["format"]; ok {
		f, isStr := v.(string)
		if !isStr || !knownFormats[f] {
			return nil, i18n.Errorf("%s: unknown format %v", at, v)
		}
		s.Format = f
	}
	if v, ok := n["pattern"]; ok {
		p, isStr := v.(string)
		if !isStr {
			return nil, i18n.Errorf("%s: pattern must be a string", at)
		}
		if s.Pattern, err = regexp.Compile(p); err != nil {
			return nil, i18n.Errorf("%s: pattern: %v", at, err)
		}
	}
	if v, ok := n["enum"]; ok {
		arr, isArr := v.([]any)
		if !isArr || len(arr) == 0 {
			return nil, i18n.Errorf("%s: enum must be a non-empty array", at)
		}
		s.Enum = arr
	}

	if s.Has("object") {
		if ap, ok := n["additionalProperties"]; !ok || ap != false {
			return nil, i18n.Errorf("%s: objects require additionalProperties: false", at)
		}
		s.Properties = map[string]*Schema{}
		if props, ok := n["properties"]; ok {
			pm, isMap := props.(map[string]any)
			if !isMap {
				return nil, i18n.Errorf("%s: properties must be an object", at)
			}
			for name, sub := range pm {
				sm, isMap := sub.(map[string]any)
				if !isMap {
					return nil, i18n.Errorf("%s/properties/%s: object expected", at, name)
				}
				c, err := compile(sm, at+"/properties/"+name)
				if err != nil {
					return nil, err
				}
				s.Properties[name] = c
			}
		}
		if req, ok := n["required"]; ok {
			arr, isArr := req.([]any)
			if !isArr {
				return nil, i18n.Errorf("%s: required must be an array", at)
			}
			for _, r := range arr {
				name, isStr := r.(string)
				if !isStr || s.Properties[name] == nil {
					return nil, i18n.Errorf("%s: required %v is missing from properties", at, r)
				}
				s.Required = append(s.Required, name)
			}
		}
	} else if _, ok := n["properties"]; ok {
		return nil, i18n.Errorf("%s: properties on a non-object type", at)
	}

	if s.Has("array") {
		items, ok := n["items"].(map[string]any)
		if !ok {
			return nil, i18n.Errorf("%s: array without `items`", at)
		}
		if s.MaxItems == nil {
			return nil, i18n.Errorf("%s: arrays require maxItems", at)
		}
		if s.Items, err = compile(items, at+"/items"); err != nil {
			return nil, err
		}
	}

	if s.Has("string") && s.MaxLength == nil && s.Enum == nil {
		if _, bounded := boundedFormats[s.Format]; !bounded {
			return nil, i18n.Errorf("%s: strings require maxLength", at)
		}
	}
	return s, nil
}

func intKw(n map[string]any, k, at string) (*int, error) {
	v, ok := n[k]
	if !ok {
		return nil, nil
	}
	num, isNum := v.(json.Number)
	if !isNum {
		return nil, i18n.Errorf("%s: %s must be an integer", at, k)
	}
	i, err := num.Int64()
	if err != nil || i < 0 || i > 1<<24 {
		return nil, i18n.Errorf("%s: %s out of range", at, k)
	}
	x := int(i)
	return &x, nil
}

func numKw(n map[string]any, k, at string) (*float64, error) {
	v, ok := n[k]
	if !ok {
		return nil, nil
	}
	num, isNum := v.(json.Number)
	if !isNum {
		return nil, i18n.Errorf("%s: %s must be a number", at, k)
	}
	f, err := num.Float64()
	if err != nil {
		return nil, i18n.Errorf("%s: invalid %s", at, k)
	}
	return &f, nil
}

// IsScalar reports a simple type (for query parameters).
func (s *Schema) IsScalar() bool {
	for _, t := range s.Types {
		if t == "object" || t == "array" {
			return false
		}
	}
	return true
}

// EscapePointer escapes a JSON Pointer segment (RFC 6901).
func EscapePointer(s string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(s)
}
