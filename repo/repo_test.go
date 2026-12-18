package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/model"
	"github.com/seha-framework/seha-core-go/strata"
)

const board = `model = "board"
key = "serial"
order = ["name"]

[[field]]
name = "name"
type = "string"
length = 40
unique = true
required = true
`

const topic = `model = "topic"
timestamps = true
order = ["rank", "created_at"]
filter = ["board_id"]

[[field]]
name = "board_id"
type = "ref"
model = "board"
on_delete = "cascade"
readonly = true
required = true

[[field]]
name = "title"
type = "string"
length = 80
required = true

[[field]]
name = "rank"
type = "int"
min = 0
max = 9
default = 0

[[field]]
name = "open"
type = "bool"
default = true
`

func setup(t *testing.T, extra ...string) (*Repo, *Repo) {
	t.Helper()
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	extra = append(extra, "", "")
	write("contract/models/board.toml", board+extra[0])
	write("contract/models/topic.toml", topic+extra[1])
	set, err := model.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range []string{"board", "topic"} {
		id := "20261217_00000" + string(rune('0'+i)) + "_create_" + set[n].Table
		write("data/strata/"+id+"/strata.toml", set.StratumTOML(n, id))
	}
	db, err := data.Open(root, config.Database{Driver: "sqlite", URL: "sqlite:test.db", StatementTimeout: config.Duration(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	all, err := strata.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		p, err := s.Compile(db.Dialect())
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range p.Up {
			if _, err := conn.ExecContext(ctx, q); err != nil {
				t.Fatal(q, err)
			}
		}
	}
	conn.Close()
	key := make([]byte, 32)
	b, err := New(set, "board", db, key)
	if err != nil {
		t.Fatal(err)
	}
	tp, err := New(set, "topic", db, key)
	if err != nil {
		t.Fatal(err)
	}
	return b, tp
}

func kind(err error) string {
	var e *kernel.Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

func TestRepo(t *testing.T) {
	boards, topics := setup(t)
	ctx := context.Background()
	b, err := boards.Create(ctx, map[string]any{"name": "general"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b["id"] != int64(1) || b["name"] != "general" {
		t.Fatalf("board %v", b)
	}
	if _, err := boards.Create(ctx, map[string]any{"name": "general"}, nil); kind(err) != "resource.conflict" {
		t.Errorf("duplicate name: %v", err)
	}
	if _, err := topics.Create(ctx, map[string]any{"title": "x", "board_id": int64(1)}, nil); kind(err) != "input.invalid" {
		t.Errorf("readonly field from the input: %v", err)
	}
	if _, err := topics.Create(ctx, map[string]any{"title": "x"}, map[string]any{"board_id": int64(99)}); kind(err) != "input.invalid" {
		t.Errorf("missing board: %v", err)
	}
	var ids []any
	for i, title := range []string{"a", "b", "c", "d", "e"} {
		row, err := topics.Create(ctx, map[string]any{"title": title, "rank": int64(i % 2)}, map[string]any{"board_id": int64(1)})
		if err != nil {
			t.Fatal(err)
		}
		if row["open"] != true || row["rank"] != int64(i%2) || row["created_at"] == nil {
			t.Fatalf("row %v", row)
		}
		ids = append(ids, row["id"])
	}
	// Pages by rank then id never overlap and cover every row.
	seen := map[any]bool{}
	cur := ""
	pages := 0
	for {
		rows, next, err := topics.List(ctx, ListOptions{Order: "rank", Cursor: cur, Limit: 2, Filter: map[string]any{"board_id": int64(1)}})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, r := range rows {
			if seen[r["id"]] {
				t.Fatalf("row %v twice", r["id"])
			}
			seen[r["id"]] = true
		}
		if next == "" {
			break
		}
		cur = next
	}
	if len(seen) != 5 || pages != 3 {
		t.Fatalf("seen %d rows in %d pages", len(seen), pages)
	}
	_, next, _ := topics.List(ctx, ListOptions{Order: "rank", Limit: 2})
	if _, _, err := topics.List(ctx, ListOptions{Order: "rank", Cursor: next + "x", Limit: 2}); kind(err) != "input.invalid" {
		t.Errorf("tampered cursor: %v", err)
	}
	if _, _, err := topics.List(ctx, ListOptions{Order: "title"}); kind(err) != "input.invalid" {
		t.Errorf("order outside the list: %v", err)
	}
	if _, _, err := topics.List(ctx, ListOptions{Filter: map[string]any{"title": "a"}}); kind(err) != "input.invalid" {
		t.Errorf("filter outside the list: %v", err)
	}
	if _, _, err := topics.List(ctx, ListOptions{Limit: 101}); kind(err) != "input.invalid" {
		t.Errorf("limit 101: %v", err)
	}
	up, err := topics.Update(ctx, ids[0], map[string]any{"title": "z", "open": false})
	if err != nil || up["title"] != "z" || up["open"] != false {
		t.Fatalf("update %v %v", up, err)
	}
	if _, err := topics.Update(ctx, "0193f2a0-0000-7000-8000-000000000000", map[string]any{"title": "z"}); kind(err) != "resource.not_found" {
		t.Errorf("update of a missing row: %v", err)
	}
	if _, err := topics.Delete(ctx, ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := topics.Find(ctx, ids[1]); kind(err) != "resource.not_found" {
		t.Errorf("deleted row found: %v", err)
	}
	// on_delete = cascade
	if _, err := boards.Delete(ctx, int64(1)); err != nil {
		t.Fatal(err)
	}
	if rows, _, _ := topics.List(ctx, ListOptions{}); len(rows) != 0 {
		t.Errorf("cascade left %d topics", len(rows))
	}
}
