package kernel_test

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"strings"
	"testing"
)

func welcome(t *testing.T, env, remote, method string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	k := boot(t, env, map[string]string{"seha.toml": "[project]\nname = \"<b>shop</b>\"\n"}, nil)
	req := httptest.NewRequest(method, "/", nil)
	req.RemoteAddr = remote
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	k.ServeHTTP(w, req)
	return w
}

func TestWelcomePageLocalLoopbackOnly(t *testing.T) {
	w := welcome(t, "local", "127.0.0.1:5000", "GET", "Accept-Language", "fr-FR,fr;q=0.9,en;q=0.8")
	body := w.Body.String()
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if !strings.Contains(body, "Projet prêt") || !strings.Contains(body, "./lode strata:lay") {
		t.Error("page content")
	}
	if strings.Contains(body, "<b>shop</b>") || !strings.Contains(body, "&lt;b&gt;shop&lt;/b&gt;") {
		t.Error("project name not escaped")
	}
	// One inline script, allowed by hash; no external source, no inline handler,
	// and tokens are never written to browser storage.
	low := strings.ToLower(body)
	if strings.Count(low, "<script>") != 1 || strings.Contains(low, "<script src") || strings.Contains(low, " onclick=") ||
		strings.Contains(low, "style=\"") || strings.Contains(body, "sessionStorage") {
		t.Error("unexpected script, inline handler or inline style")
	}
	js := body[strings.Index(body, "<script>")+8 : strings.Index(body, "</script>")]
	if strings.Count(js, "localStorage.setItem(") != 1 || !strings.Contains(js, "localStorage.setItem(K,v)") {
		t.Error("only the theme may be stored")
	}
	// Motion is allowed only for visitors who have not asked to reduce it.
	css0 := body[strings.Index(body, "<style>"):strings.Index(body, "</style>")]
	if i := strings.Index(css0, "animation"); i >= 0 && i < strings.Index(css0, "prefers-reduced-motion:no-preference") {
		t.Error("animation outside the reduced-motion guard")
	}
	// The CSP allows exactly the inline stylesheet that was served.
	css := body[strings.Index(body, "<style>")+7 : strings.Index(body, "</style>")]
	sum := sha256.Sum256([]byte(css))
	csp := w.Header().Get("Content-Security-Policy")
	jsSum := sha256.Sum256([]byte(js))
	if !strings.Contains(csp, "script-src 'sha256-"+base64.StdEncoding.EncodeToString(jsSum[:])+"'") || !strings.Contains(csp, "connect-src 'self'") {
		t.Errorf("csp %q does not match the script", csp)
	}
	if !strings.Contains(csp, "style-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") ||
		!strings.HasPrefix(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") {
		t.Errorf("csp %q does not match the stylesheet", csp)
	}
	if w.Header().Get("X-Frame-Options") != "DENY" {
		t.Error("security headers missing")
	}
	if en := welcome(t, "local", "[::1]:5000", "GET", "Accept-Language", "en-US"); !strings.Contains(en.Body.String(), "Project ready") {
		t.Error("English page over IPv6 loopback")
	}

	for name, w := range map[string]*httptest.ResponseRecorder{
		"test env":     welcome(t, "test", "127.0.0.1:5000", "GET"),
		"prod env":     welcome(t, "prod", "127.0.0.1:5000", "GET"),
		"remote peer":  welcome(t, "local", "192.168.1.20:5000", "GET"),
		"spoofed peer": welcome(t, "local", "192.168.1.20:5000", "GET", "X-Forwarded-For", "127.0.0.1"),
		"POST":         welcome(t, "local", "127.0.0.1:5000", "POST"),
	} {
		if w.Code == 200 || strings.Contains(w.Body.String(), "<html") {
			t.Errorf("%s: page served (%d)", name, w.Code)
		}
	}
}

func TestLocalSameOrigin(t *testing.T) {
	call := func(env, remote, host, origin string) int {
		k := boot(t, env, nil, nil)
		req := httptest.NewRequest("GET", "/v1/health", nil)
		req.RemoteAddr = remote
		req.Host = host
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		k.ServeHTTP(w, req)
		return w.Code
	}
	if c := call("local", "127.0.0.1:5000", "127.0.0.1:8080", "http://127.0.0.1:8080"); c != 200 {
		t.Errorf("own loopback origin: %d", c)
	}
	if c := call("local", "[::1]:5000", "localhost:8080", "http://localhost:8080"); c != 200 {
		t.Errorf("localhost origin: %d", c)
	}
	for name, c := range map[string]int{
		"rebound host":   call("local", "127.0.0.1:5000", "evil.test:8080", "http://evil.test:8080"),
		"other origin":   call("local", "127.0.0.1:5000", "127.0.0.1:8080", "http://127.0.0.1:9999"),
		"remote peer":    call("local", "192.168.1.20:5000", "127.0.0.1:8080", "http://127.0.0.1:8080"),
		"test env":       call("test", "127.0.0.1:5000", "127.0.0.1:8080", "http://127.0.0.1:8080"),
		"https mismatch": call("local", "127.0.0.1:5000", "127.0.0.1:8080", "https://127.0.0.1:8080"),
	} {
		if c != 403 {
			t.Errorf("%s: %d, want 403", name, c)
		}
	}
}
