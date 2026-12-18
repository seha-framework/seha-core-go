// Package sqlstore implements the auth stores on a SQL database. The tables are
// created by the project's initial stratum (accounts, seha_refresh,
// seha_revoked_tokens, seha_revoked_subjects, seha_page_sessions).
package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/auth"
	"github.com/seha-framework/seha-core-go/data"
)

// Stores groups the stores sharing one database.
type Stores struct {
	Accounts    *Accounts
	Revocations *Revocations
	Refresh     *Refresh
	Pages       *Pages
}

// New returns the stores backed by db.
func New(db *data.DB) Stores {
	return Stores{&Accounts{db}, &Revocations{db}, &Refresh{db}, &Pages{db}}
}

// Accounts reads the accounts table. Scopes are stored space-separated.
type Accounts struct{ db *data.DB }

func scanAccount(db *data.DB, ctx context.Context, s data.Statement) (*auth.Account, error) {
	var a auth.Account
	var scopes sql.NullString
	err := db.One(ctx, s, &a.ID, &a.Email, &a.PasswordHash, &scopes, &a.Disabled)
	if errors.Is(err, data.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.Scopes = strings.Fields(scopes.String)
	return &a, nil
}

// FindByEmail returns nil, nil when no account matches.
func (s *Accounts) FindByEmail(ctx context.Context, email string) (*auth.Account, error) {
	return scanAccount(s.db, ctx, data.SQL(`SELECT id, email, password_hash, scopes, disabled FROM accounts WHERE email = ?`, strings.ToLower(email)))
}

// FindByID returns nil, nil when no account matches.
func (s *Accounts) FindByID(ctx context.Context, id string) (*auth.Account, error) {
	return scanAccount(s.db, ctx, data.SQL(`SELECT id, email, password_hash, scopes, disabled FROM accounts WHERE id = ?`, id))
}

// UpdatePasswordHash stores a rehashed password.
func (s *Accounts) UpdatePasswordHash(ctx context.Context, id, hash string) error {
	_, err := s.db.Exec(ctx, data.SQL(`UPDATE accounts SET password_hash = ? WHERE id = ?`, hash, id))
	return err
}

// Create inserts an account; the password must already be hashed.
func (s *Accounts) Create(ctx context.Context, a auth.Account) error {
	_, err := s.db.Exec(ctx, data.SQL(`INSERT INTO accounts (id, email, password_hash, scopes, disabled) VALUES (?, ?, ?, ?, ?)`,
		a.ID, strings.ToLower(a.Email), a.PasswordHash, strings.Join(a.Scopes, " "), a.Disabled))
	return err
}

// Revocations stores revoked token ids and per-subject cut-off times.
type Revocations struct{ db *data.DB }

// RevokeToken revokes one access token until its expiry.
func (s *Revocations) RevokeToken(ctx context.Context, jti string, until time.Time) error {
	st := data.SQL(`INSERT INTO seha_revoked_tokens (jti, "until") VALUES (?, ?)
		ON CONFLICT (jti) DO UPDATE SET "until" = excluded."until"`, jti, until.UTC())
	if s.db.Dialect().Name() == "mysql" {
		st = data.SQL(`INSERT INTO seha_revoked_tokens (jti, "until") VALUES (?, ?)
		ON DUPLICATE KEY UPDATE "until" = VALUES("until")`, jti, until.UTC())
	}
	_, err := s.db.Exec(ctx, st)
	return err
}

// RevokeSubject revokes every access token of subject issued before `before`.
func (s *Revocations) RevokeSubject(ctx context.Context, subject string, before time.Time) error {
	st := data.SQL(`INSERT INTO seha_revoked_subjects (subject, revoked_before) VALUES (?, ?)
		ON CONFLICT (subject) DO UPDATE SET revoked_before = excluded.revoked_before`, subject, before.UTC())
	if s.db.Dialect().Name() == "mysql" {
		st = data.SQL(`INSERT INTO seha_revoked_subjects (subject, revoked_before) VALUES (?, ?)
		ON DUPLICATE KEY UPDATE revoked_before = VALUES(revoked_before)`, subject, before.UTC())
	}
	_, err := s.db.Exec(ctx, st)
	return err
}

// Check reports whether a token is revoked.
func (s *Revocations) Check(ctx context.Context, jti, subject string, iat time.Time) (bool, error) {
	var until time.Time
	err := s.db.One(ctx, data.SQL(`SELECT "until" FROM seha_revoked_tokens WHERE jti = ?`, jti), &until)
	if err == nil && until.After(time.Now()) {
		return true, nil
	}
	if err != nil && !errors.Is(err, data.ErrNotFound) {
		return false, err
	}
	var before time.Time
	err = s.db.One(ctx, data.SQL(`SELECT revoked_before FROM seha_revoked_subjects WHERE subject = ?`, subject), &before)
	if errors.Is(err, data.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return iat.Before(before), nil
}

// Refresh stores refresh token hashes. Consume runs in a transaction with a
// row lock, so two concurrent uses of one token cannot both succeed.
type Refresh struct{ db *data.DB }

// Save stores a new refresh token.
func (s *Refresh) Save(ctx context.Context, r auth.RefreshRecord) error {
	_, err := s.db.Exec(ctx, data.SQL(`INSERT INTO seha_refresh (hash, family, subject, transport, expires_at, family_expires_at, used, revoked)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, r.Hash, r.Family, r.Subject, r.Transport, r.ExpiresAt.UTC(), r.FamilyExpiresAt.UTC(), false, false))
	return err
}

// Consume marks a token used and returns its record.
func (s *Refresh) Consume(ctx context.Context, hash string, now time.Time) (auth.RefreshRecord, error) {
	var rec auth.RefreshRecord
	var revoked bool
	var outcome error
	err := s.db.Tx(ctx, func(tx *data.Tx) error {
		lock := data.SQL(`SELECT family, subject, transport, expires_at, family_expires_at, used, revoked FROM seha_refresh WHERE hash = ?`, hash)
		if tx.Dialect().LockRows() {
			lock = data.SQL(`SELECT family, subject, transport, expires_at, family_expires_at, used, revoked FROM seha_refresh WHERE hash = ? FOR UPDATE`, hash)
		}
		err := tx.One(ctx, lock, &rec.Family, &rec.Subject, &rec.Transport, &rec.ExpiresAt, &rec.FamilyExpiresAt, &rec.Used, &revoked)
		if errors.Is(err, data.ErrNotFound) {
			outcome = auth.ErrRefreshUnknown
			return nil
		}
		if err != nil {
			return err
		}
		rec.Hash = hash
		switch {
		case revoked:
			outcome = auth.ErrRefreshRevoked
		case rec.Used:
			outcome = auth.ErrRefreshReused
			_, err = tx.Exec(ctx, data.SQL(`UPDATE seha_refresh SET revoked = ? WHERE family = ?`, true, rec.Family))
		case !now.Before(rec.ExpiresAt) || !now.Before(rec.FamilyExpiresAt):
			outcome = auth.ErrRefreshExpired
		default:
			rec.Used = true
			_, err = tx.Exec(ctx, data.SQL(`UPDATE seha_refresh SET used = ? WHERE hash = ?`, true, hash))
		}
		return err
	})
	if err != nil {
		return auth.RefreshRecord{}, err
	}
	if outcome == nil {
		_, _ = s.db.Exec(ctx, data.SQL(`DELETE FROM seha_refresh WHERE family_expires_at < ?`, now.UTC()))
	}
	return rec, outcome
}

// RevokeFamily revokes every token of a family.
func (s *Refresh) RevokeFamily(ctx context.Context, family string) error {
	_, err := s.db.Exec(ctx, data.SQL(`UPDATE seha_refresh SET revoked = ? WHERE family = ?`, true, family))
	return err
}

// RevokeSubject revokes every family of a subject.
func (s *Refresh) RevokeSubject(ctx context.Context, subject string) error {
	_, err := s.db.Exec(ctx, data.SQL(`UPDATE seha_refresh SET revoked = ? WHERE subject = ?`, true, subject))
	return err
}

// Pages stores page session hashes.
type Pages struct{ db *data.DB }

// Create stores a new session.
func (s *Pages) Create(ctx context.Context, p auth.PageSession) error {
	_, err := s.db.Exec(ctx, data.SQL(`INSERT INTO seha_page_sessions (hash, subject, expires_at, absolute_expires_at) VALUES (?, ?, ?, ?)`,
		p.Hash, p.Subject, p.ExpiresAt.UTC(), p.AbsoluteExpiresAt.UTC()))
	return err
}

// Find returns nil, nil when no session matches.
func (s *Pages) Find(ctx context.Context, hash string) (*auth.PageSession, error) {
	p := auth.PageSession{Hash: hash}
	err := s.db.One(ctx, data.SQL(`SELECT subject, expires_at, absolute_expires_at FROM seha_page_sessions WHERE hash = ?`, hash),
		&p.Subject, &p.ExpiresAt, &p.AbsoluteExpiresAt)
	if errors.Is(err, data.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// Touch moves the sliding expiry.
func (s *Pages) Touch(ctx context.Context, hash string, exp time.Time) error {
	_, err := s.db.Exec(ctx, data.SQL(`UPDATE seha_page_sessions SET expires_at = ? WHERE hash = ?`, exp.UTC(), hash))
	return err
}

// Delete ends a session and drops the expired ones.
func (s *Pages) Delete(ctx context.Context, hash string) error {
	if _, err := s.db.Exec(ctx, data.SQL(`DELETE FROM seha_page_sessions WHERE hash = ?`, hash)); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, data.SQL(`DELETE FROM seha_page_sessions WHERE absolute_expires_at < ?`, time.Now().UTC()))
	return err
}

// DeleteSubject ends every session of a subject.
func (s *Pages) DeleteSubject(ctx context.Context, subject string) error {
	_, err := s.db.Exec(ctx, data.SQL(`DELETE FROM seha_page_sessions WHERE subject = ?`, subject))
	return err
}
