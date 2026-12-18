package repo

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/model"
)

// recorder answers every query with no row and records the statements.
type recorder struct {
	d     data.Dialect
	stmts []map[string]any
}

type result struct{}

func (result) LastInsertId() (int64, error) { return 7, nil }
func (result) RowsAffected() (int64, error) { return 1, nil }

func (r *recorder) add(s data.Statement) error {
	q, args, err := s.Build(r.d)
	if err != nil {
		return err
	}
	if args == nil {
		args = []any{}
	}
	r.stmts = append(r.stmts, map[string]any{"sql": q, "params": args})
	return nil
}

func (r *recorder) Exec(_ context.Context, s data.Statement) (sql.Result, error) {
	return result{}, r.add(s)
}

func (r *recorder) All(_ context.Context, s data.Statement, _ func(*sql.Rows) error) error {
	return r.add(s)
}

func (r *recorder) One(_ context.Context, s data.Statement, _ ...any) error { return r.add(s) }
func (r *recorder) Dialect() data.Dialect                                   { return r.d }

type repoOp struct {
	Op      string         `json:"op"`
	Model   string         `json:"model"`
	ID      any            `json:"id"`
	Input   map[string]any `json:"input"`
	Fixed   map[string]any `json:"fixed"`
	Now     string         `json:"now"`
	Options struct {
		Filter    map[string]any `json:"filter"`
		Order     string         `json:"order"`
		Desc      bool           `json:"desc"`
		Limit     int            `json:"limit"`
		Cursor    *cursor        `json:"cursor"`
		RawCursor string         `json:"raw_cursor"`
	} `json:"options"`
}

// The shared cases of spec/conformance/repo: for each operation, the SQL and
// parameters every core must send. SEHA_WRITE_REPO_CASES=1 writes them.
func TestRepoConformance(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "spec", "conformance", "repo")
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
	for _, dialect := range []string{"postgres", "sqlite"} {
		d, _ := data.DialectFor(dialect)
		var got []any
		for _, rawOp := range c.Ops {
			var op repoOp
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
			if op.Now != "" {
				now, err := time.Parse(time.RFC3339Nano, op.Now)
				if err != nil {
					t.Fatal(err)
				}
				r.now = func() time.Time { return now }
			}
			if s, ok := op.ID.(string); ok {
				r.newID = func(time.Time) string { return s }
			}
			id := op.ID
			if n, ok := id.(json.Number); ok {
				id, _ = n.Int64()
			}
			out := map[string]any{}
			var opErr error
			ctx := context.Background()
			switch op.Op {
			case "find":
				_, opErr = r.Find(ctx, id)
			case "list":
				o := ListOptions{Filter: op.Options.Filter, Order: op.Options.Order, Desc: op.Options.Desc, Limit: op.Options.Limit, Cursor: op.Options.RawCursor}
				if op.Options.Cursor != nil {
					o.Cursor = r.sign(*op.Options.Cursor)
					out["cursor"] = o.Cursor
				}
				_, _, opErr = r.List(ctx, o)
			case "create":
				_, opErr = r.Create(ctx, op.Input, op.Fixed)
			case "update":
				_, opErr = r.Update(ctx, id, op.Input)
			case "delete":
				_, opErr = r.Delete(ctx, id)
			default:
				t.Fatalf("unknown op %s", op.Op)
			}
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
			got = append(got, out)
		}
		var lines [][]byte
		for _, g := range got {
			b, err := json.Marshal(g)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, b)
		}
		body := append(append([]byte("[\n"), bytes.Join(lines, []byte(",\n"))...), "\n]\n"...)
		p := filepath.Join(dir, "expected", dialect+".json")
		if os.Getenv("SEHA_WRITE_REPO_CASES") == "1" {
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
