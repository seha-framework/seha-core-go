package auth

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/schema"
)

// AccountCreator is implemented by account stores that allow self sign-up.
// The auth.register handler is only bound when the store implements it; a
// contract declaring auth.register with any other store then fails at boot
// because the route has no handler.
type AccountCreator interface {
	Create(ctx context.Context, a Account) error
}

// Create adds an account; an existing address is left untouched.
func (m *MemoryAccounts) Create(_ context.Context, a Account) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a.Email = strings.ToLower(a.Email)
	for _, x := range m.byID {
		if x.Email == a.Email {
			return nil
		}
	}
	m.byID[a.ID] = &a
	return nil
}

// RegisterAccepted is the body of every successful auth.register response.
// It is the same whether the address was new or already taken, so the route
// cannot be used to find out which addresses have an account.
type RegisterAccepted struct {
	Accepted bool `json:"accepted"`
}

func (s *Service) register(c *kernel.Call) (any, error) {
	creator, ok := s.accounts.(AccountCreator)
	if !ok {
		return nil, kernel.Fail("system.fault", "")
	}
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := c.Bind(&in); err != nil {
		return nil, err
	}
	email := strings.ToLower(in.Email)
	rate := s.cfg.Rate.AuthAccount
	if d := s.limiter.Allow("register|"+email, rate.Count, rate.Period); !d.Allowed {
		return nil, &kernel.Error{Kind: "rate.exceeded", RetryAfter: d.RetryAfter}
	}
	if err := s.hasher.CheckPolicy(in.Password); err != nil {
		return nil, &kernel.Error{Kind: "input.invalid", Fields: []schema.FieldError{{Path: "/password", Rule: "password_policy"}}}
	}
	// Hash before the lookup so both outcomes cost the same time.
	hash, err := s.hasher.Hash(in.Password)
	if err != nil {
		return nil, err
	}
	existing, err := s.accounts.FindByEmail(c.Context(), email)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		err := creator.Create(c.Context(), Account{ID: newID(s.now()), Email: email, PasswordHash: hash})
		if err != nil {
			// A concurrent sign-up for the same address hits the unique index.
			if again, ferr := s.accounts.FindByEmail(c.Context(), email); ferr != nil || again == nil {
				return nil, err
			}
		}
	}
	return RegisterAccepted{Accepted: true}, nil
}

// newID returns an RFC 9562 version 7 UUID.
func newID(now time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(now.UnixMilli())<<16)
	rand.Read(b[6:])
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
