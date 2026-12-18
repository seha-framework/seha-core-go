package kernel

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/matcho"
	"github.com/seha-framework/seha-core-go/schema"
)

// PreSessionCookie binds the CSRF token of page forms; it carries no right.
const PreSessionCookie = "__Host-seha_pre"

// PageCookie carries a signed-in page session.
const PageCookie = "__Host-seha_page"

// PageCSP is the Content-Security-Policy of HTML pages.
const PageCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
	"connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

const csrfField = "_csrf"

var b64 = base64.RawURLEncoding

// UsePageSessions attaches the store of signed-in page sessions.
func (k *Kernel) UsePageSessions(p PageSessions) { k.pages = p }

type pageState struct {
	k     *Kernel
	value string // cookie of the current session, if any
}

// SignIn checks the credentials and opens a page session, closing the one the
// request carried. Bad credentials come back as a form error on the field
// "password". Page routes only.
func (c *Call) SignIn(email, password string) error {
	if c.page == nil || c.page.k.pages == nil {
		return errors.New("SignIn is only available on page routes with page sessions")
	}
	ps := c.page.k.pages
	sub, err := ps.Verify(c.ctx, c.ClientIP, email, password)
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Kind == "auth.invalid" {
			return &Error{Kind: "input.invalid", Fields: []schema.FieldError{{Path: "/password", Rule: "credentials"}}}
		}
		return err
	}
	if c.page.value != "" {
		if err := ps.Close(c.ctx, c.page.value); err != nil {
			return err
		}
	}
	value, err := ps.Open(c.ctx, sub)
	if err != nil {
		return err
	}
	c.page.value = value
	c.SetCookie(&http.Cookie{Name: PageCookie, Value: value, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	return nil
}

// SignOut closes the page session of the request, if any.
func (c *Call) SignOut() error {
	if c.page == nil || c.page.k.pages == nil {
		return errors.New("SignOut is only available on page routes with page sessions")
	}
	if c.page.value != "" {
		if err := c.page.k.pages.Close(c.ctx, c.page.value); err != nil {
			return err
		}
		c.page.value = ""
	}
	c.SetCookie(&http.Cookie{Name: PageCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	return nil
}

// pageSession returns the signed-in principal and its cookie, if any.
func (k *Kernel) pageSession(r *http.Request) (*Principal, string, error) {
	ck, err := r.Cookie(PageCookie)
	if err != nil || k.pages == nil {
		return nil, "", nil
	}
	p, err := k.pages.Lookup(r.Context(), ck.Value)
	if err != nil || p == nil {
		return nil, "", err
	}
	return p, ck.Value, nil
}

// UsePageKey sets the key that signs the CSRF tokens of page forms.
func (k *Kernel) UsePageKey(key []byte) { k.pageKey = key }

// setupPages loads app/views when the contract declares pages, and checks
// every view against the schemas of the routes that use it.
func (k *Kernel) setupPages() error {
	pages := false
	for _, r := range k.contract.Routes {
		if r.IsPage() {
			pages = true
			if r.Path == "/" {
				k.rootPage = true
			}
		}
	}
	if !pages {
		return nil
	}
	if k.uiKind != "matcho" {
		return i18n.Errorf("the contract declares pages: set [ui] kind = \"matcho\" in seha.toml (now %q)", k.uiKind)
	}
	set, err := matcho.LoadProject(k.root, k.contract)
	if err != nil {
		return err
	}
	k.views = set
	return nil
}

func (k *Kernel) checkPages() error {
	if k.views == nil {
		return nil
	}
	for _, r := range k.contract.Routes {
		if r.IsPage() && r.Method == http.MethodPost && len(k.pageKey) < 32 {
			return i18n.Errorf("route %s: page forms need a signing key (register the auth service)", r.ID)
		}
		if r.IsPage() && r.Access != contract.AccessPublic && k.pages == nil {
			return i18n.Errorf("route %s: pages with access %q need page sessions (register the auth service)", r.ID, r.Access)
		}
	}
	return nil
}

func (k *Kernel) pageMAC(nonce []byte, pre string) []byte {
	sum := sha256.Sum256([]byte(pre))
	m := hmac.New(sha256.New, k.pageKey)
	m.Write(nonce)
	m.Write(sum[:])
	return m.Sum(nil)
}

func randomToken(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("seha: random source unavailable")
	}
	return b
}

// sameSite: a page form must come from the site itself.
func sameSite(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "same-origin"
}

// checkPageCSRF: the token is bound to the session cookie when the visitor is
// signed in, otherwise to the pre-session cookie.
func (k *Kernel) checkPageCSRF(r *http.Request, token, bind string) bool {
	if len(k.pageKey) == 0 {
		return false
	}
	if bind == "" {
		ck, err := r.Cookie(PreSessionCookie)
		if err != nil {
			return false
		}
		bind = ck.Value
	}
	raw, err := b64.DecodeString(token)
	if err != nil || len(raw) != 16+sha256.Size {
		return false
	}
	return hmac.Equal(raw[16:], k.pageMAC(raw[:16], bind))
}

// renderPage writes a page; a page with a post form gets a pre-session
// cookie when it has none, and the token bound to it.
func (k *Kernel) renderPage(w http.ResponseWriter, r *http.Request, status int, view string, data map[string]any, user *Principal, bind string) error {
	if data == nil {
		data = map[string]any{}
	}
	data["user"] = nil
	if user != nil {
		scopes := make([]any, len(user.Scopes))
		for i, s := range user.Scopes {
			scopes[i] = s
		}
		data["user"] = map[string]any{"id": user.Subject, "scopes": scopes}
	}
	token := ""
	if k.views.Forms(view) && len(k.pageKey) > 0 {
		pre := bind
		if ck, err := r.Cookie(PreSessionCookie); pre == "" && err == nil && len(ck.Value) == 43 {
			pre = ck.Value
		} else if pre == "" {
			pre = b64.EncodeToString(randomToken(32))
			http.SetCookie(w, &http.Cookie{Name: PreSessionCookie, Value: pre, Path: "/",
				HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		}
		nonce := randomToken(16)
		token = b64.EncodeToString(append(nonce, k.pageMAC(nonce, pre)...))
	}
	body, err := k.views.Render(view, data, token)
	if err != nil {
		return err
	}
	writeHTML(w, status, body)
	return nil
}

func writeHTML(w http.ResponseWriter, status int, body []byte) {
	h := w.Header()
	h.Set("Content-Security-Policy", PageCSP)
	// no-referrer would make browsers send "Origin: null" on form posts.
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// failPage answers an error with an HTML page: app/views/errors/<code>.matcho
// when present, otherwise a plain built-in page.
func (k *Kernel) failPage(w http.ResponseWriter, r *http.Request, trace string, err error) {
	var e *Error
	if !errors.As(err, &e) {
		e = Fail("system.fault", "").Wrap(err)
	}
	en, ok := lookup(e.Kind)
	if !ok {
		e, en = Fail("system.fault", "").Wrap(e), catalog["system.fault"]
	}
	msg := e.Message
	if msg == "" || en.Status >= 500 {
		msg = en.Message
	}
	msg = i18n.T(msg)
	if en.Status >= 500 {
		k.log.Error("server error", "trace", trace, "cause", fmt.Sprint(e.Err))
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, ceilSeconds(e.RetryAfter))))
	}
	view := "errors/" + strconv.Itoa(en.Status)
	if k.views != nil && k.views.Has(view) {
		data := map[string]any{"status": en.Status, "message": msg}
		if rerr := k.renderPage(w, r, en.Status, view, data, nil, ""); rerr == nil {
			return
		} else {
			k.log.Error("error page failed", "trace", trace, "view", view, "error", rerr.Error())
		}
	}
	code := strconv.Itoa(en.Status)
	body := "<!doctype html>\n<html lang=\"" + i18n.Locale() + "\">\n<head><meta charset=\"utf-8\"><title>" + code +
		"</title></head>\n<body>\n<h1>" + code + "</h1>\n<p>" + html.EscapeString(msg) + "</p>\n</body>\n</html>\n"
	writeHTML(w, en.Status, []byte(body))
}

// ruleMessages explain a broken schema rule to the person filling a form.
var ruleMessages = map[string]string{
	"required":      "This field is required.",
	"type":          "This value has the wrong type.",
	"enum":          "This value is not one of the allowed choices.",
	"minLength":     "This value is too short.",
	"maxLength":     "This value is too long.",
	"pattern":       "This value has an invalid format.",
	"format":        "This value has an invalid format.",
	"minimum":       "This value is too small.",
	"maximum":       "This value is too large.",
	"range":         "This value is too large.",
	"minItems":      "Too few values.",
	"maxItems":      "Too many values.",
	"control_char":  "This value contains forbidden characters.",
	"unknown_field": "This field is not expected.",
	"credentials":   "Invalid email or password.",
}

// servePage runs a page route: session, quotas, query, form, handler, output, view.
func (k *Kernel) servePage(w http.ResponseWriter, r *http.Request, route *contract.Route, params map[string]string, trace string, ip netip.Addr) {
	fail := func(err error) { k.failPage(w, r, trace, err) }
	if e := k.quota(w, "global", ip.String(), k.cfg.Rate.Global); e != nil {
		fail(e)
		return
	}
	user, bind, err := k.pageSession(r)
	if err != nil {
		fail(Fail("system.unavailable", "").Wrap(err))
		return
	}
	if route.Access != contract.AccessPublic {
		if user == nil {
			fail(Fail("auth.missing", ""))
			return
		}
		if e := k.quota(w, "authenticated", "u:"+user.Subject, k.cfg.Rate.Authenticated); e != nil {
			fail(e)
			return
		}
		for _, sc := range route.Scopes {
			if !user.HasScope(sc) {
				fail(Fail("authz.scope_missing", ""))
				return
			}
		}
	}
	if rate, ok := k.routeRate(route); ok {
		key := ip.String()
		if rate.Scope == "user" && user != nil {
			key = "u:" + user.Subject
		}
		if e := k.quota(w, route.ID, key, rate); e != nil {
			fail(e)
			return
		}
	}
	query, ferrs, err := schema.CoerceQuery(route.Query, r.URL.Query())
	if errors.Is(err, schema.ErrParamRepeated) {
		fail(Fail("request.param_repeated", ""))
		return
	}
	if ferrs != nil {
		fail(&Error{Kind: "input.invalid", Fields: ferrs})
		return
	}
	reshow := func(vals url.Values, ferrs []schema.FieldError) {
		data := map[string]any{"form": formData(route, vals, ferrs)}
		if err := k.renderPage(w, r, http.StatusUnprocessableEntity, route.View, data, user, bind); err != nil {
			fail(Fail("system.fault", "").Wrap(err))
		}
	}
	var input any
	var vals url.Values
	if route.Method == http.MethodPost {
		var e *Error
		input, vals, ferrs, e = k.readForm(w, r, route, bind)
		if e != nil {
			fail(e)
			return
		}
		if ferrs != nil {
			reshow(vals, ferrs)
			return
		}
	} else if r.ContentLength > 0 {
		fail(Fail("request.malformed", "This route accepts no body."))
		return
	}
	call := &Call{
		ctx: r.Context(), Route: route, Trace: trace, Params: params,
		Query: query, input: input, ClientIP: ip, Principal: user, req: r,
		page: &pageState{k: k, value: bind},
	}
	data, herr := k.handlers[route.Handler](call)
	if herr != nil {
		var e *Error
		if route.Method == http.MethodPost && errors.As(herr, &e) && e.Kind == "input.invalid" && len(e.Fields) > 0 {
			reshow(vals, e.Fields)
			return
		}
		fail(herr)
		return
	}
	out, oerr := k.checkOutput(route, data)
	if oerr != nil {
		k.log.Error("output contract violated", "trace", trace, "route", route.ID, "error", oerr.Error())
		fail(Fail("system.fault", "").Wrap(oerr))
		return
	}
	for _, ck := range call.cookies {
		http.SetCookie(w, ck)
	}
	m, _ := out.(map[string]any)
	if route.Method == http.MethodPost {
		loc, err := redirectTo(route, params, m)
		if err != nil {
			fail(Fail("system.fault", "").Wrap(err))
			return
		}
		w.Header().Set("Location", loc)
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	if err := k.renderPage(w, r, http.StatusOK, route.View, m, user, bind); err != nil {
		fail(Fail("system.fault", "").Wrap(err))
	}
}

// readForm reads and validates an urlencoded form. Field errors come back
// with the submitted values, for the view to show them again.
func (k *Kernel) readForm(w http.ResponseWriter, r *http.Request, route *contract.Route, bind string) (any, url.Values, []schema.FieldError, *Error) {
	if !sameSite(r) {
		return nil, nil, nil, Fail("csrf.invalid", "")
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/x-www-form-urlencoded" {
		return nil, nil, nil, Fail("request.media_type", "")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(k.cfg.Server.BodyLimit)))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, nil, nil, Fail("request.too_large", "")
		}
		return nil, nil, nil, Fail("request.malformed", "").Wrap(err)
	}
	vals, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, nil, nil, Fail("request.malformed", "").Wrap(err)
	}
	tok := vals[csrfField]
	if len(tok) != 1 || !k.checkPageCSRF(r, tok[0], bind) {
		return nil, nil, nil, Fail("csrf.invalid", "")
	}
	delete(vals, csrfField)
	for name, p := range route.Input.Properties {
		if _, sent := vals[name]; !sent && p.Has("boolean") && !p.Has("array") {
			vals[name] = []string{"false"}
		}
	}
	input, ferrs, err := schema.CoerceQuery(route.Input, vals)
	if errors.Is(err, schema.ErrParamRepeated) {
		return nil, nil, nil, Fail("request.param_repeated", "")
	}
	return input, vals, ferrs, nil
}

// formData builds form.values, form.errors and form.messages. Secret fields
// are never shown again.
func formData(route *contract.Route, vals url.Values, ferrs []schema.FieldError) map[string]any {
	values, errs, msgs := map[string]any{}, map[string]any{}, map[string]any{}
	for name, p := range route.Input.Properties {
		if v := vals[name]; len(v) > 0 && !p.Secret {
			values[name] = v[0]
		}
	}
	for _, f := range ferrs {
		name, _, _ := strings.Cut(strings.TrimPrefix(f.Path, "/"), "/")
		name = strings.NewReplacer("~1", "/", "~0", "~").Replace(name)
		if _, seen := errs[name]; seen || route.Input.Properties[name] == nil {
			continue
		}
		msg, ok := ruleMessages[f.Rule]
		if !ok {
			msg = "This value is invalid."
		}
		errs[name] = f.Rule
		msgs[name] = i18n.T(msg)
	}
	return map[string]any{"values": values, "errors": errs, "messages": msgs}
}

func redirectTo(route *contract.Route, params map[string]string, out map[string]any) (string, error) {
	loc := route.Redirect
	for _, name := range route.RedirectNames() {
		v, ok := params[name]
		if !ok {
			switch x := out[name].(type) {
			case string:
				v = x
			case json.Number:
				v = x.String()
			default:
				return "", fmt.Errorf("redirect: no value for {%s}", name)
			}
		}
		if v == "" {
			return "", fmt.Errorf("redirect: empty value for {%s}", name)
		}
		loc = strings.Replace(loc, "{"+name+"}", url.PathEscape(v), 1)
	}
	return loc, nil
}

var assetTypes = map[string]string{
	".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".svg": "image/svg+xml", ".ico": "image/x-icon", ".woff2": "font/woff2", ".txt": "text/plain; charset=utf-8",
}

// serveAsset serves public/ under /assets/: no hidden file, no link, no
// listing, closed list of types.
func (k *Kernel) serveAsset(w http.ResponseWriter, r *http.Request, trace string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		k.failPage(w, r, trace, Fail("request.method_denied", ""))
		return
	}
	notFound := func() { k.failPage(w, r, trace, Fail("resource.not_found", "")) }
	rel := strings.TrimPrefix(r.URL.Path, "/assets/")
	ctype, ok := assetTypes[strings.ToLower(path.Ext(rel))]
	if !ok || rel == "" || path.Clean(rel) != rel || strings.Contains(rel, "\\") {
		notFound()
		return
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			notFound()
			return
		}
	}
	root, err := os.OpenRoot(filepath.Join(k.root, "public"))
	if err != nil {
		notFound()
		return
	}
	defer root.Close()
	segs := strings.Split(rel, "/")
	for i := range segs {
		fi, err := root.Lstat(filepath.FromSlash(strings.Join(segs[:i+1], "/")))
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			notFound()
			return
		}
	}
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		notFound()
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		notFound()
		return
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "public, max-age=3600")
	if ctype == "image/svg+xml" {
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	}
	http.ServeContent(w, r, "", fi.ModTime(), f)
}
