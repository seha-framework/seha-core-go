package kernel_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/internal/fixture"
	"github.com/seha-framework/seha-core-go/kernel"
)

var pageRoutes = `
[[route]]
id = "home.show"
method = "GET"
path = "/"
access = "public"
public_reason = "The home page is public."
output = "schemas/home.out.json"
view = "home"

[[route]]
id = "notes.new"
method = "GET"
path = "/notes/new"
access = "public"
public_reason = "The note form is public."
output = "schemas/empty.out.json"
view = "notes/new"

[[route]]
id = "notes.add"
method = "POST"
path = "/notes"
access = "public"
public_reason = "Anyone may leave a note."
input = "schemas/note.in.json"
output = "schemas/created.out.json"
view = "notes/new"
redirect = "/notes/{id}"
`

func pageFiles(extra map[string]string) map[string]string {
	files := map[string]string{
		"seha.toml":                         "[project]\nname = \"demo\"\n[ui]\nkind = \"matcho\"\n",
		"contract/routes.toml":              fixture.Base["contract/routes.toml"] + pageRoutes,
		"contract/schemas/home.out.json":    `{"type":"object","additionalProperties":false,"properties":{"title":{"type":"string","maxLength":40}}}`,
		"contract/schemas/empty.out.json":   `{"type":"object","additionalProperties":false}`,
		"contract/schemas/created.out.json": `{"type":"object","additionalProperties":false,"properties":{"id":{"type":"string","format":"uuid"}}}`,
		"app/views/layouts/main.matcho":     "<!doctype html>\n<title><zone name=\"title\">Demo</zone></title>\n<zone>\n",
		"app/views/home.matcho":             "<use layout=\"main\">\n<fill zone=\"title\">{ title }</fill>\n<h1>{ title }</h1>\n",
		"app/views/notes/new.matcho": "<form method=\"post\" action=\"/notes\">\n<input name=\"title\" value=\"{ form.values.title }\">\n" +
			"<if form.errors.title><p class=\"error\">{ form.messages.title }</p></if>\n</form>\n",
		"app/views/errors/404.matcho": "<p>{ status }: { message }</p>\n",
		"public/site.css":             "p{color:#111}\n",
		"public/.env":                 "SECRET=1\n",
	}
	for k, v := range extra {
		files[k] = v
	}
	return files
}

func bootPages(t *testing.T, extra map[string]string) *kernel.Kernel {
	t.Helper()
	k, err := kernel.Boot(kernel.Options{Root: fixture.Write(t, pageFiles(extra)), Env: "test",
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ok := func(c *kernel.Call) (any, error) { return map[string]any{}, nil }
	k.Handle("system.health", ok)
	k.Handle("notes.create", ok)
	k.Handle("notes.list", ok)
	k.Handle("notes.show", ok)
	k.Handle("home.show", func(c *kernel.Call) (any, error) { return map[string]string{"title": "Bonjour <toi>"}, nil })
	k.Handle("notes.new", ok)
	k.Handle("notes.add", func(c *kernel.Call) (any, error) { return map[string]string{"id": noteID}, nil })
	k.UsePageKey([]byte("0123456789abcdef0123456789abcdef"))
	if err := k.Check(); err != nil {
		t.Fatal(err)
	}
	return k
}

func send(h http.Handler, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.7:5000"
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

var tokenRe = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

func TestPagesRender(t *testing.T) {
	k := bootPages(t, nil)
	w := send(k, "GET", "/", "")
	if w.Code != 200 || w.Body.String() != "<!doctype html>\n<title>Bonjour &lt;toi&gt;</title>\n<h1>Bonjour &lt;toi&gt;</h1>\n" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Content-Security-Policy") != kernel.PageCSP {
		t.Fatal(w.Header())
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("a page without a form sets no cookie")
	}
	w = send(k, "GET", "/missing", "")
	if w.Code != 404 || w.Body.String() != "<p>404: Resource not found.</p>\n" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	w = send(k, "DELETE", "/notes", "")
	if w.Code != 405 || !strings.Contains(w.Body.String(), "<h1>405</h1>") || w.Header().Get("Allow") != "POST" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if w := send(k, "GET", "/v1/missing", ""); w.Code != 404 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("API errors stay JSON: %d", w.Code)
	}
}

func TestPageForm(t *testing.T) {
	k := bootPages(t, nil)
	w := send(k, "GET", "/notes/new", "")
	cookies := w.Result().Cookies()
	m := tokenRe.FindStringSubmatch(w.Body.String())
	if w.Code != 200 || len(cookies) != 1 || cookies[0].Name != kernel.PreSessionCookie || m == nil {
		t.Fatalf("%d %q %v", w.Code, w.Body.String(), cookies)
	}
	if ck := cookies[0]; !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode {
		t.Fatalf("%+v", ck)
	}
	cookie, token := kernel.PreSessionCookie+"="+cookies[0].Value, m[1]
	post := func(form url.Values, headers ...string) *httptest.ResponseRecorder {
		h := append([]string{"Content-Type", "application/x-www-form-urlencoded", "Origin", "http://example.com", "Cookie", cookie}, headers...)
		return send(k, "POST", "/notes", form.Encode(), h...)
	}
	w = post(url.Values{"_csrf": {token}, "title": {"hello"}})
	if w.Code != 303 || w.Header().Get("Location") != "/notes/"+noteID {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	w = post(url.Values{"_csrf": {token}, "title": {""}})
	if w.Code != 422 || !strings.Contains(w.Body.String(), `<p class="error">This value is too short.</p>`) {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	w = post(url.Values{"_csrf": {token}, "title": {strings.Repeat("<", 41)}})
	if w.Code != 422 || !strings.Contains(w.Body.String(), `value="`+strings.Repeat("&lt;", 41)+`"`) {
		t.Fatalf("submitted values are shown again, escaped: %q", w.Body.String())
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"no token":     post(url.Values{"title": {"x"}}),
		"bad token":    post(url.Values{"_csrf": {token[:len(token)-2] + "AA"}, "title": {"x"}}),
		"other origin": post(url.Values{"_csrf": {token}, "title": {"x"}}, "Origin", "http://evil.example"),
		"cross site":   post(url.Values{"_csrf": {token}, "title": {"x"}}, "Sec-Fetch-Site", "cross-site"),
	} {
		if w.Code != 403 || !strings.Contains(w.Body.String(), "<h1>403</h1>") {
			t.Errorf("%s: %d %q", name, w.Code, w.Body.String())
		}
	}
	other := send(k, "POST", "/notes", url.Values{"_csrf": {token}, "title": {"x"}}.Encode(),
		"Content-Type", "application/x-www-form-urlencoded", "Origin", "http://example.com", "Cookie", kernel.PreSessionCookie+"="+strings.Repeat("A", 43))
	if other.Code != 403 {
		t.Fatalf("token bound to another cookie: %d", other.Code)
	}
	if w := post(url.Values{"_csrf": {token}, "title": {"x"}}, "Content-Type", "text/plain"); w.Code != 415 {
		t.Fatalf("%d", w.Code)
	}
}

func TestAssets(t *testing.T) {
	k := bootPages(t, nil)
	w := send(k, "GET", "/assets/site.css", "")
	if w.Code != 200 || w.Body.String() != "p{color:#111}\n" || w.Header().Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatalf("%d %q %v", w.Code, w.Body.String(), w.Header())
	}
	for _, p := range []string{"/assets/.env", "/assets/missing.css", "/assets/../seha.toml", "/assets/%2e%2e/seha.toml", "/assets/", "/assets/site.exe"} {
		if w := send(k, "GET", p, ""); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := send(k, "POST", "/assets/site.css", ""); w.Code != 405 {
		t.Fatalf("%d", w.Code)
	}
}

func TestPagesRefusedAtBoot(t *testing.T) {
	for name, extra := range map[string]map[string]string{
		"ui kind":       {"seha.toml": "[project]\nname = \"demo\"\n[ui]\nkind = \"vue\"\n"},
		"missing view":  {"app/views/home.matcho": ""},
		"unknown field": {"app/views/home.matcho": "{ titel }\n"},
		"api prefix":    {"contract/routes.toml": fixture.Base["contract/routes.toml"] + strings.Replace(pageRoutes, `path = "/notes/new"`, `path = "/v1/new"`, 1)},
	} {
		_, err := kernel.Boot(kernel.Options{Root: fixture.Write(t, pageFiles(extra)), Env: "test",
			Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
		if err == nil {
			t.Errorf("%s: booted", name)
		}
	}
	k, err := kernel.Boot(kernel.Options{Root: fixture.Write(t, pageFiles(nil)), Env: "test",
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ok := func(c *kernel.Call) (any, error) { return map[string]any{}, nil }
	for _, id := range []string{"system.health", "notes.create", "notes.list", "notes.show", "home.show", "notes.new", "notes.add"} {
		k.Handle(id, ok)
	}
	if err := k.Check(); err == nil || !strings.Contains(err.Error(), "signing key") {
		t.Fatalf("forms without a key: %v", err)
	}
	k, err = kernel.Boot(kernel.Options{Root: fixture.Write(t, pageFiles(map[string]string{"contract/routes.toml": fixture.Base["contract/routes.toml"] + sessionRoutes, "contract/schemas/login.in.json": loginSchema, "app/views/login.matcho": "x\n", "app/views/me.matcho": "x\n"})), Env: "test",
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"system.health", "notes.create", "notes.list", "notes.show", "home.show", "notes.new", "notes.add", "login.form", "login.submit", "logout.submit", "me.show"} {
		k.Handle(id, ok)
	}
	k.UsePageKey([]byte("0123456789abcdef0123456789abcdef"))
	if err := k.Check(); err == nil || !strings.Contains(err.Error(), "page sessions") {
		t.Fatalf("session pages without sessions: %v", err)
	}
}

var sessionRoutes = pageRoutes + `
[[route]]
id = "login.form"
method = "GET"
path = "/login"
access = "public"
public_reason = "Sign-in form."
output = "schemas/empty.out.json"
view = "login"

[[route]]
id = "login.submit"
method = "POST"
path = "/login"
access = "public"
public_reason = "Sign-in form."
input = "schemas/login.in.json"
output = "schemas/empty.out.json"
view = "login"
redirect = "/me"

[[route]]
id = "logout.submit"
method = "POST"
path = "/logout"
access = "session"
input = "schemas/empty.out.json"
output = "schemas/empty.out.json"
view = "me"
redirect = "/"

[[route]]
id = "me.show"
method = "GET"
path = "/me"
access = "scope"
scopes = ["notes:read"]
output = "schemas/empty.out.json"
view = "me"
`

var loginSchema = `{"type":"object","additionalProperties":false,"required":["email","password"],"properties":{"email":{"type":"string","maxLength":100},"password":{"type":"string","maxLength":100,"x-seha-secret":true}}}`

type fakePages struct{ open map[string]string }

func (f *fakePages) Verify(_ context.Context, _ netip.Addr, email, pass string) (string, error) {
	if email == "ada@example.com" && pass == "correct horse" {
		return "u1", nil
	}
	return "", kernel.Fail("auth.invalid", "")
}

func (f *fakePages) Open(_ context.Context, sub string) (string, error) {
	v := strings.Repeat(string(rune('A'+len(f.open))), 43)
	f.open[v] = sub
	return v, nil
}

func (f *fakePages) Lookup(_ context.Context, v string) (*kernel.Principal, error) {
	if sub, ok := f.open[v]; ok {
		return &kernel.Principal{Subject: sub, Scopes: []string{"notes:read"}}, nil
	}
	return nil, nil
}

func (f *fakePages) Close(_ context.Context, v string) error { delete(f.open, v); return nil }

func TestPageSessions(t *testing.T) {
	k, err := kernel.Boot(kernel.Options{Root: fixture.Write(t, pageFiles(map[string]string{
		"contract/routes.toml":           fixture.Base["contract/routes.toml"] + sessionRoutes,
		"contract/schemas/login.in.json": loginSchema,
		"app/views/login.matcho":         "<form method=\"post\" action=\"/login\"><input name=\"email\" value=\"{ form.values.email }\"><if form.errors.password>{ form.messages.password }</if></form>\n",
		"app/views/me.matcho":            "<p>{ user.id }</p><form method=\"post\" action=\"/logout\"></form>\n",
		"app/views/errors/401.matcho":    "<p>{ status }</p>\n",
	})), Env: "test", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ok := func(c *kernel.Call) (any, error) { return map[string]any{}, nil }
	for _, id := range []string{"system.health", "notes.create", "notes.list", "notes.show", "home.show", "notes.new", "notes.add", "login.form", "me.show"} {
		k.Handle(id, ok)
	}
	k.Handle("login.submit", func(c *kernel.Call) (any, error) {
		in := c.Input().(map[string]any)
		return map[string]any{}, c.SignIn(in["email"].(string), in["password"].(string))
	})
	k.Handle("logout.submit", func(c *kernel.Call) (any, error) { return map[string]any{}, c.SignOut() })
	pages := &fakePages{open: map[string]string{}}
	k.UsePageKey([]byte("0123456789abcdef0123456789abcdef"))
	k.UsePageSessions(pages)
	if err := k.Check(); err != nil {
		t.Fatal(err)
	}
	if w := send(k, "GET", "/me", ""); w.Code != 401 || w.Body.String() != "<p>401</p>\n" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	w := send(k, "GET", "/login", "")
	pre := kernel.PreSessionCookie + "=" + w.Result().Cookies()[0].Value
	token := tokenRe.FindStringSubmatch(w.Body.String())[1]
	form := "application/x-www-form-urlencoded"
	w = send(k, "POST", "/login", url.Values{"_csrf": {token}, "email": {"ada@example.com"}, "password": {"wrong"}}.Encode(),
		"Content-Type", form, "Origin", "http://example.com", "Cookie", pre)
	if w.Code != 422 || !strings.Contains(w.Body.String(), `value="ada@example.com"`) || !strings.Contains(w.Body.String(), "Invalid email or password.") {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	w = send(k, "POST", "/login", url.Values{"_csrf": {token}, "email": {"ada@example.com"}, "password": {"correct horse"}}.Encode(),
		"Content-Type", form, "Origin", "http://example.com", "Cookie", pre)
	cks := w.Result().Cookies()
	if w.Code != 303 || w.Header().Get("Location") != "/me" || len(cks) != 1 || cks[0].Name != kernel.PageCookie || !cks[0].HttpOnly || !cks[0].Secure {
		t.Fatalf("%d %v", w.Code, cks)
	}
	sess := kernel.PageCookie + "=" + cks[0].Value
	if w := send(k, "GET", "/v1/notes/0b9f5a7e-8a3c-4d2b-9c1e-2f4a6b8c0d1e", "", "Cookie", sess); w.Code != 401 {
		t.Fatalf("the page cookie opens the API: %d", w.Code)
	}
	w = send(k, "GET", "/me", "", "Cookie", sess)
	m := tokenRe.FindStringSubmatch(w.Body.String())
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "<p>u1</p>") || m == nil {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if w := send(k, "POST", "/logout", url.Values{"_csrf": {token}}.Encode(), "Content-Type", form, "Origin", "http://example.com", "Cookie", sess+"; "+pre); w.Code != 403 {
		t.Fatalf("a pre-session token signs a session form: %d", w.Code)
	}
	w = send(k, "POST", "/logout", url.Values{"_csrf": {m[1]}}.Encode(), "Content-Type", form, "Origin", "http://example.com", "Cookie", sess)
	if w.Code != 303 || len(pages.open) != 0 || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatalf("%d %v", w.Code, pages.open)
	}
	if w := send(k, "GET", "/me", "", "Cookie", sess); w.Code != 401 {
		t.Fatalf("closed session still open: %d", w.Code)
	}
}
