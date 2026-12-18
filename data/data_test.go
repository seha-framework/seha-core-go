package data

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/config"
)

var notes = DefineTable("notes", "id", "title", "rank", "owner")

func openSQLite(t *testing.T, url string) *DB {
	t.Helper()
	db, err := Open(t.TempDir(), config.Database{Driver: "sqlite", URL: url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if _, err := db.Exec(ctx, SQL(`CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, rank INTEGER, owner TEXT)`)); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestBuildPerDialect(t *testing.T) {
	q := notes.Select("id", "title").Where("owner", "=", "u1").Where("rank", "IN", []int{1, 2}).OrderBy("rank", "desc").Limit(10)
	pg, pgArgs, err := q.Build(postgres{})
	if err != nil {
		t.Fatal(err)
	}
	if pg != `SELECT "id", "title" FROM "notes" WHERE "owner" = $1 AND "rank" IN ($2, $3) ORDER BY "rank" DESC LIMIT 10` || len(pgArgs) != 3 {
		t.Errorf("postgres: %s %v", pg, pgArgs)
	}
	lite, _, _ := q.Build(sqlite{})
	if !strings.Contains(lite, `"owner" = ? AND "rank" IN (?, ?)`) {
		t.Errorf("sqlite: %s", lite)
	}

	up, args, err := notes.Update(map[string]any{"title": "t", "rank": 2}).Where("id", "=", "n1").Build(postgres{})
	if err != nil || up != `UPDATE "notes" SET "rank" = $1, "title" = $2 WHERE "id" = $3` || len(args) != 3 {
		t.Errorf("update: %s %v %v", up, args, err)
	}
}

func TestBuilderRefusals(t *testing.T) {
	cases := map[string]Statement{
		"unknown column":         notes.Select("id", "password"),
		"unknown where column":   notes.Select().Where("id; DROP TABLE notes", "=", 1),
		"injected sort column":   notes.Select().OrderBy("rank DESC; --", "asc"),
		"invalid sort direction": notes.Select().OrderBy("rank", "desc; DROP"),
		"unknown operator":       notes.Select().Where("rank", "OR 1=1 --", 1),
		"update without where":   notes.Update(map[string]any{"title": "x"}),
		"delete without where":   notes.Delete(),
		"insert unknown column":  notes.Insert(map[string]any{"is_admin": true}),
		"empty IN":               notes.Select().Where("rank", "IN", []int{}),
		"limit too high":         notes.Select().Limit(5000),
		"raw marker mismatch":    SQL("SELECT 1 WHERE ? = ?", 1),
	}
	for name, s := range cases {
		if _, _, err := s.Build(postgres{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("DefineTable accepted an invalid identifier")
		}
	}()
	DefineTable("notes;drop", "id")
}

func TestPlaceholderRewriteSkipsLiterals(t *testing.T) {
	q, n := rewritePlaceholders(postgres{}, `SELECT '?' , "a?b", ? FROM t WHERE x = ?`)
	if q != `SELECT '?' , "a?b", $1 FROM t WHERE x = $2` || n != 2 {
		t.Errorf("%s (%d)", q, n)
	}
}

func TestSQLiteRoundTripAndTransactions(t *testing.T) {
	db := openSQLite(t, "sqlite::memory:")
	ctx := context.Background()

	if _, err := db.Exec(ctx, notes.Insert(map[string]any{"id": "n1", "title": "a", "rank": 1, "owner": "u1"})); err != nil {
		t.Fatal(err)
	}
	hostile := "x'); DROP TABLE notes; --"
	if _, err := db.Exec(ctx, notes.Insert(map[string]any{"id": "n2", "title": hostile, "rank": 2, "owner": "u1"})); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := db.One(ctx, notes.Select("title").Where("id", "=", "n2"), &title); err != nil || title != hostile {
		t.Fatalf("bound value altered: %q %v", title, err)
	}
	if err := db.One(ctx, notes.Select("title").Where("id", "=", "nope"), &title); !errors.Is(err, ErrNotFound) {
		t.Errorf("not found: %v", err)
	}

	boom := errors.New("boom")
	err := db.Tx(ctx, func(tx *Tx) error {
		if _, err := tx.Exec(ctx, notes.Insert(map[string]any{"id": "n3", "title": "c", "owner": "u1"})); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || count(t, db) != 2 {
		t.Errorf("rollback: %v, %d rows", err, count(t, db))
	}

	err = db.Tx(ctx, func(tx *Tx) error {
		tx.Exec(ctx, notes.Insert(map[string]any{"id": "n4", "title": "d", "owner": "u1"}))
		inner := tx.Tx(ctx, func(sp *Tx) error {
			sp.Exec(ctx, notes.Insert(map[string]any{"id": "n5", "title": "e", "owner": "u1"}))
			return boom
		})
		if !errors.Is(inner, boom) {
			t.Errorf("savepoint error: %v", inner)
		}
		return nil
	})
	if err != nil || count(t, db) != 3 {
		t.Errorf("savepoint: %v, %d rows (want 3)", err, count(t, db))
	}

	func() {
		defer func() { recover() }()
		db.Tx(ctx, func(tx *Tx) error {
			tx.Exec(ctx, notes.Insert(map[string]any{"id": "n6", "title": "f", "owner": "u1"}))
			panic("handler bug")
		})
	}()
	if count(t, db) != 3 {
		t.Error("panic did not roll back")
	}
}

func count(t *testing.T, db *DB) int {
	t.Helper()
	n := 0
	if err := db.All(context.Background(), notes.Select("id"), func(*sql.Rows) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReadYourWrites(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "primary.sqlite")
	replica := filepath.Join(dir, "replica.sqlite")
	for _, p := range []string{primary, replica} {
		db, err := Open(dir, config.Database{Driver: "sqlite", URL: "sqlite:" + p})
		if err != nil {
			t.Fatal(err)
		}
		db.Exec(context.Background(), SQL(`CREATE TABLE notes (id TEXT, title TEXT, rank INTEGER, owner TEXT)`))
		db.Close()
	}
	t.Setenv("TEST_READS", "sqlite:"+replica)
	db, err := Open(dir, config.Database{Driver: "sqlite", URL: "sqlite:" + primary, ReadURLsEnv: "TEST_READS"})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := Session(context.Background())
	if count(t, db) != 0 {
		t.Fatal("setup")
	}
	if _, err := db.Exec(ctx, notes.Insert(map[string]any{"id": "n1", "title": "a", "owner": "u"})); err != nil {
		t.Fatal(err)
	}
	n := 0
	db.All(ctx, notes.Select("id"), func(*sql.Rows) error { n++; return nil })
	if n != 1 {
		t.Error("read after write in the same session went to the replica")
	}
	m := 0
	db.All(context.Background(), notes.Select("id"), func(*sql.Rows) error { m++; return nil })
	if m != 0 {
		t.Error("read outside the session did not use the replica")
	}
	if _, err := db.reads[0].Exec("INSERT INTO notes (id) VALUES ('x')"); err == nil {
		t.Error("replica connection accepted a write")
	}
}

// TestRawSQLRejectsVariables compiles a program that passes a string variable
// to data.SQL and expects the compiler to refuse it.
func TestRawSQLRejectsVariables(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles an external program")
	}
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	_, self, _, _ := runtime.Caller(0)
	coreDir := filepath.Dir(filepath.Dir(self))

	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gomod, _ := os.ReadFile(filepath.Join(coreDir, "go.mod"))
	goVersion := "1.26"
	for _, l := range strings.Split(string(gomod), "\n") {
		if v, ok := strings.CutPrefix(l, "go "); ok {
			goVersion = v
		}
	}
	write("go.mod", "module probe\n\ngo "+goVersion+"\n\nrequire github.com/seha-framework/seha-core-go v0.0.0\n\nreplace github.com/seha-framework/seha-core-go => "+strconv.Quote(coreDir)+"\n")
	write("main.go", `package main

import "github.com/seha-framework/seha-core-go/data"

func main() {
	userInput := "1; DROP TABLE accounts"
	_ = data.SQL("SELECT id FROM accounts WHERE id = ?", userInput)
	_ = data.SQL(userInput)
}
`)
	cmd := exec.Command(gobin, "build", "-mod=mod", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("data.SQL accepted a string variable")
	}
	if !strings.Contains(string(out), "cannot use userInput") {
		t.Fatalf("unexpected compiler output:\n%s", out)
	}
	if strings.Count(string(out), "cannot use") != 1 {
		t.Errorf("the constant form should compile:\n%s", out)
	}
}

func TestPostgresLive(t *testing.T) {
	url := os.Getenv("SEHA_TEST_PG_URL")
	if url == "" {
		t.Skip("SEHA_TEST_PG_URL not set")
	}
	db, err := Open("", config.Database{Driver: "postgres", URL: url})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	db.Exec(ctx, SQL(`DROP TABLE IF EXISTS notes`))
	if _, err := db.Exec(ctx, SQL(`CREATE TABLE notes (id text PRIMARY KEY, title text, rank integer, owner text)`)); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(ctx, SQL(`DROP TABLE notes`))
	if _, err := db.Exec(ctx, notes.Insert(map[string]any{"id": "n1", "title": "a", "rank": 1, "owner": "u"})); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := db.One(ctx, notes.Select("title").Where("rank", "IN", []int{1, 2}), &title); err != nil || title != "a" {
		t.Fatalf("%q %v", title, err)
	}
}

func TestAfter(t *testing.T) {
	for driver, want := range map[string]string{
		"postgres": `SELECT "id", "title" FROM "notes" WHERE "owner" = $1 AND ("rank" > $2 OR ("rank" = $3 AND "id" > $4)) ORDER BY "rank" ASC, "id" ASC LIMIT 3`,
		"sqlite":   `SELECT "id", "title" FROM "notes" WHERE "owner" = ? AND ("rank" > ? OR ("rank" = ? AND "id" > ?)) ORDER BY "rank" ASC, "id" ASC LIMIT 3`,
	} {
		d, err := DialectFor(driver)
		if err != nil {
			t.Fatal(err)
		}
		q, args, err := notes.Select("id", "title").Where("owner", "=", "u").After("rank", ">", 2, "id", "n1").OrderBy("rank", "asc").OrderBy("id", "asc").Limit(3).Build(d)
		if err != nil || q != want || len(args) != 4 || args[1] != 2 || args[2] != 2 || args[3] != "n1" {
			t.Errorf("%s:\n got %s %v %v\nwant %s", driver, q, args, err, want)
		}
	}
	d, _ := DialectFor("sqlite")
	if q, _, _ := notes.Select("id").After("id", "<", nil, "id", "n1").Build(d); q != `SELECT "id" FROM "notes" WHERE "id" < ?` {
		t.Errorf("key only: %s", q)
	}
	if _, _, err := notes.Select("id").After("rank", "=", 1, "id", "n1").Build(d); err == nil {
		t.Error("operator = accepted")
	}
}

func TestMySQLConfig(t *testing.T) {
	mc, err := mysqlConfig("mysql://app:s%40cret@127.0.0.1:3307/shop")
	if err != nil || mc.User != "app" || mc.Passwd != "s@cret" || mc.Addr != "127.0.0.1:3307" || mc.DBName != "shop" || !mc.ParseTime {
		t.Fatalf("%+v %v", mc, err)
	}
	mc, err = mysqlConfig("mysql://root@localhost/shop?socket=/tmp/mysql.sock")
	if err != nil || mc.Net != "unix" || mc.Addr != "/tmp/mysql.sock" {
		t.Fatalf("%+v %v", mc, err)
	}
	if mc, _ := mysqlConfig("mysql://root@localhost/shop"); mc.Addr != "localhost:3306" {
		t.Errorf("default port: %s", mc.Addr)
	}
	for _, bad := range []string{"mysql://root@h/", "mysql://root@h/Shop", "mysql://root@h/db?tls=false", "mysql://root@h/db;drop"} {
		if _, err := mysqlConfig(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := Open("", config.Database{Driver: "sqlite", URL: "mysql://root@h/db"}); err == nil {
		t.Error("mysql URL accepted with driver sqlite")
	}
}

func TestMySQLLive(t *testing.T) {
	url := os.Getenv("SEHA_TEST_MYSQL_URL")
	if url == "" {
		t.Skip("SEHA_TEST_MYSQL_URL not set")
	}
	db, err := Open("", config.Database{Driver: "mysql", URL: url})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	db.Exec(ctx, SQL(`DROP TABLE IF EXISTS notes`))
	if _, err := db.Exec(ctx, SQL(`CREATE TABLE notes (id varchar(20) PRIMARY KEY, title text, "rank" integer, owner text) ENGINE=InnoDB`)); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(ctx, SQL(`DROP TABLE notes`))
	if _, err := db.Exec(ctx, notes.Insert(map[string]any{"id": "n1", "title": "a'\"", "rank": 1, "owner": "u"})); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := db.One(ctx, notes.Select("title").Where("rank", "IN", []int{1, 2}), &title); err != nil || title != "a'\"" {
		t.Fatalf("%q %v", title, err)
	}
	err = db.Tx(ctx, func(tx *Tx) error {
		var id string
		return tx.One(ctx, notes.Select("id").Where("id", "=", "n1").ForUpdate(), &id)
	})
	if err != nil {
		t.Fatal(err)
	}
}
