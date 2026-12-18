// Package data is the SEHA database layer.
//
//   - Values are always bound parameters; no API splices a value into SQL.
//   - Raw SQL accepts compile-time constants only.
//   - Dynamic identifiers go through a declared allowlist.
//   - Every statement has a deadline; reads go to replicas except after
//     a write in the same request.
package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/seha-framework/seha-core-go/config"
)

// Exported errors.
var (
	ErrNotFound = errors.New("no rows")
	ErrNoURL    = errors.New("database URL not set")
)

// DB holds the primary connection and optional read replicas.
type DB struct {
	write   *sql.DB
	reads   []*sql.DB
	dialect Dialect
	timeout time.Duration
	next    atomic.Uint32
}

// Dialect returns the active dialect.
func (db *DB) Dialect() Dialect { return db.dialect }

// Close closes every pool.
func (db *DB) Close() error {
	errs := []error{db.write.Close()}
	for _, r := range db.reads {
		errs = append(errs, r.Close())
	}
	return errors.Join(errs...)
}

// Open connects using the project configuration. Relative SQLite paths are
// resolved against root.
func Open(root string, c config.Database) (*DB, error) {
	raw := c.URL
	if raw == "" && c.URLEnv != "" {
		raw = os.Getenv(c.URLEnv)
	}
	if raw == "" {
		return nil, noURL(c.URLEnv)
	}
	w, d, err := openOne(root, c, raw, false)
	if err != nil {
		return nil, err
	}
	db := &DB{write: w, dialect: d, timeout: c.StatementTimeout.D()}
	if db.timeout == 0 {
		db.timeout = 5 * time.Second
	}
	if c.ReadURLsEnv != "" {
		for _, ru := range strings.Split(os.Getenv(c.ReadURLsEnv), ",") {
			if ru = strings.TrimSpace(ru); ru == "" {
				continue
			}
			r, _, err := openOne(root, c, ru, true)
			if err != nil {
				db.Close()
				return nil, fmt.Errorf("read replica: %w", err)
			}
			db.reads = append(db.reads, r)
		}
	}
	return db, nil
}

func openOne(root string, c config.Database, raw string, readOnly bool) (*sql.DB, Dialect, error) {
	switch {
	case strings.HasPrefix(raw, "sqlite:"):
		if c.Driver != "sqlite" {
			return nil, nil, fmt.Errorf("sqlite URL with driver %q", c.Driver)
		}
		p := strings.TrimPrefix(raw, "sqlite:")
		memory := p == ":memory:"
		dsn := "file::memory:?cache=private"
		if !memory {
			if !filepath.IsAbs(p) {
				p = filepath.Join(root, p)
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return nil, nil, err
			}
			dsn = "file:" + (&url.URL{Path: p}).EscapedPath() + "?"
		} else {
			dsn += "&"
		}
		dsn += "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
		if !memory {
			dsn += "&_pragma=journal_mode(WAL)"
		}
		if readOnly {
			dsn += "&mode=ro"
		}
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			return nil, nil, err
		}
		// SQLite serializes writers; a single connection avoids "database is
		// locked" errors and keeps :memory: databases coherent.
		db.SetMaxOpenConns(1)
		return db, sqlite{path: p}, nil

	case strings.HasPrefix(raw, "postgres://"), strings.HasPrefix(raw, "postgresql://"):
		if c.Driver != "postgres" {
			return nil, nil, fmt.Errorf("postgres URL with driver %q", c.Driver)
		}
		pc, err := pgx.ParseConfig(raw)
		if err != nil {
			return nil, nil, errors.New("invalid postgres URL") // the parse error may echo the password
		}
		if pc.RuntimeParams == nil {
			pc.RuntimeParams = map[string]string{}
		}
		pc.RuntimeParams["statement_timeout"] = fmt.Sprint(c.StatementTimeout.D().Milliseconds())
		if readOnly {
			pc.RuntimeParams["default_transaction_read_only"] = "on"
		}
		db := stdlib.OpenDB(*pc)
		if c.PoolMax > 0 {
			db.SetMaxOpenConns(c.PoolMax)
		}
		db.SetMaxIdleConns(max(c.PoolMin, 1))
		if c.PoolIdle > 0 {
			db.SetConnMaxIdleTime(c.PoolIdle.D())
		}
		if c.PoolLifetime > 0 {
			db.SetConnMaxLifetime(c.PoolLifetime.D())
		}
		return db, postgres{}, nil

	case strings.HasPrefix(raw, "mysql://"):
		if c.Driver != "mysql" {
			return nil, nil, fmt.Errorf("mysql URL with driver %q", c.Driver)
		}
		if readOnly {
			return nil, nil, errors.New("read replicas are not supported with mysql yet")
		}
		mc, err := mysqlConfig(raw)
		if err != nil {
			return nil, nil, err
		}
		conn, err := mysqldrv.NewConnector(mc)
		if err != nil {
			return nil, nil, errors.New("invalid mysql URL")
		}
		db := sql.OpenDB(conn)
		if c.PoolMax > 0 {
			db.SetMaxOpenConns(c.PoolMax)
		}
		db.SetMaxIdleConns(max(c.PoolMin, 1))
		if c.PoolIdle > 0 {
			db.SetConnMaxIdleTime(c.PoolIdle.D())
		}
		lifetime := 5 * time.Minute // below the server's wait_timeout
		if c.PoolLifetime > 0 {
			lifetime = c.PoolLifetime.D()
		}
		db.SetConnMaxLifetime(lifetime)
		return db, mysql{}, nil
	}
	return nil, nil, fmt.Errorf("driver %q is not available in this core (postgres, mysql, sqlite)", c.Driver)
}

// mysqlConfig reads mysql://user:password@host:port/database, with an
// optional ?socket=/path/mysqld.sock for a local Unix socket.
func mysqlConfig(raw string) (*mysqldrv.Config, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid mysql URL") // the parse error may echo the password
	}
	name := strings.TrimPrefix(u.Path, "/")
	if !ValidIdent(name) {
		return nil, errors.New("mysql URL: the database name must match [a-z_][a-z0-9_]*")
	}
	mc := mysqldrv.NewConfig()
	mc.User = u.User.Username()
	mc.Passwd, _ = u.User.Password()
	mc.DBName = name
	q := u.Query()
	for k := range q {
		if k != "socket" {
			return nil, fmt.Errorf("mysql URL: unknown parameter %q", k)
		}
	}
	if sock := q.Get("socket"); sock != "" {
		mc.Net, mc.Addr = "unix", sock
	} else {
		host := u.Host
		if u.Port() == "" {
			host += ":3306"
		}
		mc.Net, mc.Addr = "tcp", host
	}
	mc.ParseTime = true
	mc.Loc = time.UTC
	mc.Collation = "utf8mb4_bin"
	mc.Params = map[string]string{
		"time_zone": "'+00:00'",
		"sql_mode":  "'ANSI_QUOTES,STRICT_ALL_TABLES,NO_ZERO_DATE,NO_ZERO_IN_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION'",
	}
	return mc, nil
}

// ── Read-your-writes ───────────────────────────────────────────────────────

type stickyKey struct{}

type sticky struct{ wrote atomic.Bool }

// Session marks ctx so that reads following a write in the same context use
// the primary. The kernel applies it to every HTTP request.
func Session(ctx context.Context) context.Context {
	return context.WithValue(ctx, stickyKey{}, &sticky{})
}

// HasSession reports whether ctx carries a read-your-writes session.
func HasSession(ctx context.Context) bool {
	_, ok := ctx.Value(stickyKey{}).(*sticky)
	return ok
}

func (db *DB) markWrite(ctx context.Context) {
	if s, ok := ctx.Value(stickyKey{}).(*sticky); ok {
		s.wrote.Store(true)
	}
}

func (db *DB) reader(ctx context.Context) *sql.DB {
	if len(db.reads) == 0 {
		return db.write
	}
	if s, ok := ctx.Value(stickyKey{}).(*sticky); ok && s.wrote.Load() {
		return db.write
	}
	return db.reads[int(db.next.Add(1))%len(db.reads)]
}

// ── Execution ──────────────────────────────────────────────────────────────

// execer is satisfied by *sql.DB, *sql.Tx and *sql.Conn.
type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

// Querier is implemented by *DB and *Tx.
type Querier interface {
	Exec(ctx context.Context, s Statement) (sql.Result, error)
	All(ctx context.Context, s Statement, scan func(*sql.Rows) error) error
	One(ctx context.Context, s Statement, dest ...any) error
	Dialect() Dialect
}

func run(ctx context.Context, timeout time.Duration, e execer, d Dialect, s Statement, query bool) (sql.Result, *sql.Rows, context.CancelFunc, error) {
	q, args, err := s.Build(d)
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	if query {
		rows, err := e.QueryContext(ctx, q, args...)
		if err != nil {
			cancel()
			return nil, nil, nil, err
		}
		return nil, rows, cancel, nil
	}
	defer cancel()
	res, err := e.ExecContext(ctx, q, args...)
	return res, nil, nil, err
}

func all(ctx context.Context, timeout time.Duration, e execer, d Dialect, s Statement, scan func(*sql.Rows) error) error {
	_, rows, cancel, err := run(ctx, timeout, e, d, s, true)
	if err != nil {
		return err
	}
	defer cancel()
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func one(ctx context.Context, timeout time.Duration, e execer, d Dialect, s Statement, dest []any) error {
	found := false
	err := all(ctx, timeout, e, d, s, func(r *sql.Rows) error {
		if found {
			return errors.New("One: more than one row")
		}
		found = true
		return r.Scan(dest...)
	})
	if err == nil && !found {
		return ErrNotFound
	}
	return err
}

// Exec runs a write on the primary.
func (db *DB) Exec(ctx context.Context, s Statement) (sql.Result, error) {
	db.markWrite(ctx)
	res, _, _, err := run(ctx, db.timeout, db.write, db.dialect, s, false)
	return res, err
}

// All iterates over the rows of a read.
func (db *DB) All(ctx context.Context, s Statement, scan func(*sql.Rows) error) error {
	return all(ctx, db.timeout, db.reader(ctx), db.dialect, s, scan)
}

// One scans exactly one row, or returns ErrNotFound.
func (db *DB) One(ctx context.Context, s Statement, dest ...any) error {
	return one(ctx, db.timeout, db.reader(ctx), db.dialect, s, dest)
}

// Conn reserves a primary connection (used by migrations).
func (db *DB) Conn(ctx context.Context) (*sql.Conn, error) { return db.write.Conn(ctx) }

// ── Transactions ──────────────────────────────────────────────────

// Tx is a transaction; Tx.Tx opens a nested savepoint.
type Tx struct {
	tx      *sql.Tx
	db      *DB
	depth   int
	counter *int
}

// Dialect returns the dialect.
func (t *Tx) Dialect() Dialect { return t.db.dialect }

// Exec runs inside the transaction.
func (t *Tx) Exec(ctx context.Context, s Statement) (sql.Result, error) {
	res, _, _, err := run(ctx, t.db.timeout, t.tx, t.db.dialect, s, false)
	return res, err
}

// All reads inside the transaction.
func (t *Tx) All(ctx context.Context, s Statement, scan func(*sql.Rows) error) error {
	return all(ctx, t.db.timeout, t.tx, t.db.dialect, s, scan)
}

// One reads one row inside the transaction.
func (t *Tx) One(ctx context.Context, s Statement, dest ...any) error {
	return one(ctx, t.db.timeout, t.tx, t.db.dialect, s, dest)
}

// Isolation re-exports sql.IsolationLevel.
type Isolation = sql.IsolationLevel

// Rows, Result and the Null types let application code scan results without importing database/sql.
type (
	Rows       = sql.Rows
	Result     = sql.Result
	NullString = sql.NullString
	NullInt64  = sql.NullInt64
	NullBool   = sql.NullBool
	NullTime   = sql.NullTime
)

// Tx runs fn in a transaction, committed if fn returns nil and rolled back
// otherwise. A panic rolls back and is re-raised.
func (db *DB) Tx(ctx context.Context, fn func(*Tx) error, iso ...Isolation) (err error) {
	db.markWrite(ctx)
	opts := &sql.TxOptions{}
	if len(iso) > 0 {
		opts.Isolation = iso[0]
	}
	stx, err := db.write.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	n := 0
	t := &Tx{tx: stx, db: db, counter: &n}
	defer func() {
		if p := recover(); p != nil {
			_ = stx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = stx.Rollback()
			return
		}
		err = stx.Commit()
	}()
	return fn(t)
}

// Tx runs fn in a savepoint; failure only rolls back the savepoint.
func (t *Tx) Tx(ctx context.Context, fn func(*Tx) error) (err error) {
	*t.counter++
	name := fmt.Sprintf("seha_sp_%d", *t.counter)
	if _, err := t.tx.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
		return err
	}
	inner := &Tx{tx: t.tx, db: t.db, depth: t.depth + 1, counter: t.counter}
	defer func() {
		if p := recover(); p != nil {
			_, _ = t.tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+name)
			panic(p)
		}
		if err != nil {
			_, _ = t.tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+name)
			return
		}
		_, err = t.tx.ExecContext(ctx, "RELEASE SAVEPOINT "+name)
	}()
	return fn(inner)
}

// Unwrap returns the underlying *sql.Tx.
func (t *Tx) Unwrap() *sql.Tx { return t.tx }

// CreateDatabase creates the MySQL database named in the URL if it is
// missing, and reports whether it did. SQLite files are created on open.
func CreateDatabase(c config.Database) (bool, error) {
	raw := c.URL
	if raw == "" && c.URLEnv != "" {
		raw = os.Getenv(c.URLEnv)
	}
	if raw == "" {
		return false, noURL(c.URLEnv)
	}
	switch {
	case strings.HasPrefix(raw, "sqlite:"):
		return false, nil
	case !strings.HasPrefix(raw, "mysql://") || c.Driver != "mysql":
		return false, fmt.Errorf("db:create supports mysql and sqlite; create the %s database with its own tools", c.Driver)
	}
	mc, err := mysqlConfig(raw)
	if err != nil {
		return false, err
	}
	name := mc.DBName
	mc.DBName = ""
	conn, err := mysqldrv.NewConnector(mc)
	if err != nil {
		return false, errors.New("invalid mysql URL")
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", name).Scan(&n); err != nil {
		return false, err
	}
	if n > 0 {
		return false, nil
	}
	// name matches ValidIdent, so it can be quoted safely.
	_, err = db.ExecContext(ctx, `CREATE DATABASE "`+name+`" CHARACTER SET utf8mb4 COLLATE utf8mb4_bin`)
	return err == nil, err
}

type urlError string

func (e urlError) Error() string { return string(e) }
func (e urlError) Unwrap() error { return ErrNoURL }

// noURL is the error of a database without URL, wrapping ErrNoURL.
func noURL(env string) error {
	return urlError(i18n.Sprintf("database: set %s or database.url", env))
}
