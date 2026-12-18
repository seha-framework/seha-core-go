package matcho

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/schema"
)

// Use is one route that renders a view: GET pages give their output schema,
// form pages their input schema.
type Use struct {
	Output *schema.Schema
	Input  *schema.Schema
}

// Reserved top-level names.
var reserved = []string{"user", "form", "loop"}

func object(props map[string]*schema.Schema) *schema.Schema {
	return &schema.Schema{Types: []string{"object"}, Properties: props}
}

func scalarSchema(t string) *schema.Schema { return &schema.Schema{Types: []string{t}} }

// Check compiles the names of a view against the schemas of the routes that
// use it: unknown fields, objects written as text and loops over non-arrays
// are refused.
func (s *Set) Check(view string, uses []Use) error {
	t, ok := s.t[view]
	if !ok || t.kind != kindPage {
		return i18n.Errorf("unknown view %q", view)
	}
	root := map[string]*schema.Schema{}
	raw := map[string]string{}
	inputs := map[string]*schema.Schema{}
	hasInput := false
	for _, u := range uses {
		if u.Input != nil {
			hasInput = true
			for k := range u.Input.Properties {
				inputs[k] = scalarSchema("string")
			}
		}
		if u.Output == nil {
			continue
		}
		for k, p := range u.Output.Properties {
			for _, r := range reserved {
				if k == r {
					return i18n.Errorf("view %s: the output field %q hides a reserved name", view, k)
				}
			}
			b, _ := json.Marshal(p.Raw)
			if prev, seen := raw[k]; seen && prev != string(b) {
				return i18n.Errorf("view %s: field %q has different schemas in the routes that use it", view, k)
			}
			raw[k] = string(b)
			root[k] = p
		}
	}
	root["user"] = &schema.Schema{Types: []string{"object", "null"}, Properties: map[string]*schema.Schema{
		"id":     scalarSchema("string"),
		"scopes": {Types: []string{"array"}, Items: scalarSchema("string")},
	}}
	bound := append([]string{}, t.fields...)
	if t.layout != "" {
		bound = append(bound, s.t["layouts/"+t.layout].fields...)
	}
	for _, n := range sortedKeys(s.t) {
		if s.t[n].kind == kindPart {
			bound = append(bound, s.t[n].fields...)
		}
	}
	for _, f := range bound {
		if _, ok := inputs[f]; !ok {
			inputs[f] = scalarSchema("string")
		}
	}
	if hasInput || len(bound) > 0 {
		root["form"] = object(map[string]*schema.Schema{
			"values":   object(inputs),
			"errors":   object(inputs),
			"messages": object(inputs),
		})
	}
	c := &checker{set: s, scopes: []map[string]*schema.Schema{root}}
	if err := c.nodes(t, t.body); err != nil {
		return err
	}
	for _, name := range sortedKeys(t.fills) {
		if err := c.nodes(t, t.fills[name]); err != nil {
			return err
		}
	}
	if t.layout != "" {
		l := s.t["layouts/"+t.layout]
		return c.nodes(l, l.body)
	}
	return nil
}

type checker struct {
	set    *Set
	scopes []map[string]*schema.Schema
}

func (c *checker) resolve(t *template, path []string, line int) (*schema.Schema, error) {
	var cur *schema.Schema
	for i := len(c.scopes) - 1; i >= 0 && cur == nil; i-- {
		cur = c.scopes[i][path[0]]
	}
	if cur == nil {
		return nil, i18n.Errorf("%s:%d: unknown name %q", t.file(), line, path[0])
	}
	for i, seg := range path[1:] {
		at := strings.Join(path[:i+1], ".")
		if _, err := strconv.Atoi(seg); err == nil && cur.Has("array") {
			cur = cur.Items
			continue
		}
		next := cur.Properties[seg]
		if !cur.Has("object") || next == nil {
			return nil, i18n.Errorf("%s:%d: %q has no field %q", t.file(), line, at, seg)
		}
		cur = next
	}
	return cur, nil
}

func (c *checker) scalar(t *template, path []string, line int) error {
	s, err := c.resolve(t, path, line)
	if err != nil {
		return err
	}
	if s.Has("object") || s.Has("array") {
		return i18n.Errorf("%s:%d: { %s } is an object or an array", t.file(), line, strings.Join(path, "."))
	}
	return nil
}

func (c *checker) nodes(t *template, nodes []node) error {
	for _, n := range nodes {
		switch x := n.(type) {
		case *value:
			if err := c.scalar(t, x.path, x.line); err != nil {
				return err
			}
		case *tag:
			for _, p := range x.parts {
				if a, ok := p.(*attr); ok {
					for _, pc := range a.pieces {
						if pc.path == nil {
							continue
						}
						if err := c.scalar(t, pc.path, a.line); err != nil {
							return err
						}
					}
				}
			}
		case *ifNode:
			for _, b := range x.branches {
				if _, err := c.resolve(t, b.cond.path, b.cond.line); err != nil {
					return err
				}
				if err := c.nodes(t, b.body); err != nil {
					return err
				}
			}
			if err := c.nodes(t, x.els); err != nil {
				return err
			}
		case *each:
			s, err := c.resolve(t, x.path, x.line)
			if err != nil {
				return err
			}
			if !s.Has("array") || s.Items == nil {
				return i18n.Errorf("%s:%d: <each> on %s, which is not an array", t.file(), x.line, strings.Join(x.path, "."))
			}
			for _, sc := range c.scopes {
				if sc[x.name] != nil {
					return i18n.Errorf("%s:%d: loop name %q hides a visible name", t.file(), x.line, x.name)
				}
			}
			if x.name == "loop" {
				return i18n.Errorf("%s:%d: loop name %q hides a visible name", t.file(), x.line, x.name)
			}
			c.scopes = append(c.scopes, map[string]*schema.Schema{
				x.name: s.Items,
				"loop": object(map[string]*schema.Schema{
					"number": scalarSchema("integer"), "first": scalarSchema("boolean"), "last": scalarSchema("boolean"),
				}),
			})
			err = c.nodes(t, x.body)
			c.scopes = c.scopes[:len(c.scopes)-1]
			if err != nil {
				return err
			}
			if err := c.nodes(t, x.empty); err != nil {
				return err
			}
		case *zone:
			if err := c.nodes(t, x.def); err != nil {
				return err
			}
		case *part:
			p := c.set.t[partKey(x.name)]
			if err := c.nodes(p, p.body); err != nil {
				return err
			}
		}
	}
	return nil
}
