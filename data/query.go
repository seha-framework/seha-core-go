package data

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// Statement builds a parameterized query.
type Statement interface {
	Build(d Dialect) (string, []any, error)
}

// ── Raw SQL: constants only ───────────────────────────────────────

// sqlConst is unexported, so callers outside this package can only pass an
// untyped string constant, which converts implicitly. A string variable does
// not compile.
type sqlConst string

type raw struct {
	q    sqlConst
	args []any
}

// SQL builds a raw statement from a constant. Values are bound through "?"
// markers, rewritten for the dialect.
//
//	data.SQL("SELECT id FROM accounts WHERE email = ?", email) // compiles
//	data.SQL(userInput)                                       // does not compile
func SQL(q sqlConst, args ...any) Statement { return raw{q: q, args: args} }

func (r raw) Build(d Dialect) (string, []any, error) {
	q, n := rewritePlaceholders(d, string(r.q))
	if n != len(r.args) {
		return "", nil, fmt.Errorf("raw SQL: %d markers for %d values", n, len(r.args))
	}
	return q, r.args, nil
}

// ── Declared tables: identifier allowlist ─────────────────────────

// Table is a declared table; only its declared columns can be referenced.
type Table struct {
	name string
	cols map[string]bool
	all  []string
}

// DefineTable panics on an invalid identifier; tables are declared at package
// init, so the failure surfaces at startup.
func DefineTable(name string, columns ...string) *Table {
	if !ValidIdent(name) {
		panic("data: invalid table name: " + name)
	}
	t := &Table{name: name, cols: map[string]bool{}}
	for _, c := range columns {
		if !ValidIdent(c) || t.cols[c] {
			panic("data: invalid or duplicate column: " + name + "." + c)
		}
		t.cols[c] = true
		t.all = append(t.all, c)
	}
	return t
}

// Name returns the table name.
func (t *Table) Name() string { return t.name }

// Has reports whether col is declared, e.g. to validate a client-chosen sort key.
func (t *Table) Has(col string) bool { return t.cols[col] }

func (t *Table) check(cols ...string) error {
	for _, c := range cols {
		if !t.cols[c] {
			return fmt.Errorf("column %q is not declared on %s", c, t.name)
		}
	}
	return nil
}

// ── Conditions ─────────────────────────────────────────────────────────────

var operators = map[string]bool{"=": true, "!=": true, "<": true, "<=": true, ">": true, ">=": true, "LIKE": true, "IN": true}

type cond struct {
	col  string
	op   string
	val  any
	null *bool
	// after: keyset condition (col, tie) beyond (val, tieVal).
	tie    string
	tieVal any
	after  bool
}

type where struct{ conds []cond }

func (w *where) add(col, op string, v any) { w.conds = append(w.conds, cond{col: col, op: op, val: v}) }

func (w *where) build(t *Table, d Dialect, args []any) (string, []any, error) {
	if len(w.conds) == 0 {
		return "", args, nil
	}
	parts := make([]string, 0, len(w.conds))
	for _, c := range w.conds {
		if err := t.check(c.col); err != nil {
			return "", nil, err
		}
		col := d.Quote(c.col)
		if c.after {
			if err := t.check(c.tie); err != nil {
				return "", nil, err
			}
			if c.op != "<" && c.op != ">" {
				return "", nil, fmt.Errorf("operator %q not allowed", c.op)
			}
			tie := d.Quote(c.tie)
			if c.col == c.tie {
				args = append(args, c.tieVal)
				parts = append(parts, tie+" "+c.op+" "+d.Placeholder(len(args)))
				continue
			}
			args = append(args, c.val, c.val, c.tieVal)
			n := len(args)
			parts = append(parts, "("+col+" "+c.op+" "+d.Placeholder(n-2)+" OR ("+col+" = "+d.Placeholder(n-1)+" AND "+tie+" "+c.op+" "+d.Placeholder(n)+"))")
			continue
		}
		if c.null != nil {
			if *c.null {
				parts = append(parts, col+" IS NULL")
			} else {
				parts = append(parts, col+" IS NOT NULL")
			}
			continue
		}
		if !operators[c.op] {
			return "", nil, fmt.Errorf("operator %q not allowed", c.op)
		}
		if c.op == "IN" {
			rv := reflect.ValueOf(c.val)
			if rv.Kind() != reflect.Slice || rv.Len() == 0 || rv.Len() > 1000 {
				return "", nil, errors.New("IN: expected a slice of 1 to 1000 values")
			}
			marks := make([]string, rv.Len())
			for i := range marks {
				args = append(args, rv.Index(i).Interface())
				marks[i] = d.Placeholder(len(args))
			}
			parts = append(parts, col+" IN ("+strings.Join(marks, ", ")+")")
			continue
		}
		args = append(args, c.val)
		parts = append(parts, col+" "+c.op+" "+d.Placeholder(len(args)))
	}
	return " WHERE " + strings.Join(parts, " AND "), args, nil
}

// ── SELECT ─────────────────────────────────────────────────────────────────

// SelectQuery is a SELECT under construction.
type SelectQuery struct {
	t      *Table
	cols   []string
	w      where
	order  []string
	limit  int
	offset int
	forUpd bool
	part   string
	rank   int
}

// Select selects the given columns, or every declared column.
func (t *Table) Select(cols ...string) *SelectQuery {
	if len(cols) == 0 {
		cols = t.all
	}
	return &SelectQuery{t: t, cols: cols}
}

// Where adds a condition; conditions are ANDed.
func (s *SelectQuery) Where(col, op string, v any) *SelectQuery { s.w.add(col, op, v); return s }

// WhereNull adds "col IS [NOT] NULL".
func (s *SelectQuery) WhereNull(col string, isNull bool) *SelectQuery {
	s.w.conds = append(s.w.conds, cond{col: col, null: &isNull})
	return s
}

// After keeps the rows that follow (v, tieVal) in the order (col, tie):
// op is ">" for an ascending order, "<" for a descending one. tie must be
// unique (the key), so the order is total and pages never overlap.
func (s *SelectQuery) After(col, op string, v any, tie string, tieVal any) *SelectQuery {
	s.w.conds = append(s.w.conds, cond{col: col, op: op, val: v, tie: tie, tieVal: tieVal, after: true})
	return s
}

// OrderBy sorts by a declared column; dir is "asc" or "desc".
func (s *SelectQuery) OrderBy(col, dir string) *SelectQuery {
	s.order = append(s.order, col+"\x00"+dir)
	return s
}

// Limit caps the result (1 to 1000).
func (s *SelectQuery) Limit(n int) *SelectQuery { s.limit = n; return s }

// Offset skips rows. Internal use: the public API paginates with cursors.
func (s *SelectQuery) Offset(n int) *SelectQuery { s.offset = n; return s }

// PerGroup keeps the first n rows of each value of col, in the query's order,
// with ROW_NUMBER(); the result is ordered by col, then by that rank.
func (s *SelectQuery) PerGroup(col string, n int) *SelectQuery { s.part, s.rank = col, n; return s }

// ForUpdate locks the selected rows on PostgreSQL; no-op on SQLite.
func (s *SelectQuery) ForUpdate() *SelectQuery { s.forUpd = true; return s }

// Build implements Statement.
func (s *SelectQuery) Build(d Dialect) (string, []any, error) {
	if err := s.t.check(s.cols...); err != nil {
		return "", nil, err
	}
	qc := make([]string, len(s.cols))
	for i, c := range s.cols {
		qc[i] = d.Quote(c)
	}
	var b strings.Builder
	b.WriteString("SELECT " + strings.Join(qc, ", ") + " FROM " + d.Quote(s.t.name))
	wsql, args, err := s.w.build(s.t, d, nil)
	if err != nil {
		return "", nil, err
	}
	b.WriteString(wsql)
	if s.part != "" {
		return s.buildPerGroup(d, qc, wsql, args)
	}
	if len(s.order) > 0 {
		parts := make([]string, len(s.order))
		for i, o := range s.order {
			col, dir, _ := strings.Cut(o, "\x00")
			if err := s.t.check(col); err != nil {
				return "", nil, err
			}
			switch strings.ToLower(dir) {
			case "asc", "":
				dir = "ASC"
			case "desc":
				dir = "DESC"
			default:
				return "", nil, fmt.Errorf("invalid sort direction %q", dir)
			}
			parts[i] = d.Quote(col) + " " + dir
		}
		b.WriteString(" ORDER BY " + strings.Join(parts, ", "))
	}
	if s.limit != 0 {
		if s.limit < 1 || s.limit > 1000 {
			return "", nil, errors.New("limit must be between 1 and 1000")
		}
		b.WriteString(" LIMIT " + strconv.Itoa(s.limit))
	}
	if s.offset != 0 {
		if s.offset < 0 {
			return "", nil, errors.New("negative offset")
		}
		b.WriteString(" OFFSET " + strconv.Itoa(s.offset))
	}
	if s.forUpd && d.LockRows() {
		b.WriteString(" FOR UPDATE")
	}
	return b.String(), args, nil
}

func (s *SelectQuery) orderSQL(d Dialect) (string, error) {
	parts := make([]string, len(s.order))
	for i, o := range s.order {
		col, dir, _ := strings.Cut(o, "\x00")
		if err := s.t.check(col); err != nil {
			return "", err
		}
		switch strings.ToLower(dir) {
		case "asc", "":
			dir = "ASC"
		case "desc":
			dir = "DESC"
		default:
			return "", fmt.Errorf("invalid sort direction %q", dir)
		}
		parts[i] = d.Quote(col) + " " + dir
	}
	return strings.Join(parts, ", "), nil
}

func (s *SelectQuery) buildPerGroup(d Dialect, qc []string, wsql string, args []any) (string, []any, error) {
	if err := s.t.check(s.part); err != nil {
		return "", nil, err
	}
	if s.rank < 1 || s.rank > 1000 || len(s.order) == 0 || s.limit != 0 || s.offset != 0 || s.forUpd {
		return "", nil, errors.New("per group: rank 1 to 1000 and an order, without limit, offset or lock")
	}
	order, err := s.orderSQL(d)
	if err != nil {
		return "", nil, err
	}
	cols := strings.Join(qc, ", ")
	rank := d.Quote("seha_rank")
	part := d.Quote(s.part)
	q := "SELECT " + cols + " FROM (SELECT " + cols + ", ROW_NUMBER() OVER (PARTITION BY " + part + " ORDER BY " + order + ") AS " + rank +
		" FROM " + d.Quote(s.t.name) + wsql + ") AS " + d.Quote("seha_part") +
		" WHERE " + rank + " <= " + strconv.Itoa(s.rank) + " ORDER BY " + part + " ASC, " + rank + " ASC"
	return q, args, nil
}

// ── INSERT ─────────────────────────────────────────────────────────────────

// InsertQuery is an INSERT.
type InsertQuery struct {
	t    *Table
	vals map[string]any
}

// Insert inserts one row; every key must be a declared column.
func (t *Table) Insert(vals map[string]any) *InsertQuery { return &InsertQuery{t: t, vals: vals} }

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Build implements Statement.
func (q *InsertQuery) Build(d Dialect) (string, []any, error) {
	if len(q.vals) == 0 {
		return "", nil, errors.New("insert without values")
	}
	keys := sortedKeys(q.vals)
	if err := q.t.check(keys...); err != nil {
		return "", nil, err
	}
	cols := make([]string, len(keys))
	marks := make([]string, len(keys))
	args := make([]any, len(keys))
	for i, k := range keys {
		cols[i] = d.Quote(k)
		marks[i] = d.Placeholder(i + 1)
		args[i] = q.vals[k]
	}
	return "INSERT INTO " + d.Quote(q.t.name) + " (" + strings.Join(cols, ", ") + ") VALUES (" +
		strings.Join(marks, ", ") + ")", args, nil
}

// ── UPDATE / DELETE ────────────────────────────────────────────────────────

// UpdateQuery is an UPDATE; it is refused without a condition.
type UpdateQuery struct {
	t    *Table
	vals map[string]any
	w    where
	all  bool
}

// Update updates the given columns.
func (t *Table) Update(vals map[string]any) *UpdateQuery { return &UpdateQuery{t: t, vals: vals} }

// Where adds a condition.
func (q *UpdateQuery) Where(col, op string, v any) *UpdateQuery { q.w.add(col, op, v); return q }

// AllRows allows an UPDATE without a condition.
func (q *UpdateQuery) AllRows() *UpdateQuery { q.all = true; return q }

// Build implements Statement.
func (q *UpdateQuery) Build(d Dialect) (string, []any, error) {
	if len(q.vals) == 0 {
		return "", nil, errors.New("update without values")
	}
	if len(q.w.conds) == 0 && !q.all {
		return "", nil, errors.New("update without a condition: call AllRows() explicitly")
	}
	keys := sortedKeys(q.vals)
	if err := q.t.check(keys...); err != nil {
		return "", nil, err
	}
	sets := make([]string, len(keys))
	args := make([]any, 0, len(keys))
	for i, k := range keys {
		args = append(args, q.vals[k])
		sets[i] = d.Quote(k) + " = " + d.Placeholder(len(args))
	}
	wsql, args, err := q.w.build(q.t, d, args)
	if err != nil {
		return "", nil, err
	}
	return "UPDATE " + d.Quote(q.t.name) + " SET " + strings.Join(sets, ", ") + wsql, args, nil
}

// DeleteQuery is a DELETE; it is refused without a condition.
type DeleteQuery struct {
	t   *Table
	w   where
	all bool
}

// Delete deletes rows.
func (t *Table) Delete() *DeleteQuery { return &DeleteQuery{t: t} }

// Where adds a condition.
func (q *DeleteQuery) Where(col, op string, v any) *DeleteQuery { q.w.add(col, op, v); return q }

// AllRows allows a DELETE without a condition.
func (q *DeleteQuery) AllRows() *DeleteQuery { q.all = true; return q }

// Build implements Statement.
func (q *DeleteQuery) Build(d Dialect) (string, []any, error) {
	if len(q.w.conds) == 0 && !q.all {
		return "", nil, errors.New("delete without a condition: call AllRows() explicitly")
	}
	wsql, args, err := q.w.build(q.t, d, nil)
	if err != nil {
		return "", nil, err
	}
	return "DELETE FROM " + d.Quote(q.t.name) + wsql, args, nil
}
