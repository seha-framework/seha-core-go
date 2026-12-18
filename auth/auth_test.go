package auth_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/auth"
	"github.com/seha-framework/seha-core-go/auth/keys"
	"github.com/seha-framework/seha-core-go/internal/fixture"
	"github.com/seha-framework/seha-core-go/kernel"
)

const (
	origin   = "http://localhost:5173"
	email    = "ana@exemple.fr"
	secret   = "correct horse battery staple"
	noteID   = "0193a4f0-0000-7000-8000-000000000001"
	notePath = "/v1/notes/" + noteID
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type env struct {
	t     *testing.T
	k     *kernel.Kernel
	svc   *auth.Service
	clock *clock
	root  string
	acc   *auth.MemoryAccounts
	ip    string
}

func project(t *testing.T) string {
	files := maps.Clone(fixture.AuthSchemas)
	files["contract/routes.toml"] = fixture.Base["contract/routes.toml"] + "\n" + fixture.AuthRoutes
	files["config/env/test.toml"] = "[password]\nmemory_kib = 8192\niterations = 1\n[cors]\norigins = [\"" + origin + "\"]\n[security]\nhsts = false\n"
	root := fixture.Write(t, files)
	if _, _, err := keys.Rotate(filepath.Join(root, "var/keys"), time.Now()); err != nil {
		t.Fatal(err)
	}
	return root
}

func setup(t *testing.T, root string) *env {
	t.Helper()
	if root == "" {
		root = project(t)
	}
	c := &clock{t: time.Now()}
	k, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Now: c.now,
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	acc := auth.NewMemoryAccounts()
	svc, err := auth.New(k.Config(), auth.Options{Root: root, Accounts: acc, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	hash, err := svc.Hasher().Hash(secret)
	if err != nil {
		t.Fatal(err)
	}
	acc.Put(auth.Account{ID: "u-ana", Email: email, PasswordHash: hash, Scopes: []string{"notes:read"}})

	k.Handle("system.health", func(*kernel.Call) (any, error) { return map[string]string{"status": "up"}, nil })
	k.Handle("notes.create", func(*kernel.Call) (any, error) { return nil, nil })
	k.Handle("notes.list", func(*kernel.Call) (any, error) { return map[string]int{"count": 0}, nil })
	k.Handle("notes.show", func(c *kernel.Call) (any, error) {
		return map[string]string{"id": c.Params["id"], "title": c.Principal.Subject}, nil
	})
	svc.Register(k)
	if err := k.Check(); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, k: k, svc: svc, clock: c, root: root, acc: acc, ip: "198.51.100.20"}
}

type resp struct {
	code    int
	header  http.Header
	body    map[string]any
	cookies map[string]*http.Cookie
}

func (r resp) data(key string) string {
	d, _ := r.body["data"].(map[string]any)
	s, _ := d[key].(string)
	return s
}

func (r resp) kind() string {
	e, _ := r.body["error"].(map[string]any)
	s, _ := e["kind"].(string)
	return s
}

// req: headers as pairs; "Cookie" takes "name=value".
func (e *env) req(method, path, body string, headers ...string) resp {
	e.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, path, rd)
	r.RemoteAddr = e.ip + ":4000"
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	e.k.ServeHTTP(w, r)
	out := resp{code: w.Code, header: w.Header(), cookies: map[string]*http.Cookie{}}
	_ = json.Unmarshal(w.Body.Bytes(), &out.body)
	for _, c := range (&http.Response{Header: w.Header()}).Cookies() {
		out.cookies[c.Name] = c
	}
	return out
}

func (e *env) loginCookie() (resp, string) {
	e.t.Helper()
	r := e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+secret+`"}`, "Origin", origin)
	if r.code != 200 {
		e.t.Fatalf("connexion : %d %v", r.code, r.body)
	}
	return r, r.cookies[auth.RefreshCookie].Value
}

func TestBrowserFlowAndReuseDetection(t *testing.T) {
	e := setup(t, "")
	r, rt1 := e.loginCookie()

	ck := r.cookies[auth.RefreshCookie]
	if !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || ck.MaxAge <= 0 {
		t.Errorf("attributs du cookie : %+v", ck)
	}
	if r.data("refresh_token") != "" || r.data("csrf_token") == "" || !strings.HasPrefix(r.data("access_token"), "v4.public.") {
		t.Errorf("corps de connexion : %v", r.body)
	}
	access1 := r.data("access_token")

	if r := e.req("GET", notePath, "", "Authorization", "Bearer "+access1); r.code != 200 || r.data("title") != "u-ana" {
		t.Fatalf("route protégée : %d %v", r.code, r.body)
	}

	// Rotation: new cookie, the old one is now used.
	r2 := e.req("POST", "/v1/auth/refresh", `{}`, "Origin", origin, "Cookie", auth.RefreshCookie+"="+rt1)
	if r2.code != 200 {
		t.Fatalf("rafraîchissement : %d %v", r2.code, r2.body)
	}
	rt2 := r2.cookies[auth.RefreshCookie].Value
	if rt2 == "" || rt2 == rt1 {
		t.Fatal("aucune rotation du jeton de rafraîchissement")
	}

	// Reusing the old token revokes the family and the access tokens.
	e.clock.t = e.clock.t.Add(time.Millisecond)
	if r := e.req("POST", "/v1/auth/refresh", `{}`, "Origin", origin, "Cookie", auth.RefreshCookie+"="+rt1); r.code != 401 || r.kind() != "auth.revoked" {
		t.Fatalf("réutilisation : %d %v", r.code, r.body)
	}
	if r := e.req("POST", "/v1/auth/refresh", `{}`, "Origin", origin, "Cookie", auth.RefreshCookie+"="+rt2); r.code != 401 || r.kind() != "auth.revoked" {
		t.Errorf("jeton légitime après vol : %d %v", r.code, r.body)
	}
	if r := e.req("GET", notePath, "", "Authorization", "Bearer "+access1); r.code != 401 || r.kind() != "auth.revoked" {
		t.Errorf("jeton d'accès après vol : %d %v", r.code, r.body)
	}
}

func TestCSRF(t *testing.T) {
	e := setup(t, "")
	r, rt := e.loginCookie()
	access, csrf := r.data("access_token"), r.data("csrf_token")
	bearer, cookie := "Bearer "+access, auth.RefreshCookie+"="+rt

	cases := []struct {
		name    string
		headers []string
	}{
		{"sans jeton CSRF", []string{"Authorization", bearer, "Cookie", cookie, "Origin", origin}},
		{"sans Origin", []string{"Authorization", bearer, "Cookie", cookie, auth.CSRFHeader, csrf}},
		{"inter-sites", []string{"Authorization", bearer, "Cookie", cookie, "Origin", origin, auth.CSRFHeader, csrf, "Sec-Fetch-Site", "cross-site"}},
		{"jeton falsifié", []string{"Authorization", bearer, "Cookie", cookie, "Origin", origin, auth.CSRFHeader, csrf[:len(csrf)-2] + "AA"}},
		{"jeton d'un autre cookie", []string{"Authorization", bearer, "Cookie", auth.RefreshCookie + "=seha_rt_autre", "Origin", origin, auth.CSRFHeader, csrf}},
	}
	for i, c := range cases {
		e.ip = "198.51.100." + string(rune('1'+i)) // quota auth.* : 5/min par IP
		if r := e.req("POST", "/v1/auth/logout", `{}`, c.headers...); r.code != 403 || r.kind() != "csrf.invalid" {
			t.Errorf("%s : %d %v", c.name, r.code, r.body)
		}
	}

	e.ip = "198.51.100.99"
	r = e.req("POST", "/v1/auth/logout", `{}`, "Authorization", bearer, "Cookie", cookie, "Origin", origin, auth.CSRFHeader, csrf)
	if r.code != 200 || r.cookies[auth.RefreshCookie].MaxAge >= 0 {
		t.Fatalf("déconnexion : %d %v %v", r.code, r.body, r.cookies)
	}
	if r := e.req("GET", notePath, "", "Authorization", bearer); r.kind() != "auth.revoked" {
		t.Errorf("jeton d'accès après déconnexion : %v", r.body)
	}
	if r := e.req("POST", "/v1/auth/refresh", `{}`, "Origin", origin, "Cookie", cookie); r.code != 401 {
		t.Errorf("rafraîchissement après déconnexion : %d", r.code)
	}
}

func TestBodyTransport(t *testing.T) {
	e := setup(t, "")
	r := e.req("POST", "/v1/auth/login", `{"email":"ANA@exemple.fr","password":"`+secret+`","transport":"body"}`)
	if r.code != 200 || len(r.cookies) != 0 || r.data("refresh_token") == "" || r.data("csrf_token") != "" {
		t.Fatalf("connexion mobile : %d %v %v", r.code, r.body, r.cookies)
	}
	rt := r.data("refresh_token")
	r2 := e.req("POST", "/v1/auth/refresh", `{"refresh_token":"`+rt+`"}`)
	if r2.code != 200 || r2.data("refresh_token") == rt {
		t.Fatalf("rafraîchissement mobile : %d %v", r2.code, r2.body)
	}
	// A token issued for the body and sent as a cookie revokes the family.
	rt2 := r2.data("refresh_token")
	if r := e.req("POST", "/v1/auth/refresh", `{}`, "Origin", origin, "Cookie", auth.RefreshCookie+"="+rt2); r.code != 401 {
		t.Errorf("changement de transport : %d", r.code)
	}
	if r := e.req("POST", "/v1/auth/refresh", `{"refresh_token":"`+rt2+`"}`); r.code != 401 {
		t.Errorf("famille non révoquée après changement de transport : %d", r.code)
	}
}

func TestLoginFailures(t *testing.T) {
	e := setup(t, "")
	unknown := e.req("POST", "/v1/auth/login", `{"email":"x@exemple.fr","password":"`+secret+`"}`)
	wrong := e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"mauvais mot de passe"}`)
	if unknown.code != 401 || wrong.code != 401 {
		t.Fatalf("%d %d", unknown.code, wrong.code)
	}
	um := unknown.body["error"].(map[string]any)["message"]
	wm := wrong.body["error"].(map[string]any)["message"]
	if um != wm {
		t.Errorf("énumération de comptes possible : %q / %q", um, wm)
	}
	for range 3 {
		e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"faux"}`)
	}
	r := e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+secret+`"}`)
	if r.code != 429 || r.header.Get("Retry-After") == "" {
		t.Errorf("verrouillage : %d %v", r.code, r.header)
	}
}

func TestDisabledAccountAndLogoutAll(t *testing.T) {
	e := setup(t, "")
	r := e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+secret+`","transport":"body"}`)
	access, rt := r.data("access_token"), r.data("refresh_token")

	e.clock.t = e.clock.t.Add(time.Millisecond)
	if r := e.req("POST", "/v1/auth/logout-all", `{}`, "Authorization", "Bearer "+access); r.code != 200 {
		t.Fatalf("déconnexion globale : %d %v", r.code, r.body)
	}
	if r := e.req("GET", notePath, "", "Authorization", "Bearer "+access); r.kind() != "auth.revoked" {
		t.Errorf("accès après déconnexion globale : %v", r.body)
	}
	if r := e.req("POST", "/v1/auth/refresh", `{"refresh_token":"`+rt+`"}`); r.code != 401 {
		t.Errorf("rafraîchissement après déconnexion globale : %d", r.code)
	}

	r = e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+secret+`","transport":"body"}`)
	acct, _ := e.acc.FindByID(nil, "u-ana")
	acct.Disabled = true
	e.acc.Put(*acct)
	if r := e.req("POST", "/v1/auth/refresh", `{"refresh_token":"`+r.data("refresh_token")+`"}`); r.code != 401 || r.kind() != "auth.revoked" {
		t.Errorf("compte désactivé : %d %v", r.code, r.body)
	}
}

func TestAccessTokenChecks(t *testing.T) {
	root := project(t)
	e := setup(t, root)
	r := e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+secret+`","transport":"body"}`)
	tok := r.data("access_token")

	bad := map[string][]string{
		"absent":            nil,
		"schéma Basic":      {"Authorization", "Basic " + tok},
		"altéré":            {"Authorization", "Bearer " + tok[:20] + flip(tok[20]) + tok[21:]},
		"sans pied de page": {"Authorization", "Bearer " + tok[:strings.LastIndexByte(tok, '.')]},
		"local":             {"Authorization", "Bearer v4.local." + tok[len("v4.public."):]},
		"JWT none":          {"Authorization", "Bearer eyJhbGciOiJub25lIn0.eyJzdWIiOiJ1LWFuYSJ9."},
		"double en-tête":    {"Authorization", "Bearer " + tok, "Authorization", "Bearer " + tok},
	}
	for name, h := range bad {
		if r := e.req("GET", notePath, "", h...); r.code != 401 {
			t.Errorf("%s : %d %v", name, r.code, r.body)
		}
	}

	// Same key ring, other audience: refused (implicit assertion and aud claim).
	other := setup(t, root)
	other.k.Config().Tokens.Audience = "autre-service"
	otherSvc, err := auth.New(other.k.Config(), auth.Options{Root: root, Accounts: other.acc, Now: other.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	probe := httptest.NewRequest("GET", notePath, nil)
	probe.Header.Set("Authorization", "Bearer "+tok)
	if _, err := otherSvc.Authenticate(probe.Context(), probe); err == nil {
		t.Error("jeton accepté par un service d'une autre audience")
	}
	if _, err := e.svc.Authenticate(probe.Context(), probe); err != nil {
		t.Fatalf("contrôle : %v", err)
	}

	// Expiry (access_ttl = 10 min, 30 s skew).
	e.clock.t = e.clock.t.Add(10*time.Minute + 31*time.Second)
	if r := e.req("GET", notePath, "", "Authorization", "Bearer "+tok); r.kind() != "auth.expired" {
		t.Errorf("expiration : %v", r.body)
	}
}

func flip(c byte) string {
	if c == 'A' {
		return "B"
	}
	return "A"
}

func TestKeyRotationKeepsOldTokensValid(t *testing.T) {
	root := project(t)
	e := setup(t, root)
	tok := e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+secret+`","transport":"body"}`).data("access_token")

	if _, removed, err := keys.Rotate(filepath.Join(root, "var/keys"), time.Now()); err != nil || len(removed) != 0 {
		t.Fatalf("rotation : %v %v", removed, err)
	}
	e2 := setup(t, root) // restart: the new key ring is loaded
	e2.clock.t = e.clock.t
	if r := e2.req("GET", notePath, "", "Authorization", "Bearer "+tok); r.code != 200 {
		t.Errorf("ancien jeton après rotation : %d %v", r.code, r.body)
	}
	fresh := e2.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+secret+`","transport":"body"}`).data("access_token")
	if fresh[strings.LastIndexByte(fresh, '.'):] == tok[strings.LastIndexByte(tok, '.'):] {
		t.Error("le nouveau jeton n'utilise pas la nouvelle clé")
	}
}

func TestPageSessionLifecycle(t *testing.T) {
	e := setup(t, "")
	ctx := context.Background()
	ip := netip.MustParseAddr(e.ip)
	if _, err := e.svc.Verify(ctx, ip, email, "wrong password!"); err == nil {
		t.Fatal("bad password accepted")
	}
	sub, err := e.svc.Verify(ctx, ip, strings.ToUpper(email), secret)
	if err != nil || sub != "u-ana" {
		t.Fatal(sub, err)
	}
	v, err := e.svc.Open(ctx, sub)
	if err != nil || len(v) != 43 {
		t.Fatal(v, err)
	}
	if p, err := e.svc.Lookup(ctx, v); err != nil || p == nil || p.Subject != "u-ana" || !p.HasScope("notes:read") {
		t.Fatal(p, err)
	}
	other := v[:42] + "A"
	if v[42] == 'A' {
		other = v[:42] + "B"
	}
	if p, _ := e.svc.Lookup(ctx, other); p != nil {
		t.Fatal("unknown value accepted")
	}
	cfg := e.k.Config().Tokens
	for i := 0; i < 3; i++ {
		e.clock.t = e.clock.t.Add(cfg.RefreshTTLSliding.D() * 3 / 4)
		if p, _ := e.svc.Lookup(ctx, v); p == nil {
			t.Fatalf("sliding expiry not renewed (%d)", i)
		}
	}
	e.clock.t = e.clock.t.Add(cfg.RefreshTTLSliding.D() + time.Second)
	if p, _ := e.svc.Lookup(ctx, v); p != nil {
		t.Fatal("expired session accepted")
	}
	v, _ = e.svc.Open(ctx, sub)
	e.acc.Put(auth.Account{ID: "u-ana", Email: email, Disabled: true})
	if p, _ := e.svc.Lookup(ctx, v); p != nil {
		t.Fatal("disabled account accepted")
	}
}
