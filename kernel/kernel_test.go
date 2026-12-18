package kernel_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/internal/fixture"
	"github.com/seha-framework/seha-core-go/kernel"
)

const noteID = "0193a4f0-0000-7000-8000-000000000001"

type fakeAuth struct{ scopes []string }

func (f fakeAuth) Authenticate(_ context.Context, r *http.Request) (*kernel.Principal, error) {
	if r.Header.Get("Authorization") != "Bearer ok" {
		return nil, kernel.Fail("auth.invalid", "")
	}
	return &kernel.Principal{Subject: "u1", Scopes: f.scopes}, nil
}

func boot(t *testing.T, env string, override map[string]string, extra func(*kernel.Kernel)) *kernel.Kernel {
	t.Helper()
	k, err := kernel.Boot(kernel.Options{
		Root: fixture.Write(t, override), Env: env,
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	k.Handle("system.health", func(c *kernel.Call) (any, error) {
		lastHasSession = data.HasSession(c.Context())
		return map[string]string{"status": "up"}, nil
	})
	k.Handle("notes.create", func(c *kernel.Call) (any, error) {
		var in struct {
			Title string `json:"title"`
		}
		if err := c.Bind(&in); err != nil {
			return nil, err
		}
		return map[string]string{"id": noteID, "title": in.Title}, nil
	})
	k.Handle("notes.list", func(c *kernel.Call) (any, error) {
		n, _ := c.Query["limit"].(json.Number).Int64()
		return map[string]int64{"count": n}, nil
	})
	k.Handle("notes.show", func(c *kernel.Call) (any, error) {
		return map[string]string{"id": c.Params["id"], "title": "t"}, nil
	})
	if extra != nil {
		extra(k)
	}
	if err := k.Check(); err != nil {
		t.Fatal(err)
	}
	return k
}

type resp struct {
	code   int
	header http.Header
	body   map[string]any
	raw    string
}

func do(t *testing.T, h http.Handler, method, target, body string, headers ...string) resp {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rd)
	req.RemoteAddr = "203.0.113.7:5000"
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	r := resp{code: w.Code, header: w.Header(), raw: w.Body.String()}
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &r.body); err != nil {
			t.Fatalf("réponse non JSON : %q", w.Body.String())
		}
	}
	return r
}

func kind(r resp) string {
	e, _ := r.body["error"].(map[string]any)
	s, _ := e["kind"].(string)
	return s
}

func TestHealthAndHeaders(t *testing.T) {
	k := boot(t, "prod", nil, nil)
	r := do(t, k, "GET", "/v1/health", "")
	if r.code != 200 || r.body["ok"] != true || r.body["data"].(map[string]any)["status"] != "up" {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	want := map[string]string{
		"X-Frame-Options":           "DENY",
		"X-Content-Type-Options":    "nosniff",
		"Referrer-Policy":           "no-referrer",
		"Cache-Control":             "no-store",
		"Strict-Transport-Security": "max-age=63072000; includeSubDomains",
		"Content-Type":              "application/json; charset=utf-8",
	}
	for h, v := range want {
		if got := r.header.Get(h); got != v {
			t.Errorf("%s = %q, attendu %q", h, got, v)
		}
	}
	if !strings.Contains(r.header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Error("CSP absente")
	}
	trace := r.header.Get("Seha-Trace")
	if len(trace) != 26 || r.body["meta"].(map[string]any)["trace"] != trace {
		t.Errorf("trace %q", trace)
	}
	if r.header.Get("Server") != "" || r.header.Get("X-Powered-By") != "" {
		t.Error("en-tête révélant le logiciel")
	}
}

func TestRouting(t *testing.T) {
	k := boot(t, "local", nil, nil)
	if r := do(t, k, "GET", "/v1/nope", ""); r.code != 404 || kind(r) != "resource.not_found" {
		t.Errorf("404 : %d %s", r.code, r.raw)
	}
	r := do(t, k, "DELETE", "/v1/notes", "")
	if r.code != 405 || r.header.Get("Allow") != "GET, POST" {
		t.Errorf("405 : %d %q", r.code, r.header.Get("Allow"))
	}
	if r := do(t, k, "GET", "/v1/notes/../health", ""); r.code != 404 {
		t.Errorf("traversée : %d", r.code)
	}
}

func TestCORS(t *testing.T) {
	k := boot(t, "local", nil, nil)
	r := do(t, k, "GET", "/v1/health", "", "Origin", "http://localhost:5173")
	if r.code != 200 || r.header.Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Errorf("origine admise : %d %v", r.code, r.header)
	}
	if r := do(t, k, "GET", "/v1/health", "", "Origin", "https://evil.example"); r.code != 403 || kind(r) != "cors.origin_denied" {
		t.Errorf("origine refusée : %d %s", r.code, r.raw)
	}
	r = do(t, k, "OPTIONS", "/v1/notes", "", "Origin", "http://localhost:5173",
		"Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", "content-type, authorization")
	if r.code != 204 || r.header.Get("Access-Control-Max-Age") != "600" {
		t.Errorf("préflight : %d %v", r.code, r.header)
	}
	r = do(t, k, "OPTIONS", "/v1/notes", "", "Origin", "http://localhost:5173",
		"Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", "x-custom")
	if r.code != 403 {
		t.Errorf("préflight en-tête non admis : %d", r.code)
	}
}

func TestRateLimit(t *testing.T) {
	k := boot(t, "local", nil, nil)
	for i := range 3 {
		if r := do(t, k, "GET", "/v1/health", ""); r.code != 200 {
			t.Fatalf("requête %d : %d", i, r.code)
		}
	}
	r := do(t, k, "GET", "/v1/health", "")
	if r.code != 429 || kind(r) != "rate.exceeded" || r.header.Get("Retry-After") == "" {
		t.Fatalf("quota : %d %v", r.code, r.header)
	}
	if !strings.Contains(r.header.Get("RateLimit-Policy"), "q=3;w=60") {
		t.Errorf("RateLimit-Policy %q", r.header.Get("RateLimit-Policy"))
	}
}

func TestAuthFailsClosed(t *testing.T) {
	k := boot(t, "local", nil, nil)
	if r := do(t, k, "GET", "/v1/notes/"+noteID, ""); r.code != 401 || kind(r) != "auth.missing" {
		t.Errorf("sans jeton : %d %s", r.code, r.raw)
	}
	if r := do(t, k, "GET", "/v1/notes/"+noteID, "", "Authorization", "Bearer ok"); r.code != 401 || kind(r) != "auth.invalid" {
		t.Errorf("aucun authentificateur branché : %d %s", r.code, r.raw)
	}

	withScope := boot(t, "local", nil, func(k *kernel.Kernel) { k.UseAuthenticator(fakeAuth{scopes: []string{"notes:read"}}) })
	if r := do(t, withScope, "GET", "/v1/notes/"+noteID, "", "Authorization", "Bearer ok"); r.code != 200 {
		t.Errorf("scope détenu : %d %s", r.code, r.raw)
	}
	if r := do(t, withScope, "GET", "/v1/notes/"+noteID, "", "Authorization", "Bearer forged"); r.code != 401 {
		t.Errorf("jeton refusé : %d", r.code)
	}
	noScope := boot(t, "local", nil, func(k *kernel.Kernel) { k.UseAuthenticator(fakeAuth{}) })
	if r := do(t, noScope, "GET", "/v1/notes/"+noteID, "", "Authorization", "Bearer ok"); r.code != 403 || kind(r) != "authz.scope_missing" {
		t.Errorf("scope manquant : %d %s", r.code, r.raw)
	}
}

func TestBody(t *testing.T) {
	k := boot(t, "local", nil, nil)
	ct := "Content-Type"
	cases := []struct {
		name, body, ctype string
		code              int
		kind              string
	}{
		{"valide", `{"title":"a"}`, "application/json", 201, ""},
		{"charset", `{"title":"a"}`, "application/json; charset=UTF-8", 201, ""},
		{"type", `{"title":"a"}`, "text/plain", 415, "request.media_type"},
		{"paramètre inconnu", `{"title":"a"}`, "application/json; boundary=x", 415, "request.media_type"},
		{"trop gros", `{"title":"` + strings.Repeat("a", 2000) + `"}`, "application/json", 413, "request.too_large"},
		{"duplicate key", `{"title":"a","title":"b"}`, "application/json", 400, "request.malformed"},
		{"mal formé", `{"title":`, "application/json", 400, "request.malformed"},
		{"affectation de masse", `{"title":"a","is_admin":true}`, "application/json", 422, "input.invalid"},
		{"requis", `{}`, "application/json", 422, "input.invalid"},
	}
	for _, c := range cases {
		r := do(t, k, "POST", "/v1/notes", c.body, ct, c.ctype)
		if r.code != c.code || kind(r) != c.kind {
			t.Errorf("%s : %d %s", c.name, r.code, r.raw)
		}
	}
	r := do(t, k, "POST", "/v1/notes", `{"title":"a","is_admin":true}`, ct, "application/json")
	fields := r.body["error"].(map[string]any)["fields"].([]any)
	if f := fields[0].(map[string]any); f["path"] != "/is_admin" || f["rule"] != "unknown_field" {
		t.Errorf("champs : %v", fields)
	}
	if r := do(t, k, "GET", "/v1/health", `{"x":1}`); r.code != 400 {
		t.Errorf("corps sur GET : %d", r.code)
	}
}

func TestQuery(t *testing.T) {
	k := boot(t, "local", nil, nil)
	if r := do(t, k, "GET", "/v1/notes?limit=20", ""); r.code != 200 || r.body["data"].(map[string]any)["count"] != 20.0 {
		t.Errorf("valide : %d %s", r.code, r.raw)
	}
	if r := do(t, k, "GET", "/v1/notes?limit=1&limit=2", ""); r.code != 400 || kind(r) != "request.param_repeated" {
		t.Errorf("répété : %d %s", r.code, r.raw)
	}
	if r := do(t, k, "GET", "/v1/notes?admin=1", ""); r.code != 422 {
		t.Errorf("inconnu : %d", r.code)
	}
	if r := do(t, k, "GET", "/v1/health?x=1", ""); r.code != 422 {
		t.Errorf("route sans schéma de requête : %d", r.code)
	}
}

func TestOutputContractAndFaults(t *testing.T) {
	leak := func(env string) *kernel.Kernel {
		k, err := kernel.Boot(kernel.Options{Root: fixture.Write(t, nil), Env: env,
			Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		k.Handle("system.health", func(*kernel.Call) (any, error) {
			return map[string]string{"status": "up", "password_hash": "$argon2id$secret"}, nil
		})
		k.Handle("notes.create", func(*kernel.Call) (any, error) { panic("boom") })
		k.Handle("notes.list", func(*kernel.Call) (any, error) { return nil, io.ErrUnexpectedEOF })
		k.Handle("notes.show", func(*kernel.Call) (any, error) { return nil, nil })
		return k
	}

	prod := leak("prod")
	r := do(t, prod, "GET", "/v1/health", "")
	if r.code != 500 || strings.Contains(r.raw, "argon2id") || strings.Contains(r.raw, "password") {
		t.Fatalf("fuite par la sortie : %d %s", r.code, r.raw)
	}
	if strings.Contains(r.raw, "debug") {
		t.Error("détail interne exposé en prod")
	}
	if r := do(t, prod, "POST", "/v1/notes", `{"title":"a"}`, "Content-Type", "application/json"); r.code != 500 || strings.Contains(r.raw, "boom") {
		t.Errorf("panique : %d %s", r.code, r.raw)
	}
	if r := do(t, prod, "GET", "/v1/notes", ""); r.code != 500 || strings.Contains(r.raw, "EOF") {
		t.Errorf("erreur brute : %d %s", r.code, r.raw)
	}

	local := leak("local")
	if r := do(t, local, "GET", "/v1/notes", ""); !strings.Contains(r.raw, "debug") {
		t.Errorf("debug attendu en local : %s", r.raw)
	}
}

func TestRegistrationChecks(t *testing.T) {
	k, err := kernel.Boot(kernel.Options{Root: fixture.Write(t, nil), Env: "local",
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	k.Handle("system.health", func(*kernel.Call) (any, error) { return nil, nil })
	k.Handle("system.health", func(*kernel.Call) (any, error) { return nil, nil })
	k.Handle("ghost.route", func(*kernel.Call) (any, error) { return nil, nil })
	err = k.Check()
	for _, want := range []string{"registered twice", "ghost.route", "notes.create"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("attendu %q dans %v", want, err)
		}
	}
	if err := k.Serve(context.Background()); err == nil {
		t.Error("Serve démarre malgré des handlers manquants")
	}
}

func TestIdempotentRefused(t *testing.T) {
	routes := fixture.Base["contract/routes.toml"] + "\n[[route]]\nid = \"pay.create\"\nmethod = \"POST\"\npath = \"/v1/pay\"\naccess = \"session\"\nidempotent = true\ninput = \"schemas/note.in.json\"\noutput = \"schemas/note.out.json\"\n"
	_, err := kernel.Boot(kernel.Options{Root: fixture.Write(t, map[string]string{"contract/routes.toml": routes}), Env: "local"})
	if err == nil || !strings.Contains(err.Error(), "idempotent") {
		t.Errorf("attendu un refus : %v", err)
	}
}

func TestLogRedaction(t *testing.T) {
	var buf bytes.Buffer
	log := kernel.NewLogger(&buf, "info")
	log.Info("x", "password", "hunter2", "authorization", "Bearer abc", slog.Group("req", "refresh_token", "rt-1"), "route", "a.b")
	s := buf.String()
	for _, secret := range []string{"hunter2", "Bearer abc", "rt-1"} {
		if strings.Contains(s, secret) {
			t.Errorf("secret journalisé : %s", s)
		}
	}
	if !strings.Contains(s, "a.b") {
		t.Error("valeur non sensible masquée")
	}
}

func TestClientIP(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	mk := func(remote, xff string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	cases := []struct{ remote, xff, want string }{
		{"203.0.113.7:1", "1.2.3.4", "203.0.113.7"},             // untrusted peer: XFF ignored
		{"10.0.0.1:1", "198.51.100.9", "198.51.100.9"},          // via proxy de confiance
		{"10.0.0.1:1", "6.6.6.6, 198.51.100.9", "198.51.100.9"}, // spoofed left entries ignored
		{"10.0.0.1:1", "198.51.100.9, 10.0.0.2", "198.51.100.9"},
		{"10.0.0.1:1", "garbage", "10.0.0.1"},
	}
	for _, c := range cases {
		if got := kernel.ClientAddr(mk(c.remote, c.xff), proxies).String(); got != c.want {
			t.Errorf("%s / %q : %s, attendu %s", c.remote, c.xff, got, c.want)
		}
	}
}

var lastHasSession bool

func TestRequestCarriesDataSession(t *testing.T) {
	k := boot(t, "test", nil, nil)
	if r := do(t, k, "GET", "/v1/health", ""); r.code != 200 || !lastHasSession {
		t.Errorf("code %d, session %v", r.code, lastHasSession)
	}
}

func TestPaginate(t *testing.T) {
	page := func(next string, limit int) *kernel.Kernel {
		k, err := kernel.Boot(kernel.Options{Root: fixture.Write(t, nil), Env: "prod",
			Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		k.Handle("system.health", func(*kernel.Call) (any, error) { return map[string]string{"status": "up"}, nil })
		k.Handle("notes.create", func(*kernel.Call) (any, error) { return nil, nil })
		k.Handle("notes.list", func(c *kernel.Call) (any, error) {
			c.Paginate(next, limit)
			return map[string]int64{"count": 1}, nil
		})
		k.Handle("notes.show", func(*kernel.Call) (any, error) { return nil, nil })
		return k
	}
	r := do(t, page("eyJtIjoicCJ9.c2ln", 20), "GET", "/v1/notes", "")
	m, _ := r.body["meta"].(map[string]any)
	pg, _ := m["page"].(map[string]any)
	if r.code != 200 || pg["next"] != "eyJtIjoicCJ9.c2ln" || pg["limit"] != float64(20) {
		t.Fatalf("page: %d %s", r.code, r.raw)
	}
	r = do(t, page("", 50), "GET", "/v1/notes", "")
	if !strings.Contains(r.raw, `"page":{"limit":50}`) {
		t.Fatalf("last page: %s", r.raw)
	}
	for _, bad := range []struct {
		next  string
		limit int
	}{{"a", 0}, {"a", 101}, {"a b", 10}, {strings.Repeat("a", 513), 10}} {
		if r := do(t, page(bad.next, bad.limit), "GET", "/v1/notes", ""); r.code != 500 {
			t.Errorf("%q %d accepted: %d", bad.next, bad.limit, r.code)
		}
	}
	r = do(t, boot(t, "prod", nil, nil), "GET", "/v1/notes", "")
	if strings.Contains(r.raw, `"page"`) {
		t.Errorf("page without Paginate: %s", r.raw)
	}
}
