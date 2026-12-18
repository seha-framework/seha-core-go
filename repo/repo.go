// Package repo reads and writes the rows of a declared model through the
// query builder: bound parameters only, columns and sorts from the model.
package repo

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/model"
	"github.com/seha-framework/seha-core-go/schema"
)

// Default and maximum page sizes of List.
const (
	DefaultLimit = 50
	MaxLimit     = 100
)

// Repo serves one model.
type Repo struct {
	set    model.Set
	m      *model.Model
	name   string
	table  *data.Table
	cols   []string
	types  map[string]string
	db     data.Querier
	key    []byte
	serial bool
	now    func() time.Time
	newID  func(time.Time) string
}

// stampLayout is how timestamps are bound: fixed width, so that stored text
// sorts in time order.
const stampLayout = "2006-01-02T15:04:05.000000Z"

func stamp(t time.Time) string { return t.UTC().Format(stampLayout) }

// New returns the repository of a model. cursorKey signs the list cursors;
// derive it from the key ring ("page-cursor").
func New(set model.Set, name string, db data.Querier, cursorKey []byte) (*Repo, error) {
	m := set[name]
	if m == nil {
		return nil, errors.New("unknown model " + name)
	}
	if len(cursorKey) < 32 {
		return nil, errors.New("cursor key: 32 bytes at least")
	}
	r := &Repo{set: set, m: m, name: name, db: db, key: cursorKey, serial: m.Key == "serial", types: map[string]string{},
		now: func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }, newID: newID}
	all := []string{"id"}
	r.cols = []string{"id"}
	r.types["id"] = "key"
	for _, f := range m.Fields {
		all = append(all, f.Name)
		r.types[f.Name] = f.Type
		if !f.Secret {
			r.cols = append(r.cols, f.Name)
		}
	}
	if m.Timestamps {
		all = append(all, "created_at", "updated_at")
		r.cols = append(r.cols, "created_at", "updated_at")
		r.types["created_at"], r.types["updated_at"] = "timestamp", "timestamp"
	}
	r.table = data.DefineTable(m.Table, all...)
	return r, nil
}

// Row is one row as the output schema model:<m> describes it.
type Row map[string]any

func (r *Repo) scan(rows *sql.Rows) (Row, error) {
	vals := make([]any, len(r.cols))
	ptrs := make([]any, len(r.cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, err
	}
	out := Row{}
	for i, c := range r.cols {
		v := vals[i]
		if v == nil {
			continue
		}
		if b, ok := v.([]byte); ok {
			v = string(b)
		}
		switch r.types[c] {
		case "bool":
			if n, ok := v.(int64); ok {
				v = n != 0
			}
		case "timestamp":
			v = timestamp(v)
		case "key", "ref":
			if s, ok := v.(string); ok && !r.serial && r.types[c] == "key" {
				v = strings.ToLower(s)
			}
		}
		out[c] = v
	}
	return out, nil
}

var layouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"}

func timestamp(v any) any {
	switch t := v.(type) {
	case time.Time:
		return t.UTC().Format(time.RFC3339Nano)
	case string:
		for _, l := range layouts {
			if p, err := time.Parse(l, t); err == nil {
				return p.UTC().Format(time.RFC3339Nano)
			}
		}
	}
	return v
}

func (r *Repo) one(ctx context.Context, q *data.SelectQuery) (Row, error) {
	var found Row
	err := r.db.All(ctx, q, func(rows *sql.Rows) error {
		row, err := r.scan(rows)
		found = row
		return err
	})
	if err != nil {
		return nil, kernel.Fail("system.unavailable", "").Wrap(err)
	}
	if found == nil {
		return nil, kernel.Fail("resource.not_found", "")
	}
	return found, nil
}

// Find returns the row with this id, or resource.not_found.
func (r *Repo) Find(ctx context.Context, id any) (Row, error) {
	return r.one(ctx, r.table.Select(r.cols...).Where("id", "=", id).Limit(1))
}

// ListOptions selects a page. Filter keys and Order must be declared in the
// model's filter and order lists.
type ListOptions struct {
	Filter map[string]any
	Order  string // default "id"
	Desc   bool
	Cursor string
	Limit  int
	// With names the relations to load with the page (one query each).
	With []string
	// Seams names declared filters; Args holds their parameters.
	Seams []string
	Args  map[string]any
}

type cursor struct {
	Model string `json:"m"`
	Order string `json:"o"`
	Desc  bool   `json:"d"`
	Value any    `json:"v"`
	ID    any    `json:"k"`
}

func (r *Repo) sign(c cursor) string {
	payload, _ := json.Marshal(c)
	mac := hmac.New(sha256.New, r.key)
	mac.Write(payload)
	enc := base64.RawURLEncoding
	return enc.EncodeToString(payload) + "." + enc.EncodeToString(mac.Sum(nil))
}

func (r *Repo) open(s string, o ListOptions) (cursor, error) {
	var c cursor
	enc := base64.RawURLEncoding
	p, m, ok := strings.Cut(s, ".")
	payload, err1 := enc.DecodeString(p)
	sum, err2 := enc.DecodeString(m)
	if !ok || len(s) > 2048 || err1 != nil || err2 != nil {
		return c, errInvalidCursor
	}
	mac := hmac.New(sha256.New, r.key)
	mac.Write(payload)
	if !hmac.Equal(mac.Sum(nil), sum) {
		return c, errInvalidCursor
	}
	dec := json.NewDecoder(strings.NewReader(string(payload)))
	dec.UseNumber()
	if dec.Decode(&c) != nil || c.Model != r.name || c.Order != o.Order || c.Desc != o.Desc {
		return c, errInvalidCursor
	}
	if n, ok := c.Value.(json.Number); ok {
		c.Value, _ = n.Int64()
	}
	if n, ok := c.ID.(json.Number); ok {
		c.ID, _ = n.Int64()
	}
	return c, nil
}

var errInvalidCursor = &kernel.Error{Kind: "input.invalid", Fields: []schema.FieldError{{Path: "/cursor", Rule: "cursor"}}}

func allowed(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// List returns a page and the cursor of the next one ("" on the last page).
func (r *Repo) List(ctx context.Context, o ListOptions) ([]Row, string, error) {
	if o.Order == "" {
		o.Order = "id"
	}
	if o.Order != "id" && !allowed(r.m.Order, o.Order) {
		return nil, "", &kernel.Error{Kind: "input.invalid", Fields: []schema.FieldError{{Path: "/order", Rule: "enum"}}}
	}
	if o.Limit == 0 {
		o.Limit = DefaultLimit
	}
	if o.Limit < 1 || o.Limit > MaxLimit {
		return nil, "", &kernel.Error{Kind: "input.invalid", Fields: []schema.FieldError{{Path: "/limit", Rule: "range"}}}
	}
	q := r.table.Select(r.cols...)
	keys := make([]string, 0, len(o.Filter))
	for k := range o.Filter {
		keys = append(keys, k)
	}
	for _, k := range sortedStrings(keys) {
		if !allowed(r.m.Filter, k) {
			return nil, "", &kernel.Error{Kind: "input.invalid", Fields: []schema.FieldError{{Path: "/" + k, Rule: "unknown_field"}}}
		}
		v := o.Filter[k]
		if n, ok := v.(json.Number); ok {
			v, _ = n.Int64()
		}
		q.Where(k, "=", v)
	}
	if _, err := r.checkWith(o.With); err != nil {
		return nil, "", err
	}
	conds, err := r.applySeams(o.Seams, o.Args)
	if err != nil {
		return nil, "", err
	}
	for _, c := range conds {
		if c.op == "null" {
			q.WhereNull(c.col, c.val == true)
			continue
		}
		q.Where(c.col, seamSQL[c.op], c.val)
	}
	op, dir := ">", "asc"
	if o.Desc {
		op, dir = "<", "desc"
	}
	if o.Cursor != "" {
		c, err := r.open(o.Cursor, o)
		if err != nil {
			return nil, "", err
		}
		q.After(o.Order, op, param(r.types[o.Order], c.Value), "id", c.ID)
	}
	q.OrderBy(o.Order, dir)
	if o.Order != "id" {
		q.OrderBy("id", dir)
	}
	q.Limit(o.Limit + 1)
	var out []Row
	err = r.db.All(ctx, q, func(rows *sql.Rows) error {
		row, err := r.scan(rows)
		out = append(out, row)
		return err
	})
	if err != nil {
		return nil, "", kernel.Fail("system.unavailable", "").Wrap(err)
	}
	next := ""
	if len(out) > o.Limit {
		out = out[:o.Limit]
		last := out[len(out)-1]
		next = r.sign(cursor{Model: r.name, Order: o.Order, Desc: o.Desc, Value: last[o.Order], ID: last["id"]})
	}
	if len(o.With) > 0 {
		if err := r.Load(ctx, out, o.With); err != nil {
			return nil, "", err
		}
	}
	return out, next, nil
}

// param turns a value read back from a cursor into the stored form.
func param(typ string, v any) any {
	if s, ok := v.(string); ok && typ == "timestamp" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return stamp(t)
		}
	}
	return v
}

func sortedStrings(s []string) []string {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s
}

// newID returns an RFC 9562 version 7 UUID.
func newID(now time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(now.UnixMilli())<<16)
	rand.Read(b[6:])
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func (r *Repo) values(input map[string]any, fixed map[string]any, create bool) (map[string]any, error) {
	vals := map[string]any{}
	for k, v := range input {
		f := r.m.Field(k)
		if f == nil || f.Readonly {
			return nil, &kernel.Error{Kind: "input.invalid", Fields: []schema.FieldError{{Path: "/" + k, Rule: "unknown_field"}}}
		}
		vals[k] = v
	}
	for k, v := range fixed {
		f := r.m.Field(k)
		if f == nil || !f.Readonly {
			return nil, errors.New("fixed value for " + k + ": only readonly fields are set apart from the input")
		}
		vals[k] = v
	}
	if create {
		for _, f := range r.m.Fields {
			if _, ok := vals[f.Name]; !ok && f.Default != nil {
				if s, isStr := f.Default.(string); !isStr || s != "now" {
					vals[f.Name] = f.Default
				}
			}
		}
	}
	for k, v := range vals {
		if n, ok := v.(json.Number); ok {
			vals[k], _ = n.Int64()
		}
	}
	return vals, nil
}

// mapError turns constraint violations into API errors without naming the column.
func mapError(err error) error {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "unique") || strings.Contains(msg, "23505") || strings.Contains(msg, "duplicate entry"):
		return kernel.Fail("resource.conflict", "").Wrap(err)
	case strings.Contains(msg, "foreign key") || strings.Contains(msg, "23503"):
		return kernel.Fail("input.invalid", "").Wrap(err)
	}
	return kernel.Fail("system.unavailable", "").Wrap(err)
}

// Create inserts a row from the validated model:<m>.create input; fixed
// carries the readonly fields, named one by one by the controller.
func (r *Repo) Create(ctx context.Context, input, fixed map[string]any) (Row, error) {
	vals, err := r.values(input, fixed, true)
	if err != nil {
		return nil, err
	}
	now := r.now()
	var id any
	if !r.serial {
		id = r.newID(now)
		vals["id"] = id
	}
	if r.m.Timestamps {
		vals["created_at"], vals["updated_at"] = stamp(now), stamp(now)
	}
	if r.serial {
		res, err := r.db.Exec(ctx, r.table.Insert(vals))
		if err != nil {
			return nil, mapError(err)
		}
		n, err := res.LastInsertId()
		if err != nil {
			return nil, kernel.Fail("system.unavailable", "").Wrap(err)
		}
		id = n
	} else if _, err := r.db.Exec(ctx, r.table.Insert(vals)); err != nil {
		return nil, mapError(err)
	}
	return r.Find(ctx, id)
}

// Update changes the fields of the validated model:<m>.update input.
func (r *Repo) Update(ctx context.Context, id any, input map[string]any) (Row, error) {
	vals, err := r.values(input, nil, false)
	if err != nil {
		return nil, err
	}
	if r.m.Timestamps {
		vals["updated_at"] = stamp(r.now())
	}
	if len(vals) == 0 {
		return r.Find(ctx, id)
	}
	res, err := r.db.Exec(ctx, r.table.Update(vals).Where("id", "=", id))
	if err != nil {
		return nil, mapError(err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return nil, kernel.Fail("resource.not_found", "")
	}
	return r.Find(ctx, id)
}

// Delete removes the row and returns {id}.
func (r *Repo) Delete(ctx context.Context, id any) (Row, error) {
	res, err := r.db.Exec(ctx, r.table.Delete().Where("id", "=", id))
	if err != nil {
		return nil, mapError(err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return nil, kernel.Fail("resource.not_found", "")
	}
	return Row{"id": id}, nil
}
