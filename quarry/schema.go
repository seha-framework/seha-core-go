// Package quarry is the local database console started by `lode quarry`.
package quarry

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/seha-framework/seha-core-go/data"
)

// Column describes one column as the database reports it.
type Column struct {
	Name     string
	Type     string
	Nullable bool
	Default  string
	Primary  bool
	Secret   bool
	pgType   string // udt_name, used to cast bound text values
}

// Table describes one table.
type Table struct {
	Name     string
	Columns  []Column
	Rows     int64
	ReadOnly bool
}

// PK returns the single primary key column, or "" when the key is absent or composite.
func (t *Table) PK() string {
	pk := ""
	for _, c := range t.Columns {
		if c.Primary {
			if pk != "" {
				return ""
			}
			pk = c.Name
		}
	}
	return pk
}

// Col returns the named column.
func (t *Table) Col(name string) (Column, bool) {
	for _, c := range t.Columns {
		if c.Name == name {
			return c, true
		}
	}
	return Column{}, false
}

var secretName = regexp.MustCompile(`(^|_)(password|passwd|hash|secret|token|key)(_|$)`)

var pgTypeRe = regexp.MustCompile(`^_?[a-z][a-z0-9_]{0,62}$`)

// IsSecret reports whether a column holds a secret by its name.
func IsSecret(name string) bool { return secretName.MatchString(name) }

// tables lists the base tables whose names are accepted identifiers.
func tables(ctx context.Context, conn *sql.Conn, d data.Dialect) ([]string, error) {
	var q string
	switch d.Name() {
	case "sqlite":
		q = `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`
	case "postgres":
		q = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE' ORDER BY 1`
	case "mysql":
		q = `SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_TYPE = 'BASE TABLE' ORDER BY 1`
	default:
		return nil, fmt.Errorf("quarry does not support %s", d.Name())
	}
	rows, err := conn.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		if data.ValidIdent(n) {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// describe reads the columns of a table already known to exist.
func describe(ctx context.Context, conn *sql.Conn, d data.Dialect, name string) (*Table, error) {
	if !data.ValidIdent(name) {
		return nil, errors.New("invalid table name")
	}
	t := &Table{Name: name, ReadOnly: strings.HasPrefix(name, "seha_")}
	switch d.Name() {
	case "sqlite":
		rows, err := conn.QueryContext(ctx, `PRAGMA table_info(`+d.Quote(name)+`)`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var cid, notnull, pk int
			var c Column
			var def sql.NullString
			if err := rows.Scan(&cid, &c.Name, &c.Type, &notnull, &def, &pk); err != nil {
				return nil, err
			}
			c.Nullable, c.Default, c.Primary = notnull == 0, def.String, pk > 0
			t.Columns = append(t.Columns, c)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	case "postgres":
		rows, err := conn.QueryContext(ctx, `SELECT c.column_name, c.data_type, c.udt_name, c.is_nullable, COALESCE(c.column_default, ''),
			EXISTS (SELECT 1 FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage k
				ON tc.constraint_name = k.constraint_name AND tc.table_schema = k.table_schema AND tc.table_name = k.table_name
				WHERE tc.constraint_type = 'PRIMARY KEY' AND tc.table_schema = c.table_schema AND tc.table_name = c.table_name AND k.column_name = c.column_name)
			FROM information_schema.columns c WHERE c.table_schema = current_schema() AND c.table_name = $1 ORDER BY c.ordinal_position`, name)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var c Column
			var nullable string
			if err := rows.Scan(&c.Name, &c.Type, &c.pgType, &nullable, &c.Default, &c.Primary); err != nil {
				return nil, err
			}
			c.Nullable = nullable == "YES"
			t.Columns = append(t.Columns, c)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	case "mysql":
		rows, err := conn.QueryContext(ctx, `SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COALESCE(COLUMN_DEFAULT, ''), COLUMN_KEY
			FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION`, name)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var c Column
			var nullable, key string
			if err := rows.Scan(&c.Name, &c.Type, &nullable, &c.Default, &key); err != nil {
				return nil, err
			}
			c.Nullable, c.Primary = nullable == "YES", key == "PRI"
			t.Columns = append(t.Columns, c)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("quarry does not support %s", d.Name())
	}
	if len(t.Columns) == 0 {
		return nil, errors.New("unknown table")
	}
	for i := range t.Columns {
		c := &t.Columns[i]
		if !data.ValidIdent(c.Name) {
			return nil, fmt.Errorf("table %s: column names outside [a-z_][a-z0-9_]* are not supported", name)
		}
		c.Secret = IsSecret(c.Name)
	}
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+d.Quote(name)).Scan(&t.Rows); err != nil {
		return nil, err
	}
	return t, nil
}

// param returns the placeholder for the n-th value bound to column c.
// PostgreSQL does not convert text to other types on assignment.
func param(d data.Dialect, c Column, n int) (string, error) {
	p := d.Placeholder(n)
	if d.Name() != "postgres" {
		return p, nil
	}
	if !pgTypeRe.MatchString(c.pgType) {
		return "", fmt.Errorf("column %s: unsupported type", c.Name)
	}
	return "CAST(" + p + " AS " + c.pgType + ")", nil
}

// keyExpr compares the key column to a bound text value.
func keyExpr(d data.Dialect, col string, n int) string {
	if d.Name() == "postgres" {
		return "CAST(" + d.Quote(col) + " AS text) = " + d.Placeholder(n)
	}
	return d.Quote(col) + " = " + d.Placeholder(n)
}

// textCast casts a column to text for filtering.
func textCast(d data.Dialect, col string) string {
	switch d.Name() {
	case "mysql":
		return "CAST(" + d.Quote(col) + " AS CHAR)"
	default:
		return "CAST(" + d.Quote(col) + " AS TEXT)"
	}
}

// Cell is a value prepared for display.
type Cell struct {
	Text string
	Null bool
	Long bool
}

func display(v any, limit int) Cell {
	var s string
	switch x := v.(type) {
	case nil:
		return Cell{Null: true}
	case []byte:
		if !utf8.Valid(x) {
			s = "0x" + hex.EncodeToString(x)
		} else {
			s = string(x)
		}
	case time.Time:
		s = x.UTC().Format("2006-01-02 15:04:05.000000")
	case bool:
		if x {
			s = "1"
		} else {
			s = "0"
		}
	default:
		s = fmt.Sprint(x)
	}
	if limit > 0 && utf8.RuneCountInString(s) > limit {
		return Cell{Text: string([]rune(s)[:limit]) + "…", Long: true}
	}
	return Cell{Text: s}
}

// scanAll reads at most max rows of any shape.
func scanAll(rows *sql.Rows, max, limit int) ([]string, [][]Cell, bool, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, false, err
	}
	var out [][]Cell
	more := false
	for rows.Next() {
		if len(out) == max {
			more = true
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, false, err
		}
		row := make([]Cell, len(cols))
		for i, v := range vals {
			row[i] = display(v, limit)
		}
		out = append(out, row)
	}
	return cols, out, more, rows.Err()
}
