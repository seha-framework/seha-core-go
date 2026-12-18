package kernel

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/config"
)

// ── Correlation id (ULID) ─────────────────────────────

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func newTrace(now time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(now.UnixMilli())<<16)
	if _, err := io.ReadFull(rand.Reader, b[6:]); err != nil {
		panic("seha: random source unavailable") // crypto/rand never fails
	}
	// 128 bits → 26 base32 characters (the first one carries 3 bits).
	out := make([]byte, 26)
	hi := binary.BigEndian.Uint64(b[:8])
	lo := binary.BigEndian.Uint64(b[8:])
	for i := 25; i >= 0; i-- {
		out[i] = crockford[lo&31]
		lo = lo>>5 | hi<<59
		hi >>= 5
	}
	return string(out)
}

// ── Security headers ───────────────────────────────

func setSecurityHeaders(h http.Header, cfg *config.Config) {
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	if cfg.Security.HSTS {
		v := "max-age=63072000; includeSubDomains"
		if cfg.Security.HSTSPreload {
			v += "; preload"
		}
		h.Set("Strict-Transport-Security", v)
	}
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Permissions-Policy", "accelerometer=(), camera=(), geolocation=(), microphone=(), payment=(), usb=()")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
}

// ── Client address ────────────────────────────────────────────

func trusted(a netip.Addr, proxies []netip.Prefix) bool {
	for _, p := range proxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// clientIP: the TCP peer address is authoritative, unless the peer is a trusted
// proxy; then X-Forwarded-For is read from right to left up to the first
// untrusted address.
func clientIP(r *http.Request, proxies []netip.Prefix) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	peer := ap.Addr().Unmap()
	if !trusted(peer, proxies) {
		return peer
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	last := peer
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			return last
		}
		a = a.Unmap()
		if !trusted(a, proxies) {
			return a
		}
		last = a
	}
	return last
}

// ── Logging with redaction ───────────────────────

var secretKey = regexp.MustCompile(`(?i)pass|secret|token|key|auth|cookie|session|card|iban|ssn|csrf`)

// redact hides every value whose key suggests a secret, at any group level.
func redact(_ []string, a slog.Attr) slog.Attr {
	if secretKey.MatchString(a.Key) {
		return slog.String(a.Key, "[secret]")
	}
	return a
}

// NewLogger returns the JSON logger, with redaction always on.
func NewLogger(w io.Writer, level string) *slog.Logger {
	var lv slog.Level
	_ = lv.UnmarshalText([]byte(level))
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lv, ReplaceAttr: redact}))
}

// ── Contexte d'appel ───────────────────────────────────────────────────────

// Principal is the authenticated identity.
type Principal struct {
	Subject   string
	Scopes    []string
	TokenID   string    // jti of the access token
	ExpiresAt time.Time // expiry of the access token
}

// HasScope reports whether the principal holds scope s.
func (p *Principal) HasScope(s string) bool {
	for _, x := range p.Scopes {
		if x == s {
			return true
		}
	}
	return false
}

// Authenticator verifies tokens; the authentication module provides it.
// It returns an *Error of kind auth.* on failure.
type Authenticator interface {
	Authenticate(ctx context.Context, r *http.Request) (*Principal, error)
}

// PageSessions keeps the signed-in sessions of HTML pages; the authentication
// module provides it. Lookup returns (nil, nil) for an unknown or expired session.
type PageSessions interface {
	Verify(ctx context.Context, ip netip.Addr, email, password string) (subject string, err error)
	Open(ctx context.Context, subject string) (value string, err error)
	Lookup(ctx context.Context, value string) (*Principal, error)
	Close(ctx context.Context, value string) error
}

// CSRFGuard checks unsafe requests that carry ambient authority
// (a cookie). It returns nil when the request carries none.
type CSRFGuard interface {
	CheckCSRF(r *http.Request, routeID string) error
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}
