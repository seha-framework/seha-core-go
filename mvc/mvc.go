// Package mvc binds the controllers of app/controllers/ to the resources of
// the contract. An action declared without code gets the default behaviour,
// served by the repository of the resource's model.
package mvc

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/model"
	"github.com/seha-framework/seha-core-go/repo"
	"github.com/seha-framework/seha-core-go/schema"
)

// Controller holds the actions of one resource. A nil action that the
// contract declares gets the default behaviour.
type Controller struct {
	Index, Show, Create, Update, Delete kernel.Handler
}

func (c Controller) action(name string) kernel.Handler {
	switch name {
	case "index":
		return c.Index
	case "show":
		return c.Show
	case "create":
		return c.Create
	case "update":
		return c.Update
	case "delete":
		return c.Delete
	}
	return nil
}

// Options gives the default actions their storage.
type Options struct {
	DB        data.Querier // nil: every declared action needs code
	CursorKey []byte       // signs list cursors (auth.Service.CursorKey)
}

// Mount registers the actions of every resource of the contract. Every
// resource needs a controller, and a controller only holds declared actions.
func Mount(k *kernel.Kernel, o Options, controllers map[string]Controller) error {
	c := k.Contract()
	var errs []error
	declared := map[string]bool{}
	for _, rs := range c.Resources {
		declared[rs.Name] = true
		ctl, ok := controllers[rs.Name]
		if !ok {
			errs = append(errs, i18n.Errorf("resource %s: no controller (app/controllers/%s)", rs.Name, rs.Name))
			continue
		}
		want := map[string]bool{}
		for _, a := range rs.Actions {
			want[a] = true
		}
		for _, a := range contract.Actions {
			if ctl.action(a) != nil && !want[a] {
				errs = append(errs, i18n.Errorf("resource %s: action %s has code but is not declared", rs.Name, a))
			}
		}
		var r repo.Store
		owner := c.Models[rs.Model].Unit
		if owner != "" && owner != k.UnitName() {
			name := owner
			r = repo.NewRemote(rs.Model, func(ctx context.Context, op string, in any) (json.RawMessage, error) {
				return k.CallUnit(ctx, name, op, in)
			})
		}
		if r != nil && (len(rs.With) > 0 || len(rs.Seams) > 0) {
			errs = append(errs, i18n.Errorf("resource %s: with and seam need a model of this unit", rs.Name))
			continue
		}
		params, err := c.Models.SeamParams(c.Models[rs.Model], rs.Seams)
		if err != nil {
			errs = append(errs, i18n.Errorf("resource %s: %w", rs.Name, err))
			continue
		}
		for _, a := range rs.Actions {
			h := ctl.action(a)
			if h == nil {
				if err := defaultable(c, rs, a); err != nil {
					errs = append(errs, i18n.Errorf("resource %s: action %s: %w", rs.Name, a, err))
					continue
				}
				if r == nil {
					if o.DB == nil {
						errs = append(errs, i18n.Errorf("resource %s: action %s has no code and no database is open", rs.Name, a))
						continue
					}
					var err error
					if r, err = repo.New(c.Models, rs.Model, o.DB, o.CursorKey); err != nil {
						errs = append(errs, i18n.Errorf("resource %s: %w", rs.Name, err))
						continue
					}
				}
				h = defaultAction(r, a, c.Models[rs.Model].Key == "serial", rs, params)
			}
			k.Handle(rs.Name+"."+a, h)
		}
	}
	if !k.IsGateway() {
		if err := serveModels(k, o); err != nil {
			errs = append(errs, err)
		}
	}
	names := make([]string, 0, len(controllers))
	for n := range controllers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !declared[n] {
			errs = append(errs, i18n.Errorf("controller %s: no such resource in contract/routes.toml", n))
		}
	}
	return errors.Join(errs...)
}

// defaultable refuses the default behaviour where it would store a value
// the controller has to decide: a required readonly field, or a secret.
func defaultable(c *contract.Contract, rs contract.Resource, action string) error {
	if action != "create" && action != "update" {
		return nil
	}
	for _, f := range c.Models[rs.Model].Fields {
		if f.Secret {
			return i18n.Errorf("secret field %s: write the action", f.Name)
		}
		if action == "create" && f.Readonly && f.Required && f.Default == nil {
			return i18n.Errorf("readonly field %s is required: write the action", f.Name)
		}
	}
	return nil
}

func defaultAction(r repo.Store, action string, serial bool, rs contract.Resource, params map[string]model.Cond) kernel.Handler {
	id := func(c *kernel.Call) (any, error) {
		v := c.Params["id"]
		if !serial {
			return v, nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, kernel.Fail("resource.not_found", "")
		}
		return n, nil
	}
	switch action {
	case "index":
		return func(c *kernel.Call) (any, error) {
			o := repo.ListOptions{Filter: map[string]any{}, Limit: repo.DefaultLimit, With: rs.With, Seams: rs.Seams}
			if len(rs.Seams) > 0 {
				o.Args = map[string]any{}
			}
			for k, v := range c.Query {
				switch k {
				case "cursor":
					o.Cursor, _ = v.(string)
				case "order":
					o.Order, _ = v.(string)
				case "desc":
					o.Desc, _ = v.(bool)
				case "limit":
					if n, ok := v.(json.Number); ok {
						l, _ := n.Int64()
						o.Limit = int(l)
					}
				default:
					if _, isParam := params[k]; isParam {
						o.Args[k] = v
						continue
					}
					o.Filter[k] = v
				}
			}
			rows, next, err := r.List(c.Context(), o)
			if err != nil {
				return nil, err
			}
			items := make([]any, len(rows))
			for i, row := range rows {
				items[i] = map[string]any(row)
			}
			c.Paginate(next, o.Limit)
			return map[string]any{"items": items}, nil
		}
	case "show":
		return func(c *kernel.Call) (any, error) {
			v, err := id(c)
			if err != nil {
				return nil, err
			}
			if lr, ok := r.(*repo.Repo); ok && len(rs.With) > 0 {
				return lr.FindWith(c.Context(), v, rs.With)
			}
			return r.Find(c.Context(), v)
		}
	case "create":
		return func(c *kernel.Call) (any, error) {
			in, _ := c.Input().(map[string]any)
			return r.Create(c.Context(), in, nil)
		}
	case "update":
		return func(c *kernel.Call) (any, error) {
			v, err := id(c)
			if err != nil {
				return nil, err
			}
			in, _ := c.Input().(map[string]any)
			return r.Update(c.Context(), v, in)
		}
	default:
		return func(c *kernel.Call) (any, error) {
			v, err := id(c)
			if err != nil {
				return nil, err
			}
			return r.Delete(c.Context(), v)
		}
	}
}

// serveModels registers model:<m>.find|list|create|update|delete for the
// models that name this unit, for the controllers of another unit.
func serveModels(k *kernel.Kernel, o Options) error {
	c := k.Contract()
	for _, name := range slices.Sorted(maps.Keys(c.Models)) {
		m := c.Models[name]
		if m.Unit != k.UnitName() {
			continue
		}
		if o.DB == nil {
			return i18n.Errorf("model %s: served by this unit, but no database is open", name)
		}
		r, err := repo.New(c.Models, name, o.DB, o.CursorKey)
		if err != nil {
			return err
		}
		create, err := derived(c.Models, name, "create")
		if err != nil {
			return err
		}
		update, err := derived(c.Models, name, "update")
		if err != nil {
			return err
		}
		registerModelOps(k, name, r, create, update)
	}
	return nil
}

var errMalformed = kernel.Fail("request.malformed", "")

func payload(raw json.RawMessage, keys ...string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var p map[string]any
	if dec.Decode(&p) != nil || p == nil {
		return nil, errMalformed
	}
	for k := range p {
		if !slices.Contains(keys, k) {
			return nil, errMalformed
		}
	}
	return p, nil
}

func ident(v any) (any, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case json.Number:
		return x.Int64()
	}
	return nil, errMalformed
}

func checked(s *schema.Schema, v any) (map[string]any, error) {
	if v == nil {
		v = map[string]any{}
	}
	out, ferrs := s.Validate(v)
	if ferrs != nil {
		return nil, &kernel.Error{Kind: "input.invalid", Fields: ferrs}
	}
	m, _ := out.(map[string]any)
	return m, nil
}

func registerModelOps(k *kernel.Kernel, name string, r *repo.Repo, create, update *schema.Schema) {
	pre := "model:" + name + "."
	k.HandleOp(pre+"find", func(ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := payload(raw, "id")
		if err != nil {
			return nil, err
		}
		id, err := ident(p["id"])
		if err != nil {
			return nil, errMalformed
		}
		return r.Find(ctx, id)
	})
	k.HandleOp(pre+"list", func(ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := payload(raw, "filter", "order", "desc", "cursor", "limit")
		if err != nil {
			return nil, err
		}
		o := repo.ListOptions{}
		o.Filter, _ = p["filter"].(map[string]any)
		o.Order, _ = p["order"].(string)
		o.Desc, _ = p["desc"].(bool)
		o.Cursor, _ = p["cursor"].(string)
		if n, ok := p["limit"].(json.Number); ok {
			l, _ := n.Int64()
			o.Limit = int(l)
		}
		rows, next, err := r.List(ctx, o)
		if err != nil {
			return nil, err
		}
		items := make([]any, len(rows))
		for i, row := range rows {
			items[i] = map[string]any(row)
		}
		return map[string]any{"items": items, "next": next}, nil
	})
	k.HandleOp(pre+"create", func(ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := payload(raw, "input", "fixed")
		if err != nil {
			return nil, err
		}
		in, err := checked(create, p["input"])
		if err != nil {
			return nil, err
		}
		fixed, _ := p["fixed"].(map[string]any)
		return r.Create(ctx, in, fixed)
	})
	k.HandleOp(pre+"update", func(ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := payload(raw, "id", "input")
		if err != nil {
			return nil, err
		}
		id, err := ident(p["id"])
		if err != nil {
			return nil, errMalformed
		}
		in, err := checked(update, p["input"])
		if err != nil {
			return nil, err
		}
		return r.Update(ctx, id, in)
	})
	k.HandleOp(pre+"delete", func(ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := payload(raw, "id")
		if err != nil {
			return nil, err
		}
		id, err := ident(p["id"])
		if err != nil {
			return nil, errMalformed
		}
		return r.Delete(ctx, id)
	})
}

func derived(set model.Set, name, kind string) (*schema.Schema, error) {
	doc, err := set.Schema(name, kind)
	if err != nil {
		return nil, err
	}
	raw, err := model.Canonical(doc)
	if err != nil {
		return nil, err
	}
	return schema.Compile(raw)
}
