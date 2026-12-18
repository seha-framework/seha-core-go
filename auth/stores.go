package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// ── Comptes ────────────────────────────────────────────────────────────────

// Account is the minimal view of an account that authentication needs.
type Account struct {
	ID           string
	Email        string
	PasswordHash string
	Scopes       []string
	Disabled     bool
}

// Accounts is provided by the application (data layer).
// Both lookups return (nil, nil) when the account does not exist.
type Accounts interface {
	FindByEmail(ctx context.Context, email string) (*Account, error)
	FindByID(ctx context.Context, id string) (*Account, error)
	UpdatePasswordHash(ctx context.Context, id, hash string) error
}

// MemoryAccounts is an in-memory implementation (tests, development).
type MemoryAccounts struct {
	mu   sync.RWMutex
	byID map[string]*Account
}

// NewMemoryAccounts returns an empty store.
func NewMemoryAccounts() *MemoryAccounts { return &MemoryAccounts{byID: map[string]*Account{}} }

// Put adds or replaces an account.
func (m *MemoryAccounts) Put(a Account) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a.Email = strings.ToLower(a.Email)
	m.byID[a.ID] = &a
}

func (m *MemoryAccounts) FindByEmail(_ context.Context, email string) (*Account, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, a := range m.byID {
		if a.Email == email {
			c := *a
			return &c, nil
		}
	}
	return nil, nil
}

func (m *MemoryAccounts) FindByID(_ context.Context, id string) (*Account, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if a, ok := m.byID[id]; ok {
		c := *a
		return &c, nil
	}
	return nil, nil
}

func (m *MemoryAccounts) UpdatePasswordHash(_ context.Context, id, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.byID[id]; ok {
		a.PasswordHash = hash
	}
	return nil
}

// ── Access token revocation ───────────────────────

// Revocations stores revoked jti values and subject-wide revocations.
type Revocations interface {
	RevokeToken(ctx context.Context, jti string, until time.Time) error
	RevokeSubject(ctx context.Context, subject string, before time.Time) error
	// Check returns true when the token (jti, sub, iat) is revoked.
	Check(ctx context.Context, jti, subject string, issuedAt time.Time) (bool, error)
}

// MemoryRevocations is an in-memory store, purged on expiry.
type MemoryRevocations struct {
	mu       sync.Mutex
	tokens   map[string]time.Time
	subjects map[string]time.Time
	now      func() time.Time
}

// NewMemoryRevocations returns an empty store.
func NewMemoryRevocations(now func() time.Time) *MemoryRevocations {
	if now == nil {
		now = time.Now
	}
	return &MemoryRevocations{tokens: map[string]time.Time{}, subjects: map[string]time.Time{}, now: now}
}

func (m *MemoryRevocations) RevokeToken(_ context.Context, jti string, until time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens[jti] = until
	return nil
}

func (m *MemoryRevocations) RevokeSubject(_ context.Context, subject string, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if before.After(m.subjects[subject]) {
		m.subjects[subject] = before
	}
	return nil
}

func (m *MemoryRevocations) Check(_ context.Context, jti, subject string, iat time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if until, ok := m.tokens[jti]; ok {
		if until.After(now) {
			return true, nil
		}
		delete(m.tokens, jti)
	}
	if before, ok := m.subjects[subject]; ok && iat.Before(before) {
		return true, nil
	}
	return false, nil
}

// ── Refresh tokens ─────────────────────────

// Errors of the refresh store.
var (
	ErrRefreshUnknown = errors.New("unknown refresh token")
	ErrRefreshReused  = errors.New("refresh token reused: family revoked")
	ErrRefreshRevoked = errors.New("family revoked")
	ErrRefreshExpired = errors.New("refresh token expired")
)

// RefreshRecord: a token is only stored as an HMAC hash.
type RefreshRecord struct {
	Hash            string
	Family          string
	Subject         string
	Transport       string // cookie | body
	ExpiresAt       time.Time
	FamilyExpiresAt time.Time
	Used            bool
}

// RefreshStore must make Consume atomic: two concurrent uses of the same token
// cannot both succeed.
type RefreshStore interface {
	Save(ctx context.Context, rec RefreshRecord) error
	Consume(ctx context.Context, hash string, now time.Time) (RefreshRecord, error)
	RevokeFamily(ctx context.Context, family string) error
	RevokeSubject(ctx context.Context, subject string) error
}

// MemoryRefresh is an in-memory store.
type MemoryRefresh struct {
	mu      sync.Mutex
	byHash  map[string]*RefreshRecord
	revoked map[string]time.Time // famille → fin de conservation
}

// NewMemoryRefresh returns an empty store.
func NewMemoryRefresh() *MemoryRefresh {
	return &MemoryRefresh{byHash: map[string]*RefreshRecord{}, revoked: map[string]time.Time{}}
}

func (m *MemoryRefresh) Save(_ context.Context, rec RefreshRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, dup := m.byHash[rec.Hash]; dup {
		return errors.New("duplicate refresh hash")
	}
	m.byHash[rec.Hash] = &rec
	return nil
}

func (m *MemoryRefresh) Consume(_ context.Context, hash string, now time.Time) (RefreshRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked(now)
	rec, ok := m.byHash[hash]
	if !ok {
		return RefreshRecord{}, ErrRefreshUnknown
	}
	if _, revoked := m.revoked[rec.Family]; revoked {
		return *rec, ErrRefreshRevoked
	}
	if rec.Used {
		m.revokeFamilyLocked(rec.Family, rec.FamilyExpiresAt)
		return *rec, ErrRefreshReused
	}
	if !now.Before(rec.ExpiresAt) || !now.Before(rec.FamilyExpiresAt) {
		return *rec, ErrRefreshExpired
	}
	rec.Used = true
	return *rec, nil
}

func (m *MemoryRefresh) revokeFamilyLocked(family string, until time.Time) {
	m.revoked[family] = until
}

func (m *MemoryRefresh) RevokeFamily(_ context.Context, family string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	until := time.Now().Add(24 * time.Hour)
	for _, r := range m.byHash {
		if r.Family == family && r.FamilyExpiresAt.After(until) {
			until = r.FamilyExpiresAt
		}
	}
	m.revokeFamilyLocked(family, until)
	return nil
}

func (m *MemoryRefresh) RevokeSubject(_ context.Context, subject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.byHash {
		if r.Subject == subject {
			m.revokeFamilyLocked(r.Family, r.FamilyExpiresAt)
		}
	}
	return nil
}

// sweepLocked removes records whose family has expired. Used tokens are kept
// until then: that is how reuse is detected.
func (m *MemoryRefresh) sweepLocked(now time.Time) {
	for h, r := range m.byHash {
		if !now.Before(r.FamilyExpiresAt) {
			delete(m.byHash, h)
		}
	}
	for f, until := range m.revoked {
		if !now.Before(until) {
			delete(m.revoked, f)
		}
	}
}

// ── Verrouillage progressif ──────────────────────────────────────

type lockState struct {
	fails int
	until time.Time
	seen  time.Time
}

// lockout delays attempts exponentially after 5 failures for (account, IP).
type lockout struct {
	mu      sync.Mutex
	m       map[string]*lockState
	maxKeys int
}

const (
	lockFreeAttempts = 5
	lockMax          = 15 * time.Minute
	lockForget       = time.Hour
)

func newLockout(maxKeys int) *lockout { return &lockout{m: map[string]*lockState{}, maxKeys: maxKeys} }

// wait returns the delay left before the next attempt.
func (l *lockout) wait(key string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s, ok := l.m[key]; ok && s.until.After(now) {
		return s.until.Sub(now)
	}
	return 0
}

func (l *lockout) fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.m[key]
	if !ok {
		if len(l.m) >= l.maxKeys {
			for k, v := range l.m {
				if now.Sub(v.seen) > lockForget {
					delete(l.m, k)
				}
			}
		}
		if len(l.m) >= l.maxKeys {
			return // table full: the per-account and per-IP quotas still apply
		}
		s = &lockState{}
		l.m[key] = s
	}
	if now.Sub(s.seen) > lockForget {
		s.fails = 0
	}
	s.fails++
	s.seen = now
	if s.fails >= lockFreeAttempts {
		d := time.Second << min(s.fails-lockFreeAttempts, 10)
		s.until = now.Add(min(d, lockMax))
	}
}

func (l *lockout) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, key)
}
