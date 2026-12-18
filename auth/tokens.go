package auth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/auth/paseto"
	"github.com/seha-framework/seha-core-go/kernel"
)

const (
	maxTokenLen  = 4096
	maxFooterLen = 256
	// refreshPrefix makes tokens visible to secret scanners.
	refreshPrefix = "seha_rt_"
	maxRefreshLen = 64
)

var b64 = base64.RawURLEncoding

type claims struct {
	Iss string   `json:"iss"`
	Aud string   `json:"aud"`
	Sub string   `json:"sub"`
	Iat string   `json:"iat"`
	Nbf string   `json:"nbf"`
	Exp string   `json:"exp"`
	Jti string   `json:"jti"`
	Scp []string `json:"scp"`
}

type footer struct {
	Kid string `json:"kid"`
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("seha: random source unavailable")
	}
	return b64.EncodeToString(b)
}

// implicit binds every token to the audience without sending it twice.
func (s *Service) implicit() []byte { return []byte("seha:" + s.cfg.Tokens.Audience) }

// issueAccess signs a PASETO v4.public access token.
func (s *Service) issueAccess(sub string, scopes []string) (string, time.Time, error) {
	now := s.now().UTC()
	exp := now.Add(s.cfg.Tokens.AccessTTL.D())
	if scopes == nil {
		scopes = []string{}
	}
	msg, err := json.Marshal(claims{
		Iss: s.cfg.Tokens.Issuer, Aud: s.cfg.Tokens.Audience, Sub: sub,
		Iat: now.Format(time.RFC3339Nano), Nbf: now.Format(time.RFC3339Nano), Exp: exp.Format(time.RFC3339Nano),
		Jti: randomToken(16), Scp: scopes,
	})
	if err != nil {
		return "", time.Time{}, err
	}
	key := s.ring.Active()
	f, _ := json.Marshal(footer{Kid: key.ID})
	return paseto.Sign(key.Private, msg, f, s.implicit()), exp, nil
}

func invalid() *kernel.Error { return kernel.Fail("auth.invalid", "") }

// verifyAccess runs every check; any anomaly gives auth.invalid,
// except expiry (auth.expired) and revocation (auth.revoked).
func (s *Service) verifyAccess(ctx context.Context, token string) (*kernel.Principal, error) {
	if len(token) > maxTokenLen {
		return nil, invalid()
	}
	fraw, err := paseto.Footer(token, maxFooterLen)
	if err != nil || fraw == nil {
		return nil, invalid()
	}
	var f footer
	if err := strictDecode(fraw, &f); err != nil {
		return nil, invalid()
	}
	key := s.ring.Lookup(f.Kid)
	if key == nil {
		return nil, invalid()
	}
	msg, err := paseto.Verify(key.Public, token, s.implicit())
	if err != nil {
		return nil, invalid()
	}
	var c claims
	if err := strictDecode(msg, &c); err != nil {
		return nil, invalid()
	}
	if c.Iss != s.cfg.Tokens.Issuer || c.Aud != s.cfg.Tokens.Audience || c.Sub == "" || c.Jti == "" {
		return nil, invalid()
	}
	iat, e1 := time.Parse(time.RFC3339Nano, c.Iat)
	nbf, e2 := time.Parse(time.RFC3339Nano, c.Nbf)
	exp, e3 := time.Parse(time.RFC3339Nano, c.Exp)
	if e1 != nil || e2 != nil || e3 != nil {
		return nil, invalid()
	}
	now, skew := s.now(), s.cfg.Tokens.ClockSkew.D()
	if iat.After(now.Add(skew)) || nbf.After(now.Add(skew)) || exp.Sub(iat) > time.Hour {
		return nil, invalid()
	}
	if !now.Add(-skew).Before(exp) {
		return nil, kernel.Fail("auth.expired", "")
	}
	revoked, err := s.revocations.Check(ctx, c.Jti, c.Sub, iat)
	if err != nil {
		return nil, kernel.Fail("system.unavailable", "").Wrap(err) // fail closed
	}
	if revoked {
		return nil, kernel.Fail("auth.revoked", "")
	}
	return &kernel.Principal{Subject: c.Sub, Scopes: c.Scp, TokenID: c.Jti, ExpiresAt: exp}, nil
}

func strictDecode(b []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return paseto.ErrInvalid
	}
	return nil
}

// Authenticate implements kernel.Authenticator: "Authorization: Bearer" header.
func (s *Service) Authenticate(ctx context.Context, r *http.Request) (*kernel.Principal, error) {
	h := r.Header.Values("Authorization")
	if len(h) == 0 {
		return nil, kernel.Fail("auth.missing", "")
	}
	if len(h) > 1 {
		return nil, invalid()
	}
	scheme, tok, ok := strings.Cut(h[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || tok == "" {
		return nil, invalid()
	}
	return s.verifyAccess(ctx, tok)
}

// hashRefresh: only the HMAC hash is stored.
func (s *Service) hashRefresh(tok string) string {
	m := hmac.New(sha256.New, s.refreshKey)
	m.Write([]byte(tok))
	return hex.EncodeToString(m.Sum(nil))
}

func newRefreshToken() string { return refreshPrefix + randomToken(32) }

func validRefreshShape(t string) bool {
	return len(t) <= maxRefreshLen && strings.HasPrefix(t, refreshPrefix)
}
