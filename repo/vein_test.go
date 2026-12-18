package repo

import (
	"context"
	"errors"
	"testing"

	"github.com/seha-framework/seha-core-go/kernel"
)

const boardHas = `
[[has]]
name = "topics"
model = "topic"
by = "board_id"
order = "rank"
limit = 2
`

const topicSeams = `
[[seam]]
name = "open"
where = [{ field = "open", eq = true }]

[[seam]]
name = "ranked"
where = [{ field = "rank", ge = "$min" }, { field = "title", ne = "skip" }]
`

func field(err error) string {
	var e *kernel.Error
	if errors.As(err, &e) && len(e.Fields) == 1 {
		return e.Fields[0].Path + " " + e.Fields[0].Rule
	}
	return ""
}

func TestVein(t *testing.T) {
	boards, topics := setup(t, boardHas, topicSeams)
	ctx := context.Background()
	for _, n := range []string{"a", "b", "c"} {
		if _, err := boards.Create(ctx, map[string]any{"name": n}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i, title := range []string{"a0", "a1", "a2", "skip"} {
		open := i != 1
		if _, err := topics.Create(ctx, map[string]any{"title": title, "rank": int64(i), "open": open}, map[string]any{"board_id": int64(1)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := topics.Create(ctx, map[string]any{"title": "b0"}, map[string]any{"board_id": int64(2)}); err != nil {
		t.Fatal(err)
	}

	rows, _, err := boards.List(ctx, ListOptions{With: []string{"topics"}})
	if err != nil {
		t.Fatal(err)
	}
	titles := func(v any) []string {
		var out []string
		for _, r := range v.([]Row) {
			out = append(out, r["title"].(string))
		}
		return out
	}
	if got := titles(rows[0]["topics"]); len(got) != 2 || got[0] != "a0" || got[1] != "a1" {
		t.Errorf("board a topics %v (limit 2, by rank)", got)
	}
	if got := titles(rows[1]["topics"]); len(got) != 1 || got[0] != "b0" {
		t.Errorf("board b topics %v", got)
	}
	if got := rows[2]["topics"].([]Row); len(got) != 0 {
		t.Errorf("board c topics %v, want empty", got)
	}

	rows, _, err = topics.List(ctx, ListOptions{With: []string{"board"}, Order: "rank"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		b, ok := r["board"].(Row)
		if !ok || b["id"] != r["board_id"] {
			t.Fatalf("topic %v: board %v", r["title"], r["board"])
		}
	}

	rows, _, err = topics.List(ctx, ListOptions{Seams: []string{"ranked", "open"}, Args: map[string]any{"min": 1}, Order: "rank"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["title"] != "a2" {
		t.Errorf("seams open+ranked(min 1): %v", rows)
	}
	row, err := topics.FindWith(ctx, rows[0]["id"], []string{"board"})
	if err != nil || row["board"].(Row)["name"] != "a" {
		t.Errorf("find with board: %v %v", row, err)
	}

	for _, c := range []struct {
		o    ListOptions
		want string
	}{
		{ListOptions{Seams: []string{"ranked"}}, "/min required"},
		{ListOptions{Seams: []string{"ranked"}, Args: map[string]any{"min": 1, "x": 2}}, "/x unknown_field"},
		{ListOptions{Seams: []string{"ranked"}, Args: map[string]any{"min": "one"}}, "/min type"},
		{ListOptions{Seams: []string{"ranked"}, Args: map[string]any{"min": 99}}, "/min type"},
		{ListOptions{Seams: []string{"nope"}}, "/seam enum"},
		{ListOptions{Args: map[string]any{"min": 1}}, "/min unknown_field"},
		{ListOptions{With: []string{"nope"}}, "/with enum"},
		{ListOptions{With: []string{"board", "board"}}, "/with unique"},
	} {
		if _, _, err := topics.List(ctx, c.o); field(err) != c.want {
			t.Errorf("%+v: %v, want %s", c.o, err, c.want)
		}
	}
}
