package repo

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/model"
)

type veinOp struct {
	Op      string           `json:"op"`
	Model   string           `json:"model"`
	Rows    []map[string]any `json:"rows"`
	With    []string         `json:"with"`
	Options struct {
		Filter map[string]any `json:"filter"`
		Order  string         `json:"order"`
		Seams  []string       `json:"seams"`
		Args   map[string]any `json:"args"`
		With   []string       `json:"with"`
	} `json:"options"`
}

func plain(v any) any {
	switch x := v.(type) {
	case json.Number:
		n, _ := x.Int64()
		return n
	case []any:
		for i := range x {
			x[i] = plain(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = plain(x[k])
		}
	}
	return v
}

// The shared cases of spec/conformance/vein: the SQL and parameters of every
// relation load and named filter. SEHA_WRITE_VEIN_CASES=1 writes them.
func TestVeinConformance(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "spec", "conformance", "vein")
	raw, err := os.ReadFile(filepath.Join(dir, "case.json"))
	if err != nil {
		t.Skip("cases not found:", err)
	}
	var c struct {
		KeyHex string            `json:"key_hex"`
		Ops    []json.RawMessage `json:"ops"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	key, _ := hex.DecodeString(c.KeyHex)
	set, err := model.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, dialect := range []string{"postgres", "sqlite", "mysql"} {
		d, _ := data.DialectFor(dialect)
		var lines [][]byte
		for _, rawOp := range c.Ops {
			var op veinOp
			dec := json.NewDecoder(bytes.NewReader(rawOp))
			dec.UseNumber()
			if err := dec.Decode(&op); err != nil {
				t.Fatal(err)
			}
			rec := &recorder{d: d}
			r, err := New(set, op.Model, rec, key)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			var opErr error
			switch op.Op {
			case "load":
				rows := make([]Row, len(op.Rows))
				for i, m := range op.Rows {
					rows[i] = Row(plain(m).(map[string]any))
				}
				opErr = r.Load(ctx, rows, op.With)
			case "list":
				o := op.Options
				filter, _ := plain(o.Filter).(map[string]any)
				_, _, opErr = r.List(ctx, ListOptions{Filter: filter, Order: o.Order, Seams: o.Seams, Args: o.Args, With: o.With})
			default:
				t.Fatalf("unknown op %s", op.Op)
			}
			out := map[string]any{}
			var ke *kernel.Error
			if errors.As(opErr, &ke) {
				out["error"] = ke.Kind
				if len(ke.Fields) > 0 {
					out["field"] = ke.Fields[0].Path + ":" + ke.Fields[0].Rule
				}
			} else if opErr != nil {
				t.Fatalf("%s: %v", rawOp, opErr)
			}
			if rec.stmts == nil {
				rec.stmts = []map[string]any{}
			}
			out["statements"] = rec.stmts
			b, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, b)
		}
		body := append(append([]byte("[\n"), bytes.Join(lines, []byte(",\n"))...), "\n]\n"...)
		p := filepath.Join(dir, "expected", dialect+".json")
		if os.Getenv("SEHA_WRITE_VEIN_CASES") == "1" {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, body, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var a, b any
		if json.Unmarshal(want, &a) != nil || json.Unmarshal(body, &b) != nil || !reflect.DeepEqual(a, b) {
			t.Errorf("%s differs from %s", dialect, p)
		}
	}
}
