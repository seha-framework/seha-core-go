package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"net/http"

	"github.com/seha-framework/seha-core-go/kernel"
)

// RefreshCookie: the __Host- prefix implies Secure, Path=/ and no Domain (not shareable).
const RefreshCookie = "__Host-seha_rt"

// CSRFHeader carries the CSRF token.
const CSRFHeader = "Seha-CSRF"

const csrfNonce = 16

// csrfToken binds a CSRF token to the refresh token of the cookie, without storage:
// nonce ‖ HMAC(key, nonce ‖ SHA-256(cookie)). The client keeps it in memory and
// sends it back in the Seha-CSRF header.
func (s *Service) csrfToken(refresh string) string {
	nonce := make([]byte, csrfNonce)
	if _, err := rand.Read(nonce); err != nil {
		panic("seha: random source unavailable")
	}
	return b64.EncodeToString(append(nonce, s.csrfMAC(nonce, refresh)...))
}

func (s *Service) csrfMAC(nonce []byte, refresh string) []byte {
	sum := sha256.Sum256([]byte(refresh))
	m := hmac.New(sha256.New, s.csrfKey)
	m.Write(nonce)
	m.Write(sum[:])
	return m.Sum(nil)
}

var safeFetchSite = map[string]bool{"same-origin": true, "same-site": true, "none": true}

// tokenExempt: routes that only issue tokens. After a page reload the client has
// lost its CSRF token (kept in memory) and must be able to get it back.
// Origin and Sec-Fetch-Site are still required, and CORS keeps a third-party
// site from reading the response.
var tokenExempt = map[string]bool{"auth.login": true, "auth.refresh": true}

// CheckCSRF implements kernel.CSRFGuard.
// Without a session cookie the request carries no ambient authority: nothing to check.
func (s *Service) CheckCSRF(r *http.Request, routeID string) error {
	ck, err := r.Cookie(RefreshCookie)
	if err != nil {
		return nil
	}
	deny := kernel.Fail("csrf.invalid", "")
	origin := r.Header.Get("Origin")
	if origin == "" || !s.origins[origin] {
		return deny
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && !safeFetchSite[site] {
		return deny
	}
	if tokenExempt[routeID] {
		return nil
	}
	raw, err := b64.DecodeString(r.Header.Get(CSRFHeader))
	if err != nil || len(raw) != csrfNonce+sha256.Size {
		return deny
	}
	if !hmac.Equal(raw[csrfNonce:], s.csrfMAC(raw[:csrfNonce], ck.Value)) {
		return deny
	}
	return nil
}
