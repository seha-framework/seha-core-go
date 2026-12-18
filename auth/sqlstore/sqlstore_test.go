package sqlstore

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/auth"
	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
)

const schema = `
CREATE TABLE accounts (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL,
  scopes TEXT NOT NULL DEFAULT '', disabled BOOLEAN NOT NULL DEFAULT 0);
CREATE TABLE seha_refresh (hash TEXT PRIMARY KEY, family TEXT NOT NULL, subject TEXT NOT NULL,
  transport TEXT NOT NULL, expires_at TIMESTAMP NOT NULL, family_expires_at TIMESTAMP NOT NULL,
  used BOOLEAN NOT NULL, revoked BOOLEAN NOT NULL);
CREATE TABLE seha_revoked_tokens (jti TEXT PRIMARY KEY, until TIMESTAMP NOT NULL);
CREATE TABLE seha_revoked_subjects (subject TEXT PRIMARY KEY, revoked_before TIMESTAMP NOT NULL);
CREATE TABLE seha_page_sessions (hash TEXT PRIMARY KEY, subject TEXT NOT NULL, expires_at TIMESTAMP NOT NULL, absolute_expires_at TIMESTAMP NOT NULL);`

const mysqlSchema = `
CREATE TABLE accounts (id varchar(36) PRIMARY KEY, email varchar(254) UNIQUE NOT NULL, password_hash text NOT NULL,
  scopes varchar(2000) NOT NULL DEFAULT '', disabled BOOLEAN NOT NULL DEFAULT 0) ENGINE=InnoDB;
CREATE TABLE seha_refresh (hash varchar(64) PRIMARY KEY, family varchar(64) NOT NULL, subject varchar(64) NOT NULL,
  transport varchar(16) NOT NULL, expires_at datetime(6) NOT NULL, family_expires_at datetime(6) NOT NULL,
  used BOOLEAN NOT NULL, revoked BOOLEAN NOT NULL) ENGINE=InnoDB;
CREATE TABLE seha_revoked_tokens (jti varchar(64) PRIMARY KEY, "until" datetime(6) NOT NULL) ENGINE=InnoDB;
CREATE TABLE seha_revoked_subjects (subject varchar(64) PRIMARY KEY, revoked_before datetime(6) NOT NULL) ENGINE=InnoDB;
CREATE TABLE seha_page_sessions (hash varchar(64) PRIMARY KEY, subject varchar(64) NOT NULL, expires_at datetime(6) NOT NULL, absolute_expires_at datetime(6) NOT NULL) ENGINE=InnoDB`

func open(t *testing.T) Stores {
	t.Helper()
	ctx := context.Background()
	if url := os.Getenv("SEHA_TEST_MYSQL_URL"); url != "" {
		db, err := data.Open("", config.Database{Driver: "mysql", URL: url})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.Exec(ctx, data.SQL(`DROP TABLE IF EXISTS accounts, seha_refresh, seha_revoked_tokens, seha_revoked_subjects, seha_page_sessions`))
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		for _, stmt := range strings.Split(mysqlSchema, ";") {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				t.Fatal(err)
			}
		}
		return New(db)
	}
	db, err := data.Open(t.TempDir(), config.Database{Driver: "sqlite", URL: "sqlite:var/t.sqlite", StatementTimeout: config.Duration(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(ctx, data.SQL(schema)); err != nil {
		t.Fatal(err)
	}
	return New(db)
}

func TestAccounts(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if err := s.Accounts.Create(ctx, auth.Account{ID: "a1", Email: "Ada@Example.org", PasswordHash: "h", Scopes: []string{"notes:read", "notes:write"}}); err != nil {
		t.Fatal(err)
	}
	a, err := s.Accounts.FindByEmail(ctx, "ada@example.org")
	if err != nil || a == nil || a.ID != "a1" || len(a.Scopes) != 2 || a.Disabled {
		t.Fatalf("%+v %v", a, err)
	}
	if a, err := s.Accounts.FindByID(ctx, "nope"); a != nil || err != nil {
		t.Errorf("unknown id: %+v %v", a, err)
	}
	s.Accounts.UpdatePasswordHash(ctx, "a1", "h2")
	if a, _ := s.Accounts.FindByID(ctx, "a1"); a.PasswordHash != "h2" {
		t.Error("rehash not stored")
	}
}

func TestRevocations(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	s.Revocations.RevokeToken(ctx, "j1", now.Add(time.Hour))
	s.Revocations.RevokeToken(ctx, "j1", now.Add(2*time.Hour))
	if r, err := s.Revocations.Check(ctx, "j1", "u", now); !r || err != nil {
		t.Errorf("revoked jti: %v %v", r, err)
	}
	if r, _ := s.Revocations.Check(ctx, "j2", "u", now); r {
		t.Error("unrelated jti revoked")
	}
	s.Revocations.RevokeSubject(ctx, "u", now)
	if r, _ := s.Revocations.Check(ctx, "j2", "u", now.Add(-time.Minute)); !r {
		t.Error("token issued before subject revocation accepted")
	}
	if r, _ := s.Revocations.Check(ctx, "j3", "u", now.Add(time.Minute)); r {
		t.Error("token issued after subject revocation refused")
	}
}

func record(hash string, now time.Time) auth.RefreshRecord {
	return auth.RefreshRecord{Hash: hash, Family: "f1", Subject: "u", Transport: "cookie",
		ExpiresAt: now.Add(time.Hour), FamilyExpiresAt: now.Add(24 * time.Hour)}
}

func TestRefreshRotationAndReuse(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	s.Refresh.Save(ctx, record("h1", now))
	rec, err := s.Refresh.Consume(ctx, "h1", now)
	if err != nil || rec.Family != "f1" || rec.Transport != "cookie" {
		t.Fatalf("%+v %v", rec, err)
	}
	s.Refresh.Save(ctx, auth.RefreshRecord{Hash: "h2", Family: "f1", Subject: "u", Transport: "cookie", ExpiresAt: now.Add(time.Hour), FamilyExpiresAt: now.Add(24 * time.Hour)})
	if _, err := s.Refresh.Consume(ctx, "h1", now); !errors.Is(err, auth.ErrRefreshReused) {
		t.Fatalf("reuse: %v", err)
	}
	if _, err := s.Refresh.Consume(ctx, "h2", now); !errors.Is(err, auth.ErrRefreshRevoked) {
		t.Errorf("sibling after reuse: %v", err)
	}
	if _, err := s.Refresh.Consume(ctx, "zz", now); !errors.Is(err, auth.ErrRefreshUnknown) {
		t.Errorf("unknown: %v", err)
	}
	s.Refresh.Save(ctx, auth.RefreshRecord{Hash: "h3", Family: "f2", Subject: "v", Transport: "body", ExpiresAt: now.Add(time.Minute), FamilyExpiresAt: now.Add(time.Hour)})
	if _, err := s.Refresh.Consume(ctx, "h3", now.Add(2*time.Minute)); !errors.Is(err, auth.ErrRefreshExpired) {
		t.Errorf("expired: %v", err)
	}
	s.Refresh.Save(ctx, auth.RefreshRecord{Hash: "h4", Family: "f3", Subject: "v", Transport: "body", ExpiresAt: now.Add(time.Hour), FamilyExpiresAt: now.Add(time.Hour)})
	s.Refresh.RevokeSubject(ctx, "v")
	if _, err := s.Refresh.Consume(ctx, "h4", now); !errors.Is(err, auth.ErrRefreshRevoked) {
		t.Errorf("revoked subject: %v", err)
	}
}

func TestConcurrentConsume(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	s.Refresh.Save(ctx, record("h1", now))
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Refresh.Consume(ctx, "h1", now); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Errorf("%d concurrent consumes succeeded, want 1", ok)
	}
}

func TestPages(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	if err := s.Pages.Create(ctx, auth.PageSession{Hash: "h1", Subject: "u1", ExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	p, err := s.Pages.Find(ctx, "h1")
	if err != nil || p == nil || p.Subject != "u1" || !p.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("%+v %v", p, err)
	}
	if err := s.Pages.Touch(ctx, "h1", now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Pages.Find(ctx, "h1"); !p.ExpiresAt.Equal(now.Add(2 * time.Hour)) {
		t.Fatal(p.ExpiresAt)
	}
	if err := s.Pages.DeleteSubject(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Pages.Find(ctx, "h1"); p != nil || err != nil {
		t.Fatalf("%+v %v", p, err)
	}
}
