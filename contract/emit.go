package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
)

// errorStatuses lists, per route, the error responses the gateway can return.
func errorStatuses(r *Route) []int {
	s := []int{400}
	if r.Access != AccessPublic {
		s = append(s, 401)
	}
	if r.Access == AccessScope || r.Input != nil {
		s = append(s, 403)
	}
	if len(r.Params) > 0 {
		s = append(s, 404)
	}
	if r.Input != nil {
		s = append(s, 413, 415)
	}
	if r.Idempotent {
		s = append(s, 409)
	}
	s = append(s, 422, 429, 500, 503)
	sort.Ints(s)
	return s
}

var statusText = map[int]string{
	200: "OK", 201: "Created", 202: "Accepted", 400: "Bad Request", 401: "Unauthorized",
	403: "Forbidden", 404: "Not Found", 409: "Conflict", 413: "Content Too Large",
	415: "Unsupported Media Type", 422: "Unprocessable Content", 429: "Too Many Requests",
	500: "Internal Server Error", 503: "Service Unavailable",
}

var paramSchemas = map[string]map[string]any{
	"uuid": {"type": "string", "format": "uuid", "maxLength": 36},
	"int":  {"type": "string", "pattern": ParamFormats["int"].String(), "maxLength": 16},
	"slug": {"type": "string", "pattern": ParamFormats["slug"].String(), "maxLength": 128},
}

// SchemaName is the component name of a schema file: "schemas/a.b.in.json" -> "a.b.in".
// A derived schema keeps its name with "." for ":": "model:post.create" -> "model.post.create".
func SchemaName(file string) string {
	if rest, ok := strings.CutPrefix(file, "model:"); ok {
		return "model." + rest
	}
	return strings.TrimSuffix(path.Base(file), ".json")
}

func ref(file string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + SchemaName(file)}
}

// OpenAPI renders the contract as an OpenAPI 3.1 document. The output is
// canonical: object keys sorted, two-space indentation, no HTML escaping,
// one trailing newline.
func (c *Contract) OpenAPI(title, version string) ([]byte, error) {
	schemas := map[string]any{}
	add := func(file string, raw map[string]any) error {
		name := SchemaName(file)
		if prev, ok := schemas[name]; ok {
			a, _ := json.Marshal(prev)
			b, _ := json.Marshal(clean(raw))
			if !bytes.Equal(a, b) {
				return fmt.Errorf("two schemas share the component name %q", name)
			}
			return nil
		}
		schemas[name] = clean(raw)
		return nil
	}

	paths := map[string]any{}
	for _, r := range c.Routes {
		if r.IsPage() {
			continue
		}
		op := map[string]any{
			"operationId":   r.ID,
			"x-seha-access": r.Access,
			"tags":          []any{strings.SplitN(r.ID, ".", 2)[0]},
		}
		switch r.Access {
		case AccessPublic:
			op["security"] = []any{}
			op["x-seha-public-reason"] = r.PublicReason
		case AccessSession:
			op["security"] = []any{map[string]any{"bearer": []any{}}}
		case AccessScope:
			sc := make([]any, len(r.Scopes))
			for i, s := range r.Scopes {
				sc[i] = s
			}
			op["security"] = []any{map[string]any{"bearer": sc}}
		}
		if r.Rate != nil {
			op["x-seha-rate"] = r.Rate.String()
		}
		if r.Unit != "" {
			op["x-seha-unit"] = r.Unit
		}

		var params []any
		for _, seg := range r.segs {
			if seg.param == "" {
				continue
			}
			params = append(params, map[string]any{
				"name": seg.param, "in": "path", "required": true,
				"schema": paramSchemas[r.Params[seg.param]],
			})
		}
		if r.Query != nil {
			if err := add(r.QueryFile, r.Query.Raw); err != nil {
				return nil, err
			}
			req := map[string]bool{}
			for _, k := range r.Query.Required {
				req[k] = true
			}
			names := make([]string, 0, len(r.Query.Properties))
			for k := range r.Query.Properties {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				params = append(params, map[string]any{
					"name": k, "in": "query", "required": req[k],
					"schema": clean(r.Query.Properties[k].Raw),
				})
			}
		}
		if r.Idempotent {
			params = append(params, map[string]any{
				"name": "Idempotency-Key", "in": "header", "required": true,
				"schema": map[string]any{"type": "string", "minLength": 16, "maxLength": 128},
			})
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if r.Input != nil {
			if err := add(r.InputFile, r.Input.Raw); err != nil {
				return nil, err
			}
			op["requestBody"] = map[string]any{
				"required": true,
				"content":  map[string]any{"application/json": map[string]any{"schema": ref(r.InputFile)}},
			}
		}
		if err := add(r.OutputFile, r.Output.Raw); err != nil {
			return nil, err
		}

		responses := map[string]any{
			fmt.Sprint(r.Status): map[string]any{
				"description": statusText[r.Status],
				"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
					"type": "object", "additionalProperties": false, "required": []any{"ok", "data", "meta"},
					"properties": map[string]any{
						"ok":   map[string]any{"const": true},
						"data": ref(r.OutputFile),
						"meta": map[string]any{"$ref": "#/components/schemas/seha.meta"},
					},
				}}},
			},
		}
		for _, st := range errorStatuses(r) {
			responses[fmt.Sprint(st)] = map[string]any{"$ref": fmt.Sprintf("#/components/responses/E%d", st)}
		}
		op["responses"] = responses

		p := r.Path
		item, _ := paths[p].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[p] = item
		}
		item[strings.ToLower(r.Method)] = op
	}

	schemas["seha.meta"] = map[string]any{
		"type": "object", "required": []any{"trace"},
		"properties": map[string]any{
			"trace": map[string]any{"type": "string", "maxLength": 32},
			"page": map[string]any{
				"type": "object", "required": []any{"limit"}, "additionalProperties": false,
				"properties": map[string]any{
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
					"next":  map[string]any{"type": "string", "maxLength": 512},
				},
			},
		},
	}
	schemas["seha.error"] = map[string]any{
		"type": "object", "additionalProperties": false, "required": []any{"ok", "error", "meta"},
		"properties": map[string]any{
			"ok": map[string]any{"const": false},
			"error": map[string]any{
				"type": "object", "required": []any{"code", "kind", "message"},
				"properties": map[string]any{
					"code":    map[string]any{"type": "string", "pattern": "^SEHA-[A-Z]+-[0-9]{4}$"},
					"kind":    map[string]any{"type": "string"},
					"message": map[string]any{"type": "string"},
					"fields": map[string]any{"type": "array", "items": map[string]any{
						"type": "object", "required": []any{"path", "rule"},
						"properties": map[string]any{
							"path": map[string]any{"type": "string"},
							"rule": map[string]any{"type": "string"},
						},
					}},
				},
			},
			"meta": map[string]any{"$ref": "#/components/schemas/seha.meta"},
		},
	}
	responses := map[string]any{}
	for st, text := range statusText {
		if st < 400 {
			continue
		}
		responses[fmt.Sprintf("E%d", st)] = map[string]any{
			"description": text,
			"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/seha.error"}}},
		}
	}

	doc := map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]any{"title": title, "version": version},
		"paths":   paths,
		"components": map[string]any{
			"schemas":   schemas,
			"responses": responses,
			"securitySchemes": map[string]any{
				"bearer": map[string]any{"type": "http", "scheme": "bearer", "bearerFormat": "PASETO v4.public"},
			},
		},
	}
	return canonical(doc)
}

// clean drops the keywords that only make sense in a standalone file.
func clean(raw map[string]any) map[string]any {
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		if k == "$schema" || k == "$id" {
			continue
		}
		out[k] = v
	}
	return out
}

func canonical(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
