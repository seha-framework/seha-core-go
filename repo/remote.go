package repo

import (
	"context"
	"encoding/json"
	"strings"
)

// Store is what a controller needs from a model, wherever the model lives.
type Store interface {
	Find(ctx context.Context, id any) (Row, error)
	List(ctx context.Context, o ListOptions) ([]Row, string, error)
	Create(ctx context.Context, input, fixed map[string]any) (Row, error)
	Update(ctx context.Context, id any, input map[string]any) (Row, error)
	Delete(ctx context.Context, id any) (Row, error)
}

// Caller runs an operation of the unit that serves a model.
type Caller func(ctx context.Context, op string, input any) (json.RawMessage, error)

// Remote is the repository of a model served by another unit: each
// operation becomes model:<m>.<op> on that unit.
type Remote struct {
	name string
	call Caller
}

// NewRemote returns the repository of model name, served through call.
func NewRemote(name string, call Caller) *Remote { return &Remote{name: name, call: call} }

func (r *Remote) row(ctx context.Context, op string, input any) (Row, error) {
	raw, err := r.call(ctx, "model:"+r.name+"."+op, input)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var out Row
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	for k, v := range out {
		if n, ok := v.(json.Number); ok {
			if i, err := n.Int64(); err == nil {
				out[k] = i
			}
		}
	}
	return out, nil
}

// Find returns the row with this id.
func (r *Remote) Find(ctx context.Context, id any) (Row, error) {
	return r.row(ctx, "find", map[string]any{"id": id})
}

// List returns a page and the cursor of the next one.
func (r *Remote) List(ctx context.Context, o ListOptions) ([]Row, string, error) {
	filter := o.Filter
	if filter == nil {
		filter = map[string]any{}
	}
	raw, err := r.call(ctx, "model:"+r.name+".list", map[string]any{
		"filter": filter, "order": o.Order, "desc": o.Desc, "cursor": o.Cursor, "limit": o.Limit,
	})
	if err != nil {
		return nil, "", err
	}
	var out struct {
		Items []json.RawMessage `json:"items"`
		Next  string            `json:"next"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, "", err
	}
	rows := make([]Row, 0, len(out.Items))
	for _, it := range out.Items {
		dec := json.NewDecoder(strings.NewReader(string(it)))
		dec.UseNumber()
		var row Row
		if err := dec.Decode(&row); err != nil {
			return nil, "", err
		}
		for k, v := range row {
			if n, ok := v.(json.Number); ok {
				if i, err := n.Int64(); err == nil {
					row[k] = i
				}
			}
		}
		rows = append(rows, row)
	}
	return rows, out.Next, nil
}

// Create inserts a row; fixed holds the readonly fields.
func (r *Remote) Create(ctx context.Context, input, fixed map[string]any) (Row, error) {
	if fixed == nil {
		fixed = map[string]any{}
	}
	return r.row(ctx, "create", map[string]any{"input": input, "fixed": fixed})
}

// Update changes the fields of the input.
func (r *Remote) Update(ctx context.Context, id any, input map[string]any) (Row, error) {
	return r.row(ctx, "update", map[string]any{"id": id, "input": input})
}

// Delete removes the row and returns {id}.
func (r *Remote) Delete(ctx context.Context, id any) (Row, error) {
	return r.row(ctx, "delete", map[string]any{"id": id})
}
