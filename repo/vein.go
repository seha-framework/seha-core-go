package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/model"
	"github.com/seha-framework/seha-core-go/schema"
)

func invalid(path, rule string) error {
	return &kernel.Error{Kind: "input.invalid", Fields: []schema.FieldError{{Path: path, Rule: rule}}}
}

// FindWith is Find followed by Load.
func (r *Repo) FindWith(ctx context.Context, id any, with []string) (Row, error) {
	row, err := r.Find(ctx, id)
	if err != nil || len(with) == 0 {
		return row, err
	}
	if err := r.Load(ctx, []Row{row}, with); err != nil {
		return nil, err
	}
	return row, nil
}

// Load adds the named relations to rows: one query per relation, whatever
// the number of rows. Relations are loaded in name order.
func (r *Repo) Load(ctx context.Context, rows []Row, with []string) error {
	names, err := r.checkWith(with)
	if err != nil {
		return err
	}
	belongs := r.m.Belongs()
	for _, name := range names {
		if f := belongs[name]; f != nil {
			if err := r.loadBelongs(ctx, rows, name, f); err != nil {
				return err
			}
			continue
		}
		if err := r.loadHas(ctx, rows, r.m.HasNamed(name)); err != nil {
			return err
		}
	}
	return nil
}

// checkWith refuses unknown or repeated relations and returns them sorted.
func (r *Repo) checkWith(with []string) ([]string, error) {
	names := append([]string(nil), with...)
	sort.Strings(names)
	belongs := r.m.Belongs()
	for i, name := range names {
		if i > 0 && names[i-1] == name {
			return nil, invalid("/with", "unique")
		}
		f := belongs[name]
		if f != nil && f.Model == "account" && r.m.AccountView() != nil {
			continue
		}
		if f != nil && (f.Model == "account" || r.set[f.Model] == nil || r.set[f.Model].Unit != r.m.Unit) {
			f = nil
		}
		if f == nil && r.m.HasNamed(name) == nil {
			return nil, invalid("/with", "enum")
		}
	}
	return names, nil
}

// matchKey is how key values compare across rows: UUIDs ignore case.
func matchKey(v any) string {
	if s, ok := v.(string); ok {
		return "s" + strings.ToLower(s)
	}
	return fmt.Sprintf("n%v", v)
}

// keys returns the distinct non-null values of col, sorted.
func keys(rows []Row, col string) []any {
	seen := map[string]bool{}
	var out []any
	for _, row := range rows {
		v, ok := row[col]
		if !ok || v == nil {
			continue
		}
		if s, isStr := v.(string); isStr {
			v = strings.ToLower(s)
		}
		k := matchKey(v)
		if !seen[k] {
			seen[k] = true
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if x, ok := a.(int64); ok {
			if y, ok := b.(int64); ok {
				return x < y
			}
		}
		return fmt.Sprint(a) < fmt.Sprint(b)
	})
	return out
}

func (r *Repo) child(name string) (*Repo, error) {
	c, err := New(r.set, name, r.db, r.key)
	if err != nil {
		return nil, err
	}
	c.now, c.newID = r.now, r.newID
	return c, nil
}

func (r *Repo) loadBelongs(ctx context.Context, rows []Row, name string, f *model.Field) error {
	ids := keys(rows, f.Name)
	if len(ids) == 0 {
		return nil
	}
	var c *Repo
	var err error
	if f.Model == "account" {
		c, err = New(model.Set{"account": r.m.AccountView()}, "account", r.db, r.key)
	} else {
		c, err = r.child(f.Model)
	}
	if err != nil {
		return err
	}
	q := c.table.Select(c.cols...).Where("id", "IN", ids).OrderBy("id", "asc")
	found := map[string]Row{}
	err = r.db.All(ctx, q, func(rs *sql.Rows) error {
		row, err := c.scan(rs)
		if err == nil {
			found[matchKey(row["id"])] = row
		}
		return err
	})
	if err != nil {
		return kernel.Fail("system.unavailable", "").Wrap(err)
	}
	for _, row := range rows {
		if v, ok := row[f.Name]; ok && v != nil {
			if t, ok := found[matchKey(v)]; ok {
				row[name] = t
			}
		}
	}
	return nil
}

func (r *Repo) loadHas(ctx context.Context, rows []Row, h *model.Has) error {
	for _, row := range rows {
		row[h.Name] = []Row{}
	}
	ids := keys(rows, "id")
	if len(ids) == 0 {
		return nil
	}
	c, err := r.child(h.Model)
	if err != nil {
		return err
	}
	q := c.table.Select(c.cols...).Where(h.By, "IN", ids).OrderBy(h.Order, "asc")
	if h.Order != "id" {
		q.OrderBy("id", "asc")
	}
	q.PerGroup(h.By, h.Limit)
	byParent := map[string][]Row{}
	err = r.db.All(ctx, q, func(rs *sql.Rows) error {
		row, err := c.scan(rs)
		if err == nil {
			k := matchKey(row[h.By])
			byParent[k] = append(byParent[k], row)
		}
		return err
	})
	if err != nil {
		return kernel.Fail("system.unavailable", "").Wrap(err)
	}
	for _, row := range rows {
		if kids, ok := byParent[matchKey(row["id"])]; ok {
			row[h.Name] = kids
		}
	}
	return nil
}

var seamSQL = map[string]string{"eq": "=", "ne": "!=", "lt": "<", "le": "<=", "gt": ">", "ge": ">=", "in": "IN"}

// bind turns a checked JSON value into the bound form of the column.
func bind(typ string, v any) any {
	switch x := v.(type) {
	case json.Number:
		n, _ := x.Int64()
		return n
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = bind(typ, x[i])
		}
		return out
	case string:
		if typ == "timestamp" {
			if t, err := time.Parse(time.RFC3339Nano, x); err == nil {
				return stamp(t)
			}
		}
	}
	return v
}

// applySeams checks the seams and their arguments and returns the conditions
// to add, with their bound values.
func (r *Repo) applySeams(names []string, args map[string]any) ([]boundCond, error) {
	if len(names) == 0 && len(args) == 0 {
		return nil, nil
	}
	names = append([]string(nil), names...)
	sort.Strings(names)
	for i, n := range names {
		if (i > 0 && names[i-1] == n) || r.m.SeamNamed(n) == nil {
			return nil, invalid("/seam", "enum")
		}
	}
	params, err := r.set.SeamParams(r.m, names)
	if err != nil {
		return nil, invalid("/seam", "enum")
	}
	extra := make([]string, 0, len(args))
	for k := range args {
		if _, ok := params[k]; !ok {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		return nil, invalid("/"+extra[0], "unknown_field")
	}
	pnames := make([]string, 0, len(params))
	for k := range params {
		pnames = append(pnames, k)
	}
	sort.Strings(pnames)
	values := map[string]any{}
	for _, k := range pnames {
		c := params[k]
		v, ok := args[k]
		if !ok {
			return nil, invalid("/"+k, "required")
		}
		f, _ := r.m.Column(c.Field)
		checked, err := r.set.CondValue(r.m, f, c.Field, c.Op, v)
		if err != nil {
			return nil, invalid("/"+k, "type")
		}
		values[k] = checked
	}
	var out []boundCond
	for _, n := range names {
		conds, _ := r.set.SeamConds(r.m, r.m.SeamNamed(n))
		for _, c := range conds {
			v := c.Value
			if c.Param != "" {
				v = values[c.Param]
			}
			out = append(out, boundCond{col: c.Field, op: c.Op, val: bind(r.types[c.Field], v)})
		}
	}
	return out, nil
}

type boundCond struct {
	col string
	op  string
	val any
}
