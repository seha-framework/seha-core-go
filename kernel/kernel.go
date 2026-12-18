// Package kernel is the HTTP core of SEHA for Go.
//
// Fixed processing order:
//
//	security headers → routing → CORS → quotas → authentication → authorization
//	→ query parameters → body (size, type, strict JSON, schema) → handler
//	→ output checked against its schema → JSON envelope
package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/matcho"
	"github.com/seha-framework/seha-core-go/ratelimit"
	"github.com/seha-framework/seha-core-go/schema"
	"github.com/seha-framework/seha-core-go/unit"
	"github.com/seha-framework/seha-core-go/vault"
)

// Handler serves a call whose input is already validated.
type Handler func(*Call) (any, error)

// Options for Boot.
type Options struct {
	Root   string           // project root; default "."
	Env    string           // default: $SEHA_ENV
	Logger *slog.Logger     // default: JSON on standard output
	Now    func() time.Time // horloge (tests)
	// MaxRateKeys bounds the memory of the limiter; default 200 000.
	MaxRateKeys int
	// Unit is the unit this process runs as; default $SEHA_UNIT_NAME, then the gateway.
	Unit string
}

// Kernel ties together configuration, contract and handlers.
type Kernel struct {
	cfg      *config.Config
	contract *contract.Contract
	ops      map[string]Op
	handlers map[string]Handler
	regErrs  []error
	limiter  *ratelimit.Limiter
	log      *slog.Logger
	origins  map[string]bool
	auth     Authenticator
	csrf     CSRFGuard
	now      func() time.Time

	root      string
	project   string
	unitName  string
	isGateway bool
	unitToken []byte
	clients   map[string]*unit.Client

	uiKind   string
	views    *matcho.Set
	pageKey  []byte
	pages    PageSessions
	rootPage bool
}

// Boot loads and validates configuration and contract. Any error prevents start-up.
func Boot(o Options) (*Kernel, error) {
	if o.Root == "" {
		o.Root = "."
	}
	i18n.SetLocale(i18n.Project(o.Root))
	if o.Env == "" {
		o.Env = os.Getenv("SEHA_ENV")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MaxRateKeys == 0 {
		o.MaxRateKeys = 200_000
	}
	if _, err := vault.Apply(o.Root, o.Env == config.EnvLocal); err != nil {
		return nil, err
	}
	cfg, err := config.Load(o.Root, o.Env)
	if err != nil {
		return nil, err
	}
	if p := os.Getenv("SEHA_PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, i18n.Errorf("invalid SEHA_PORT=%q", p)
		}
		cfg.Server.Port = n
	}
	c, err := contract.Load(o.Root)
	if err != nil {
		return nil, err
	}
	for _, r := range c.Routes {
		if r.Idempotent {
			// This core does not store replayable responses: refuse rather than give
			// a false guarantee. Ships with the data layer.
			return nil, i18n.Errorf("route %s: idempotent = true is not supported by this core yet", r.ID)
		}
	}
	if o.Logger == nil {
		o.Logger = NewLogger(os.Stdout, cfg.Log.Level)
	}
	k := &Kernel{
		cfg: cfg, contract: c, handlers: map[string]Handler{},
		limiter: ratelimit.New(o.MaxRateKeys, o.Now),
		log:     o.Logger, origins: map[string]bool{}, now: o.Now,
	}
	for _, origin := range cfg.CORS.Origins {
		k.origins[config.Origin(origin)] = true
	}
	if o.Unit == "" {
		o.Unit = os.Getenv(UnitEnv)
	}
	k.root = o.Root
	if err := k.setupUnits(o.Root, o.Unit); err != nil {
		return nil, err
	}
	if k.isGateway {
		if err := k.setupPages(); err != nil {
			return nil, err
		}
	}
	return k, nil
}

// Config returns the resolved configuration.
func (k *Kernel) Config() *config.Config { return k.cfg }

// Contract returns the loaded contract.
func (k *Kernel) Contract() *contract.Contract { return k.contract }

// UseAuthenticator attaches token verification. Without it every non-public
// route answers 401 (fail closed).
func (k *Kernel) UseAuthenticator(a Authenticator) { k.auth = a }

// UseCSRFGuard attaches CSRF protection for requests that carry cookies.
func (k *Kernel) UseCSRFGuard(g CSRFGuard) { k.csrf = g }

// Handle binds a handler to an id declared in routes.toml.
func (k *Kernel) Handle(id string, h Handler) {
	declared := false
	for _, r := range k.contract.Routes {
		if r.Handler == id {
			declared = true
			break
		}
	}
	var owner *contract.Route
	for _, r := range k.contract.Routes {
		if r.Handler == id {
			owner = r
		}
	}
	switch {
	case declared && !k.owns(owner):
		// Go units share one binary: handlers of other units are ignored and the
		// gateway keeps its delegating handler.
	case !declared:
		k.regErrs = append(k.regErrs, i18n.Errorf("handler %q: no route declares it", id))
	case k.handlers[id] != nil:
		k.regErrs = append(k.regErrs, i18n.Errorf("handler %q registered twice", id))
	case h == nil:
		k.regErrs = append(k.regErrs, fmt.Errorf("handler %q nil", id))
	default:
		k.handlers[id] = h
	}
}

// Check verifies that every route has a handler and every handler a route.
func (k *Kernel) Check() error {
	errs := append([]error(nil), k.regErrs...)
	for _, r := range k.contract.Routes {
		if !k.owns(r) && !k.isGateway {
			continue
		}
		if k.handlers[r.Handler] == nil {
			errs = append(errs, i18n.Errorf("route %s: handler %q is not registered", r.ID, r.Handler))
		}
	}
	if err := k.checkPages(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Serve listens until ctx is cancelled, then shuts down cleanly.
func (k *Kernel) Serve(ctx context.Context) error {
	if err := k.Check(); err != nil {
		return err
	}
	if !k.isGateway {
		return k.serveUnit(ctx, k.root)
	}
	for _, c := range k.clients {
		defer c.Close()
	}
	if err := k.CheckUnits(ctx, 10*time.Second); err != nil {
		return err
	}
	for _, r := range k.contract.Routes {
		if r.Access == contract.AccessPublic {
			k.log.Info("public route", "route", r.ID, "reason", r.PublicReason)
		}
	}
	if k.auth == nil {
		k.log.Warn("no authenticator attached: every non-public route answers 401")
	}
	addr := net.JoinHostPort(k.cfg.Server.Host, strconv.Itoa(k.cfg.Server.Port))
	conns := &connSet{m: map[net.Conn]*atomic.Int32{}}
	srv := &http.Server{
		Addr:              addr,
		Handler:           conns.handler(k),
		ConnContext:       conns.add,
		ConnState:         conns.state,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       k.cfg.Server.ReadTimeout.D(),
		WriteTimeout:      k.cfg.Server.WriteTimeout.D(),
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(k.log.Handler(), slog.LevelWarn),
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	k.log.Info("server started", "address", "http://"+ln.Addr().String(), "env", k.cfg.Env,
		"routes", len(k.contract.Routes))

	sweep := time.NewTicker(time.Minute)
	defer sweep.Stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	for {
		select {
		case <-sweep.C:
			k.limiter.Sweep()
		case err := <-errc:
			return err
		case <-ctx.Done():
			k.log.Info("shutdown requested")
			// Connections that run no request (preconnected by browsers,
			// idle or half-sent) must not hold the shutdown back.
			srv.SetKeepAlivesEnabled(false)
			conns.closeWaiting()
			sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return srv.Shutdown(sctx)
		}
	}
}

// ServeHTTP runs the whole pipeline.
func (k *Kernel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(data.Session(r.Context())) // read-your-writes per request
	start := k.now()
	trace := newTrace(start)
	rec := &statusRecorder{ResponseWriter: w}
	setSecurityHeaders(rec.Header(), k.cfg)
	rec.Header().Set("Seha-Trace", trace)
	ip := clientIP(r, k.cfg.Security.Proxies)
	routeID := "-"
	page := k.views != nil && !contract.IsAPIPath(r.URL.Path)

	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			k.log.Error("panic in handler", "trace", trace, "route", routeID, "panic", fmt.Sprint(p))
			if rec.status == 0 {
				e := Fail("system.fault", "").Wrap(fmt.Errorf("panic: %v", p))
				if page {
					k.failPage(rec, r, trace, e)
				} else {
					k.fail(rec, trace, e)
				}
			}
		}
		k.log.Info("request", "trace", trace, "method", r.Method, "route", routeID,
			"status", rec.status, "duration_ms", k.now().Sub(start).Milliseconds(), "ip", ip.String())
	}()

	if k.isGateway && !k.rootPage && k.serveWelcome(rec, r) {
		routeID = "local.welcome"
		return
	}
	if page && strings.HasPrefix(r.URL.Path, "/assets/") {
		routeID = "assets"
		k.serveAsset(rec, r, trace)
		return
	}
	route, params, allowed := k.contract.Match(r.Method, r.URL.EscapedPath())
	origin := r.Header.Get("Origin")
	if page && (route == nil || route.IsPage()) {
		if route == nil {
			if len(allowed) > 0 {
				rec.Header().Set("Allow", strings.Join(allowed, ", "))
				k.failPage(rec, r, trace, Fail("request.method_denied", ""))
				return
			}
			k.failPage(rec, r, trace, Fail("resource.not_found", ""))
			return
		}
		routeID = route.ID
		k.servePage(rec, r, route, params, trace, ip)
		return
	}

	if r.Method == http.MethodOptions && origin != "" && r.Header.Get("Access-Control-Request-Method") != "" {
		k.preflight(rec, r, trace, origin)
		return
	}
	if route == nil {
		if len(allowed) > 0 {
			rec.Header().Set("Allow", strings.Join(allowed, ", "))
			k.fail(rec, trace, Fail("request.method_denied", ""))
			return
		}
		k.fail(rec, trace, Fail("resource.not_found", ""))
		return
	}
	routeID = route.ID

	// CORS.
	if origin != "" {
		rec.Header().Add("Vary", "Origin")
		if !k.origins[origin] && !k.localSameOrigin(r, origin) {
			k.fail(rec, trace, Fail("cors.origin_denied", ""))
			return
		}
		rec.Header().Set("Access-Control-Allow-Origin", origin)
		rec.Header().Set("Access-Control-Allow-Credentials", "true")
		rec.Header().Set("Access-Control-Expose-Headers", "Seha-Trace, RateLimit, RateLimit-Policy, Retry-After")
	}

	// Quotas: global quota per IP, then the route quota.
	if !k.allow(rec, trace, "global", ip.String(), k.cfg.Rate.Global) {
		return
	}
	if rate, ok := k.routeRate(route); ok && rate.Scope != "user" {
		if !k.allow(rec, trace, route.ID, ip.String(), rate) {
			return
		}
	}

	// Authentication and authorization.
	var principal *Principal
	if route.Access != contract.AccessPublic {
		p, err := k.authenticate(r)
		if err != nil {
			k.fail(rec, trace, err)
			return
		}
		principal = p
		// Quota per authenticated user.
		if !k.allow(rec, trace, "authenticated", "u:"+principal.Subject, k.cfg.Rate.Authenticated) {
			return
		}
		for _, s := range route.Scopes {
			if !principal.HasScope(s) {
				k.fail(rec, trace, Fail("authz.scope_missing", ""))
				return
			}
		}
	}

	// CSRF: unsafe requests that carry ambient authority.
	if k.csrf != nil && r.Method != http.MethodGet {
		if err := k.csrf.CheckCSRF(r, route.ID); err != nil {
			var e *Error
			if !errors.As(err, &e) {
				e = Fail("csrf.invalid", "").Wrap(err)
			}
			k.fail(rec, trace, e)
			return
		}
	}

	// Query parameters.
	query, ferrs, err := schema.CoerceQuery(route.Query, r.URL.Query())
	if errors.Is(err, schema.ErrParamRepeated) {
		k.fail(rec, trace, Fail("request.param_repeated", ""))
		return
	}
	if ferrs != nil {
		k.fail(rec, trace, &Error{Kind: "input.invalid", Fields: ferrs})
		return
	}

	// Per-user route quota, once the identity is known.
	if rate, ok := k.routeRate(route); ok && rate.Scope == "user" {
		key := ip.String()
		if principal != nil {
			key = "u:" + principal.Subject
		}
		if !k.allow(rec, trace, route.ID, key, rate) {
			return
		}
	}

	// Corps.
	input, ferr := k.readBody(rec, r, route)
	if ferr != nil {
		k.fail(rec, trace, ferr)
		return
	}

	call := &Call{
		ctx: r.Context(), Route: route, Trace: trace, Params: params,
		Query: query, input: input, ClientIP: ip, Principal: principal, req: r,
	}
	data, herr := k.handlers[route.Handler](call)
	if herr != nil {
		var e *Error
		if !errors.As(herr, &e) {
			e = Fail("system.fault", "").Wrap(herr)
		}
		k.fail(rec, trace, e)
		return
	}

	// Output contract: no undeclared field leaves the server.
	out, oerr := k.checkOutput(route, data)
	if oerr != nil {
		k.log.Error("output contract violated", "trace", trace, "route", route.ID, "error", oerr.Error())
		k.fail(rec, trace, Fail("system.fault", "").Wrap(oerr))
		return
	}
	meta := map[string]any{"trace": trace}
	if call.list != nil {
		pg, perr := pageMeta(call.list)
		if perr != nil {
			k.log.Error("invalid page", "trace", trace, "route", route.ID, "error", perr.Error())
			k.fail(rec, trace, Fail("system.fault", "").Wrap(perr))
			return
		}
		meta["page"] = pg
	}
	for _, ck := range call.cookies {
		http.SetCookie(rec, ck)
	}
	writeJSON(rec, route.Status, map[string]any{"ok": true, "data": out, "meta": meta})
}

func (k *Kernel) routeRate(r *contract.Route) (config.Rate, bool) {
	if r.Rate != nil {
		return *r.Rate, true
	}
	if strings.HasPrefix(r.ID, "auth.") {
		return k.cfg.Rate.Auth, true
	}
	return config.Rate{}, false
}

// allow applies a quota to a key (IP address or "u:<subject>").
func (k *Kernel) allow(w http.ResponseWriter, trace, name, key string, rate config.Rate) bool {
	if e := k.quota(w, name, key, rate); e != nil {
		k.fail(w, trace, e)
		return false
	}
	return true
}

// quota counts one request and sets the RateLimit headers.
func (k *Kernel) quota(w http.ResponseWriter, name, key string, rate config.Rate) *Error {
	d := k.limiter.Allow(name+"|"+key, rate.Count, rate.Period)
	secs := int(rate.Period / time.Second)
	w.Header().Set("RateLimit-Policy", fmt.Sprintf("%q;q=%d;w=%d", name, rate.Count, secs))
	w.Header().Set("RateLimit", fmt.Sprintf("%q;r=%d;t=%d", name, d.Remaining, ceilSeconds(d.Reset)))
	if d.Allowed {
		return nil
	}
	w.Header().Set("Retry-After", strconv.Itoa(max(1, ceilSeconds(d.RetryAfter))))
	return Fail("rate.exceeded", "")
}

func ceilSeconds(d time.Duration) int {
	return int((d + time.Second - 1) / time.Second)
}

func (k *Kernel) authenticate(r *http.Request) (*Principal, error) {
	if k.auth == nil {
		if r.Header.Get("Authorization") == "" && len(r.Cookies()) == 0 {
			return nil, Fail("auth.missing", "")
		}
		return nil, Fail("auth.invalid", "")
	}
	p, err := k.auth.Authenticate(r.Context(), r)
	if err != nil {
		var e *Error
		if errors.As(err, &e) && strings.HasPrefix(e.Kind, "auth.") {
			return nil, e
		}
		return nil, Fail("auth.invalid", "").Wrap(err)
	}
	if p == nil {
		return nil, Fail("auth.invalid", "")
	}
	return p, nil
}

func (k *Kernel) readBody(w http.ResponseWriter, r *http.Request, route *contract.Route) (any, *Error) {
	if route.Input == nil {
		// Aucun corps admis (GET, DELETE).
		if r.ContentLength > 0 {
			return nil, Fail("request.malformed", "This route accepts no body.")
		}
		if r.Body != nil {
			if n, _ := io.ReadFull(r.Body, make([]byte, 1)); n > 0 {
				return nil, Fail("request.malformed", "This route accepts no body.")
			}
		}
		return nil, nil
	}
	if !jsonMediaType(r.Header.Get("Content-Type")) {
		return nil, Fail("request.media_type", "")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(k.cfg.Server.BodyLimit)))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, Fail("request.too_large", "")
		}
		return nil, Fail("request.malformed", "").Wrap(err)
	}
	v, err := parseStrict(body, k.cfg.Server.JSONMaxDepth)
	if err != nil {
		return nil, Fail("request.malformed", "").Wrap(err)
	}
	out, ferrs := route.Input.Validate(v)
	if ferrs != nil {
		return nil, &Error{Kind: "input.invalid", Fields: ferrs}
	}
	return out, nil
}

func (k *Kernel) checkOutput(route *contract.Route, data any) (any, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	v, err := parseStrict(raw, 64)
	if err != nil {
		return nil, err
	}
	out, ferrs := route.Output.Validate(v)
	if ferrs != nil {
		parts := make([]string, len(ferrs))
		for i, f := range ferrs {
			parts[i] = f.Path + ":" + f.Rule
		}
		return nil, errors.New(strings.Join(parts, ", "))
	}
	return out, nil
}

var corsAllowedHeaders = []string{"authorization", "content-type", "idempotency-key", "seha-csrf"}

func (k *Kernel) preflight(w http.ResponseWriter, r *http.Request, trace, origin string) {
	w.Header().Add("Vary", "Origin")
	w.Header().Add("Vary", "Access-Control-Request-Method")
	w.Header().Add("Vary", "Access-Control-Request-Headers")
	if !k.origins[origin] {
		k.fail(w, trace, Fail("cors.origin_denied", ""))
		return
	}
	want := r.Header.Get("Access-Control-Request-Method")
	route, _, allowed := k.contract.Match(want, r.URL.EscapedPath())
	if route == nil {
		if len(allowed) == 0 {
			k.fail(w, trace, Fail("resource.not_found", ""))
		} else {
			k.fail(w, trace, Fail("request.method_denied", ""))
		}
		return
	}
	for _, h := range strings.Split(r.Header.Get("Access-Control-Request-Headers"), ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		i := sort.SearchStrings(corsAllowedHeaders, h)
		if i == len(corsAllowedHeaders) || corsAllowedHeaders[i] != h {
			k.fail(w, trace, Fail("cors.origin_denied", i18n.Sprintf("Header not allowed: %s", h)))
			return
		}
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", origin)
	h.Set("Access-Control-Allow-Credentials", "true")
	h.Set("Access-Control-Allow-Methods", want)
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, Seha-CSRF")
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

func (k *Kernel) fail(w http.ResponseWriter, trace string, err error) {
	var e *Error
	if !errors.As(err, &e) {
		e = Fail("system.fault", "").Wrap(err)
	}
	en, ok := lookup(e.Kind)
	if !ok {
		k.log.Error("unknown error kind", "trace", trace, "kind", e.Kind)
		e = Fail("system.fault", "").Wrap(e)
		en = catalog["system.fault"]
	}
	msg := e.Message
	if msg == "" || en.Status >= 500 {
		msg = en.Message // no internal message is shown on server errors
	}
	body := map[string]any{"code": en.Code, "kind": e.Kind, "message": i18n.T(msg)}
	if len(e.Fields) > 0 {
		body["fields"] = e.Fields
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, ceilSeconds(e.RetryAfter))))
	}
	if en.Status >= 500 {
		k.log.Error("server error", "trace", trace, "cause", fmt.Sprint(e.Err))
		if k.cfg.Env == config.EnvLocal && k.cfg.Server.Debug && e.Err != nil {
			body["debug"] = e.Err.Error() //: uniquement en local
		}
	}
	writeJSON(w, en.Status, map[string]any{"ok": false, "error": body, "meta": map[string]any{"trace": trace}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		status = http.StatusInternalServerError
		buf.Reset()
		buf.WriteString(`{"ok":false,"error":{"code":"SEHA-SYS-0001","kind":"system.fault","message":"Erreur interne."}}` + "\n")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// ClientAddr returns the address used for the client (for tests).
func ClientAddr(r *http.Request, proxies []netip.Prefix) netip.Addr { return clientIP(r, proxies) }

// pageMeta checks a page set by a handler before it leaves the server.
func pageMeta(p *unit.Page) (map[string]any, error) {
	if p.Limit < 1 || p.Limit > 100 {
		return nil, fmt.Errorf("page limit %d out of range 1..100", p.Limit)
	}
	if len(p.Next) > 512 {
		return nil, errors.New("page cursor longer than 512 bytes")
	}
	for i := 0; i < len(p.Next); i++ {
		c := p.Next[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return nil, errors.New("page cursor holds a character outside base64url and '.'")
		}
	}
	m := map[string]any{"limit": p.Limit}
	if p.Next != "" {
		m["next"] = p.Next
	}
	return m, nil
}

type busyKey struct{}

// connSet tracks open connections and how many requests each one is running.
type connSet struct {
	mu sync.Mutex
	m  map[net.Conn]*atomic.Int32
}

func (s *connSet) add(ctx context.Context, c net.Conn) context.Context {
	b := new(atomic.Int32)
	s.mu.Lock()
	s.m[c] = b
	s.mu.Unlock()
	return context.WithValue(ctx, busyKey{}, b)
}

func (s *connSet) state(c net.Conn, st http.ConnState) {
	if st == http.StateClosed || st == http.StateHijacked {
		s.mu.Lock()
		delete(s.m, c)
		s.mu.Unlock()
	}
}

func (s *connSet) handler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := r.Context().Value(busyKey{}).(*atomic.Int32); ok {
			b.Add(1)
			defer b.Add(-1)
		}
		h.ServeHTTP(w, r)
	})
}

func (s *connSet) closeWaiting() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c, b := range s.m {
		if b.Load() == 0 {
			c.Close()
		}
	}
}
