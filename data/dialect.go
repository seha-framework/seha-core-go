package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// identRe restricts table, column and index names. Arbitrary identifiers are
// never quoted into SQL.
var identRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ValidIdent reports whether s is an accepted identifier.
func ValidIdent(s string) bool { return identRe.MatchString(s) }

// Dialect isolates engine differences.
type Dialect interface {
	Name() string
	// Placeholder returns the marker for the n-th bound parameter (1-based).
	Placeholder(n int) string
	Quote(ident string) string
	ColumnType(c Column) (string, error)
	DefaultNow() string
	BoolLiteral(b bool) string
	// TransactionalDDL reports whether DDL can be rolled back.
	TransactionalDDL() bool
	// LockMigrations takes the cross-process migration lock on conn.
	LockMigrations(ctx context.Context, conn *sql.Conn) (unlock func() error, err error)
	// DatabaseName is used to confirm destructive operations in production.
	DatabaseName(ctx context.Context, conn *sql.Conn) (string, error)
	// TableOptions is appended to CREATE TABLE.
	TableOptions() string
	// LockRows reports whether SELECT ... FOR UPDATE is supported.
	LockRows() bool
}

// Column is a declarative column from strata.toml.
type Column struct {
	Name       string `toml:"name"`
	Type       string `toml:"type"`
	Length     int    `toml:"length"`
	Primary    bool   `toml:"primary"`
	Unique     bool   `toml:"unique"`
	Nullable   bool   `toml:"nullable"`
	Default    any    `toml:"default"`
	Secret     bool   `toml:"secret"`
	References string `toml:"references"` // "table.column"
	OnDelete   string `toml:"on_delete"`  // restrict (default), cascade, set_null
}

// ── PostgreSQL ─────────────────────────────────────────────────────────────

type postgres struct{}

func (postgres) Name() string              { return "postgres" }
func (postgres) Placeholder(n int) string  { return "$" + strconv.Itoa(n) }
func (postgres) Quote(id string) string    { return `"` + id + `"` }
func (postgres) DefaultNow() string        { return "now()" }
func (postgres) TransactionalDDL() bool    { return true }
func (postgres) BoolLiteral(b bool) string { return strings.ToUpper(strconv.FormatBool(b)) }
func (postgres) TableOptions() string      { return "" }
func (postgres) LockRows() bool            { return true }

func (postgres) ColumnType(c Column) (string, error) {
	switch c.Type {
	case "uuid":
		return "uuid", nil
	case "string":
		if c.Length < 1 || c.Length > 10485760 {
			return "", fmt.Errorf("column %s: length is required for string", c.Name)
		}
		return "varchar(" + strconv.Itoa(c.Length) + ")", nil
	case "text":
		return "text", nil
	case "integer":
		return "integer", nil
	case "bigint":
		return "bigint", nil
	case "boolean":
		return "boolean", nil
	case "timestamp":
		return "timestamptz", nil
	case "json":
		return "jsonb", nil
	}
	return "", fmt.Errorf("column %s: unknown type %q", c.Name, c.Type)
}

// migrationLockKey is the pg_advisory_lock key reserved for SEHA migrations.
const migrationLockKey = 0x5E4A_57A7_A000_0001

func (postgres) LockMigrations(ctx context.Context, conn *sql.Conn) (func() error, error) {
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", int64(migrationLockKey)); err != nil {
		return nil, err
	}
	return func() error {
		_, err := conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", int64(migrationLockKey))
		return err
	}, nil
}

func (postgres) DatabaseName(ctx context.Context, conn *sql.Conn) (string, error) {
	var n string
	err := conn.QueryRowContext(ctx, "SELECT current_database()").Scan(&n)
	return n, err
}

// ── SQLite ─────────────────────────────────────────────────────────────────

type sqlite struct{ path string }

func (sqlite) Name() string              { return "sqlite" }
func (sqlite) Placeholder(int) string    { return "?" }
func (sqlite) Quote(id string) string    { return `"` + id + `"` }
func (sqlite) DefaultNow() string        { return "CURRENT_TIMESTAMP" }
func (sqlite) TransactionalDDL() bool    { return true }
func (sqlite) BoolLiteral(b bool) string { return map[bool]string{true: "1", false: "0"}[b] }
func (sqlite) TableOptions() string      { return "" }
func (sqlite) LockRows() bool            { return false }

func (sqlite) ColumnType(c Column) (string, error) {
	switch c.Type {
	case "uuid", "text", "json":
		return "TEXT", nil
	case "string":
		if c.Length < 1 {
			return "", fmt.Errorf("column %s: length is required for string", c.Name)
		}
		// SQLite ignores varchar(n); enforce the length with CHECK.
		return fmt.Sprintf("TEXT CHECK (length(%s) <= %d)", `"`+c.Name+`"`, c.Length), nil
	case "integer", "bigint":
		return "INTEGER", nil
	case "boolean":
		return "BOOLEAN", nil
	case "timestamp":
		return "TIMESTAMP", nil
	}
	return "", fmt.Errorf("column %s: unknown type %q", c.Name, c.Type)
}

// LockMigrations is a no-op: SQLite migrations run in one IMMEDIATE transaction.
func (sqlite) LockMigrations(context.Context, *sql.Conn) (func() error, error) {
	return func() error { return nil }, nil
}

func (s sqlite) DatabaseName(context.Context, *sql.Conn) (string, error) { return s.path, nil }

// ── MySQL / MariaDB ────────────────────────────────────────────────────────

// mysql runs with sql_mode ANSI_QUOTES, so identifiers use double quotes as
// in the other dialects. DDL is not transactional: a stratum that fails
// halfway leaves the statements already run.
type mysql struct{}

func (mysql) Name() string              { return "mysql" }
func (mysql) Placeholder(int) string    { return "?" }
func (mysql) Quote(id string) string    { return `"` + id + `"` }
func (mysql) DefaultNow() string        { return "CURRENT_TIMESTAMP(6)" }
func (mysql) TransactionalDDL() bool    { return false }
func (mysql) BoolLiteral(b bool) string { return map[bool]string{true: "1", false: "0"}[b] }
func (mysql) LockRows() bool            { return true }

// TableOptions forces InnoDB (foreign keys, transactions) and a binary
// collation, so comparisons are exact as in PostgreSQL and SQLite.
func (mysql) TableOptions() string {
	return " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin"
}

func (mysql) ColumnType(c Column) (string, error) {
	switch c.Type {
	case "uuid":
		return "char(36)", nil
	case "string":
		if c.Length < 1 || c.Length > 16383 {
			return "", fmt.Errorf("column %s: length must be between 1 and 16383 for string", c.Name)
		}
		return "varchar(" + strconv.Itoa(c.Length) + ")", nil
	case "text":
		return "longtext", nil
	case "integer":
		return "int", nil
	case "bigint":
		return "bigint", nil
	case "boolean":
		return "boolean", nil
	case "timestamp":
		return "datetime(6)", nil
	case "json":
		return "json", nil
	}
	return "", fmt.Errorf("column %s: unknown type %q", c.Name, c.Type)
}

func (mysql) LockMigrations(ctx context.Context, conn *sql.Conn) (func() error, error) {
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK('seha_strata', 60)").Scan(&got); err != nil {
		return nil, err
	}
	if !got.Valid || got.Int64 != 1 {
		return nil, errors.New("another process holds the migration lock")
	}
	return func() error {
		_, err := conn.ExecContext(context.Background(), "SELECT RELEASE_LOCK('seha_strata')")
		return err
	}, nil
}

func (mysql) DatabaseName(ctx context.Context, conn *sql.Conn) (string, error) {
	var n sql.NullString
	err := conn.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&n)
	return n.String, err
}

// rewritePlaceholders turns "?" into dialect markers, skipping those inside
// '...' literals and "..." identifiers.
func rewritePlaceholders(d Dialect, q string) (string, int) {
	if d.Placeholder(1) == "?" {
		return q, strings.Count(q, "?")
	}
	var b strings.Builder
	n := 0
	var quote byte
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '?':
			n++
			b.WriteString(d.Placeholder(n))
			continue
		}
		b.WriteByte(c)
	}
	return b.String(), n
}

// DialectFor returns the dialect of a driver name without connecting.
func DialectFor(driver string) (Dialect, error) {
	switch driver {
	case "postgres":
		return postgres{}, nil
	case "sqlite":
		return sqlite{}, nil
	case "mysql":
		return mysql{}, nil
	}
	return nil, fmt.Errorf("driver %q is not available in this core (postgres, mysql, sqlite)", driver)
}
