package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/seha-framework/seha-core-go/kernel"
)

// PageSession is a signed-in browser session; only the hash of its cookie is stored.
type PageSession struct {
	Hash              string
	Subject           string
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// PageSessionStore keeps page sessions. Find returns (nil, nil) when the
// session does not exist.
type PageSessionStore interface {
	Create(ctx context.Context, s PageSession) error
	Find(ctx context.Context, hash string) (*PageSession, error)
	Touch(ctx context.Context, hash string, expires time.Time) error
	Delete(ctx context.Context, hash string) error
	DeleteSubject(ctx context.Context, subject string) error
}

// MemoryPages is an in-memory store.
type MemoryPages struct {
	mu sync.Mutex
	m  map[string]PageSession
}

// NewMemoryPages returns an empty store.
func NewMemoryPages() *MemoryPages { return &MemoryPages{m: map[string]PageSession{}} }

func (m *MemoryPages) Create(_ context.Context, s PageSession) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m[s.Hash] = s
	return nil
}

func (m *MemoryPages) Find(_ context.Context, hash string) (*PageSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.m[hash]
	if !ok {
		return nil, nil
	}
	return &s, nil
}

func (m *MemoryPages) Touch(_ context.Context, hash string, exp time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.m[hash]; ok {
		s.ExpiresAt = exp
		m.m[hash] = s
	}
	return nil
}

func (m *MemoryPages) Delete(_ context.Context, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.m, hash)
	return nil
}

func (m *MemoryPages) DeleteSubject(_ context.Context, subject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for h, s := range m.m {
		if s.Subject == subject {
			delete(m.m, h)
		}
	}
	return nil
}

func (s *Service) hashPage(value string) string {
	m := hmac.New(sha256.New, s.pageKey)
	m.Write([]byte(value))
	return hex.EncodeToString(m.Sum(nil))
}

// Verify checks credentials with the same quotas, lockout and timing as the
// login route.
func (s *Service) Verify(ctx context.Context, ip netip.Addr, email, pass string) (string, error) {
	acct, err := s.checkCredentials(ctx, ip, email, pass)
	if err != nil {
		return "", err
	}
	return acct.ID, nil
}

// Open starts a page session for subject and returns the cookie value.
func (s *Service) Open(ctx context.Context, subject string) (string, error) {
	now := s.now()
	value := randomToken(32)
	abs := now.Add(s.cfg.Tokens.RefreshTTLAbsolute.D())
	exp := min64(now.Add(s.cfg.Tokens.RefreshTTLSliding.D()), abs)
	err := s.pages.Create(ctx, PageSession{Hash: s.hashPage(value), Subject: subject, ExpiresAt: exp, AbsoluteExpiresAt: abs})
	if err != nil {
		return "", err
	}
	return value, nil
}

// Lookup returns the principal of a page session, or nil when the session is
// unknown, expired, or its account is disabled.
func (s *Service) Lookup(ctx context.Context, value string) (*kernel.Principal, error) {
	if len(value) != 43 || strings.Trim(value, b64chars) != "" {
		return nil, nil
	}
	hash := s.hashPage(value)
	ps, err := s.pages.Find(ctx, hash)
	if err != nil || ps == nil {
		return nil, err
	}
	now := s.now()
	if !now.Before(ps.ExpiresAt) || !now.Before(ps.AbsoluteExpiresAt) {
		return nil, s.pages.Delete(ctx, hash)
	}
	acct, err := s.accounts.FindByID(ctx, ps.Subject)
	if err != nil {
		return nil, err
	}
	if acct == nil || acct.Disabled {
		return nil, s.pages.Delete(ctx, hash)
	}
	sliding := s.cfg.Tokens.RefreshTTLSliding.D()
	if ps.ExpiresAt.Sub(now) < sliding/2 {
		if err := s.pages.Touch(ctx, hash, min64(now.Add(sliding), ps.AbsoluteExpiresAt)); err != nil {
			return nil, err
		}
	}
	return &kernel.Principal{Subject: acct.ID, Scopes: acct.Scopes, ExpiresAt: ps.AbsoluteExpiresAt}, nil
}

// Close ends a page session.
func (s *Service) Close(ctx context.Context, value string) error {
	return s.pages.Delete(ctx, s.hashPage(value))
}

const b64chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

func min64(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

var _ kernel.PageSessions = (*Service)(nil)
