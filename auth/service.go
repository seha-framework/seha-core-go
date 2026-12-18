// Package auth provides SEHA authentication: PASETO v4.public access tokens,
// opaque refresh tokens with rotation and families, revocation, CSRF,
// Argon2id hashing and progressive lockout.
package auth

import (
	"context"
	"errors"
	"github.com/seha-framework/seha-core-go/i18n"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/auth/keys"
	"github.com/seha-framework/seha-core-go/auth/password"
	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/ratelimit"
)

// Options de construction.
type Options struct {
	Root        string // project root (tokens.key_dir is relative to it)
	Accounts    Accounts
	Revocations Revocations      // default: in memory
	Refresh     RefreshStore     // default: in memory
	Pages       PageSessionStore // default: in memory
	Now         func() time.Time
}

// Service holds the authentication state.
type Service struct {
	cfg         *config.Config
	ring        *keys.Ring
	hasher      *password.Hasher
	accounts    Accounts
	revocations Revocations
	refresh     RefreshStore
	pages       PageSessionStore
	pageKey     []byte
	limiter     *ratelimit.Limiter
	lock        *lockout
	origins     map[string]bool
	refreshKey  []byte
	csrfKey     []byte
	now         func() time.Time
}

// New loads the key ring and prepares the service. It fails when a key is missing.
func New(cfg *config.Config, o Options) (*Service, error) {
	if o.Accounts == nil {
		return nil, i18n.New("auth: account store is required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Revocations == nil {
		o.Revocations = NewMemoryRevocations(o.Now)
	}
	if o.Refresh == nil {
		o.Refresh = NewMemoryRefresh()
	}
	if o.Pages == nil {
		o.Pages = NewMemoryPages()
	}
	dir := cfg.Tokens.KeyDir
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(o.Root, dir)
	}
	ring, err := keys.Load(dir)
	if err != nil {
		return nil, err
	}
	h, err := password.New(password.Params{
		MemoryKiB: cfg.Password.MemoryKiB, Iterations: cfg.Password.Iterations,
		Parallelism: cfg.Password.Parallelism,
		MinLength:   cfg.Password.MinLength, MaxLength: cfg.Password.MaxLength,
	})
	if err != nil {
		return nil, err
	}
	s := &Service{
		cfg: cfg, ring: ring, hasher: h, accounts: o.Accounts,
		revocations: o.Revocations, refresh: o.Refresh, pages: o.Pages,
		limiter: ratelimit.New(100_000, o.Now), lock: newLockout(100_000),
		origins:    map[string]bool{},
		refreshKey: ring.Derive("refresh"), csrfKey: ring.Derive("csrf"), pageKey: ring.Derive("page-session"),
		now: o.Now,
	}
	for _, origin := range cfg.CORS.Origins {
		s.origins[config.Origin(origin)] = true
	}
	return s, nil
}

// CursorKey is the key that signs list cursors.
func (s *Service) CursorKey() []byte { return s.ring.Derive("page-cursor") }

// Hasher exposes hashing (accounts created by the application).
func (s *Service) Hasher() *password.Hasher { return s.hasher }

// Register attaches the authenticator, the CSRF guard and the auth.* handlers
// declared in contract/routes.toml.
func (s *Service) Register(k *kernel.Kernel) {
	k.UseAuthenticator(s)
	k.UseCSRFGuard(s)
	k.UsePageKey(s.ring.Derive("page-csrf"))
	k.UsePageSessions(s)
	handlers := map[string]kernel.Handler{
		"auth.login": s.login, "auth.refresh": s.refreshHandler,
		"auth.logout": s.logout, "auth.logout_all": s.logoutAll,
	}
	if _, ok := s.accounts.(AccountCreator); ok {
		handlers["auth.register"] = s.register
	}
	for _, r := range k.Contract().Routes {
		if h, ok := handlers[r.Handler]; ok {
			k.Handle(r.Handler, h)
			delete(handlers, r.Handler)
		}
	}
}

func invalidCredentials() *kernel.Error {
	return kernel.Fail("auth.invalid", "Invalid credentials.")
}

func (s *Service) login(c *kernel.Call) (any, error) {
	var in struct {
		Email     string `json:"email"`
		Password  string `json:"password"`
		Transport string `json:"transport"`
	}
	if err := c.Bind(&in); err != nil {
		return nil, err
	}
	if in.Transport == "" {
		in.Transport = "cookie"
	}
	acct, err := s.checkCredentials(c.Context(), c.ClientIP, in.Email, in.Password)
	if err != nil {
		return nil, err
	}
	family := randomToken(16)
	return s.issue(c, acct, family, in.Transport, s.now().Add(s.cfg.Tokens.RefreshTTLAbsolute.D()))
}

func (s *Service) checkCredentials(ctx context.Context, ip netip.Addr, email, pass string) (*Account, error) {
	now := s.now()
	email = strings.ToLower(email)

	rate := s.cfg.Rate.AuthAccount
	if d := s.limiter.Allow("account|"+email, rate.Count, rate.Period); !d.Allowed {
		return nil, &kernel.Error{Kind: "rate.exceeded", RetryAfter: d.RetryAfter}
	}
	lockKey := email + "|" + ip.String()
	if w := s.lock.wait(lockKey, now); w > 0 {
		return nil, &kernel.Error{Kind: "rate.exceeded", RetryAfter: w}
	}

	acct, err := s.accounts.FindByEmail(ctx, email)
	if err != nil {
		return nil, err
	}
	if acct == nil || acct.Disabled {
		s.hasher.Dummy(pass) // same response time
		s.lock.fail(lockKey, now)
		return nil, invalidCredentials()
	}
	ok, rehash, _ := s.hasher.Verify(acct.PasswordHash, pass)
	if !ok {
		s.lock.fail(lockKey, now)
		return nil, invalidCredentials()
	}
	s.lock.reset(lockKey)
	if rehash {
		if h, err := s.hasher.Hash(pass); err == nil {
			_ = s.accounts.UpdatePasswordHash(ctx, acct.ID, h) // best effort: the login stays valid
		}
	}
	return acct, nil
}

// issue returns an access token and a new refresh token of the family.
func (s *Service) issue(c *kernel.Call, acct *Account, family, transport string, familyExp time.Time) (any, error) {
	access, _, err := s.issueAccess(acct.ID, acct.Scopes)
	if err != nil {
		return nil, err
	}
	now := s.now()
	rt := newRefreshToken()
	exp := now.Add(s.cfg.Tokens.RefreshTTLSliding.D())
	if exp.After(familyExp) {
		exp = familyExp
	}
	if err := s.refresh.Save(c.Context(), RefreshRecord{
		Hash: s.hashRefresh(rt), Family: family, Subject: acct.ID, Transport: transport,
		ExpiresAt: exp, FamilyExpiresAt: familyExp,
	}); err != nil {
		return nil, err
	}
	out := map[string]any{
		"access_token": access,
		"token_type":   "Bearer",
		"expires_in":   int(s.cfg.Tokens.AccessTTL.D() / time.Second),
	}
	if transport == "cookie" {
		c.SetCookie(refreshCookie(rt, exp, now))
		out["csrf_token"] = s.csrfToken(rt)
	} else {
		out["refresh_token"] = rt
	}
	return out, nil
}

func refreshCookie(value string, exp, now time.Time) *http.Cookie {
	maxAge := int(exp.Sub(now) / time.Second)
	if value == "" {
		maxAge = -1
	}
	return &http.Cookie{
		Name: RefreshCookie, Value: value, Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: maxAge,
	}
}

// presented returns the refresh token sent by the client and its transport.
func presented(c *kernel.Call, body string) (string, string, error) {
	cookie, hasCookie := c.Cookie(RefreshCookie)
	switch {
	case hasCookie && body != "":
		return "", "", kernel.Fail("request.malformed", "A single refresh token is expected.")
	case hasCookie:
		return cookie, "cookie", nil
	case body != "":
		return body, "body", nil
	}
	return "", "", nil
}

func (s *Service) refreshHandler(c *kernel.Call) (any, error) {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := c.Bind(&in); err != nil {
		return nil, err
	}
	rt, transport, err := presented(c, in.RefreshToken)
	if err != nil {
		return nil, err
	}
	if rt == "" {
		return nil, kernel.Fail("auth.missing", "")
	}
	if !validRefreshShape(rt) {
		return nil, invalid()
	}
	ctx := c.Context()
	rec, err := s.refresh.Consume(ctx, s.hashRefresh(rt), s.now())
	switch {
	case errors.Is(err, ErrRefreshReused):
		// Likely theft: the family is already revoked; also revoke the access tokens
		// in circulation for this subject.
		_ = s.revocations.RevokeSubject(ctx, rec.Subject, s.now())
		return nil, kernel.Fail("auth.revoked", "")
	case errors.Is(err, ErrRefreshRevoked):
		return nil, kernel.Fail("auth.revoked", "")
	case errors.Is(err, ErrRefreshExpired):
		return nil, kernel.Fail("auth.expired", "")
	case err != nil:
		return nil, invalid()
	}
	if rec.Transport != transport {
		_ = s.refresh.RevokeFamily(ctx, rec.Family)
		return nil, invalid()
	}
	acct, err := s.accounts.FindByID(ctx, rec.Subject)
	if err != nil {
		return nil, err
	}
	if acct == nil || acct.Disabled {
		_ = s.refresh.RevokeFamily(ctx, rec.Family)
		return nil, kernel.Fail("auth.revoked", "")
	}
	return s.issue(c, acct, rec.Family, rec.Transport, rec.FamilyExpiresAt)
}

func (s *Service) logout(c *kernel.Call) (any, error) {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := c.Bind(&in); err != nil {
		return nil, err
	}
	ctx := c.Context()
	p := c.Principal
	if err := s.revocations.RevokeToken(ctx, p.TokenID, p.ExpiresAt); err != nil {
		return nil, err
	}
	rt, transport, err := presented(c, in.RefreshToken)
	if err != nil {
		return nil, err
	}
	if rt != "" && validRefreshShape(rt) {
		rec, err := s.refresh.Consume(ctx, s.hashRefresh(rt), s.now())
		if !errors.Is(err, ErrRefreshUnknown) && rec.Subject == p.Subject {
			if err := s.refresh.RevokeFamily(ctx, rec.Family); err != nil {
				return nil, err
			}
		}
	}
	if transport == "cookie" {
		c.SetCookie(refreshCookie("", time.Time{}, time.Time{}))
	}
	return map[string]any{"revoked": true}, nil
}

func (s *Service) logoutAll(c *kernel.Call) (any, error) {
	ctx := c.Context()
	sub := c.Principal.Subject
	if err := s.revocations.RevokeSubject(ctx, sub, s.now()); err != nil {
		return nil, err
	}
	if err := s.refresh.RevokeSubject(ctx, sub); err != nil {
		return nil, err
	}
	if err := s.pages.DeleteSubject(ctx, sub); err != nil {
		return nil, err
	}
	if _, ok := c.Cookie(RefreshCookie); ok {
		c.SetCookie(refreshCookie("", time.Time{}, time.Time{}))
	}
	return map[string]any{"revoked": true}, nil
}

// Compile-time check: the service satisfies the kernel interfaces.
var (
	_ kernel.Authenticator = (*Service)(nil)
	_ kernel.CSRFGuard     = (*Service)(nil)
)
