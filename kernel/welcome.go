package kernel

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"

	"github.com/seha-framework/seha-core-go/config"
)

// The welcome page exists only in the local environment and only for a client
// on the loopback interface; everywhere else "/" is an unknown route.

//go:embed welcome/page.html
var welcomePage string

//go:embed welcome/welcome.css
var welcomeCSS string

//go:embed welcome/welcome.js
var welcomeJS string

//go:embed welcome/texts.json
var welcomeTextsJSON []byte

var welcomeTexts = func() map[string]map[string]any {
	var t map[string]map[string]any
	if err := json.Unmarshal(welcomeTextsJSON, &t); err != nil {
		panic(err)
	}
	return t
}()

var welcomeCSP = func() string {
	css := sha256.Sum256([]byte(welcomeCSS))
	js := sha256.Sum256([]byte(welcomeJS))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(css[:]) +
		"'; script-src 'sha256-" + base64.StdEncoding.EncodeToString(js[:]) +
		"'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
}()

var welcomeTag = regexp.MustCompile(`\{\{([#^/!]?)(\w+)\}\}`)

var welcomeEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")

// renderWelcome fills the shared template: {{name}} escaped, {{!name}} raw,
// {{#name}}...{{/name}} when true or once per list item, {{^name}}...{{/name}}
// when false.
func renderWelcome(tpl string, ctx map[string]any) (string, error) {
	var b strings.Builder
	for {
		m := welcomeTag.FindStringSubmatchIndex(tpl)
		if m == nil {
			b.WriteString(tpl)
			return b.String(), nil
		}
		b.WriteString(tpl[:m[0]])
		kind, name := tpl[m[2]:m[3]], tpl[m[4]:m[5]]
		rest := tpl[m[1]:]
		switch kind {
		case "#", "^":
			end := strings.Index(rest, "{{/"+name+"}}")
			if end < 0 {
				return "", fmt.Errorf("welcome: section %s not closed", name)
			}
			inner, v := rest[:end], ctx[name]
			var err error
			var out string
			if kind == "^" {
				if !welcomeTrue(v) {
					out, err = renderWelcome(inner, ctx)
				}
			} else if items, ok := v.([]map[string]any); ok {
				var parts strings.Builder
				for _, it := range items {
					sub := make(map[string]any, len(ctx)+len(it))
					for k, x := range ctx {
						sub[k] = x
					}
					for k, x := range it {
						sub[k] = x
					}
					o, e := renderWelcome(inner, sub)
					if e != nil {
						return "", e
					}
					parts.WriteString(o)
				}
				out = parts.String()
			} else if welcomeTrue(v) {
				out, err = renderWelcome(inner, ctx)
			}
			if err != nil {
				return "", err
			}
			b.WriteString(out)
			tpl = rest[end+len(name)+5:]
		case "/":
			return "", fmt.Errorf("welcome: unbalanced %s", name)
		default:
			v, ok := ctx[name]
			if !ok {
				return "", fmt.Errorf("welcome: unknown value %s", name)
			}
			s := fmt.Sprint(v)
			if kind != "!" {
				s = welcomeEscaper.Replace(s)
			}
			b.WriteString(s)
			tpl = rest
		}
	}
}

func welcomeTrue(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case []map[string]any:
		return len(x) > 0
	case nil:
		return false
	}
	return true
}

// welcomeContext gathers the values of the shared template.
func welcomeContext(acceptLanguage, project, addr, core, coreID string, minLength int, login, signup bool,
	routes []map[string]any) map[string]any {
	ctx := map[string]any{}
	for k, v := range welcomeTexts[pickLang(acceptLanguage)] {
		ctx[k] = v
	}
	public := 0
	for _, r := range routes {
		if r["access"] == "public" {
			public++
		}
	}
	for k, v := range map[string]any{"css": welcomeCSS, "js": welcomeJS, "project": project, "env": "local",
		"addr": addr, "routes": routes, "routes_count": len(routes), "public_count": public, "core": core,
		"core_id": coreID, "min_length": minLength, "login": login, "signup": signup} {
		ctx[k] = v
	}
	return ctx
}

// pickLang returns "fr" when French ranks before English in Accept-Language.
func pickLang(header string) string {
	for _, part := range strings.Split(header, ",") {
		tag := strings.ToLower(strings.TrimSpace(strings.SplitN(part, ";", 2)[0]))
		switch {
		case strings.HasPrefix(tag, "fr"):
			return "fr"
		case strings.HasPrefix(tag, "en"):
			return "en"
		}
	}
	return "en"
}

// serveWelcome answers GET / when allowed and reports whether it did.
func (k *Kernel) serveWelcome(w http.ResponseWriter, r *http.Request) bool {
	if k.cfg.Env != config.EnvLocal || r.URL.Path != "/" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	// The peer address, not forwarded headers: a proxy in front must not expose the page.
	if !loopbackPeer(r) {
		return false
	}
	routes := make([]map[string]any, 0, len(k.contract.Routes))
	for _, rt := range k.contract.Routes {
		routes = append(routes, map[string]any{"method": rt.Method, "path": rt.Path, "access": string(rt.Access), "id": rt.ID})
	}
	page, err := renderWelcome(welcomePage, welcomeContext(r.Header.Get("Accept-Language"), k.project, r.Host, "Go", "go",
		k.cfg.Password.MinLength, k.hasRoute("auth.login"), k.hasRoute("auth.register"), routes))
	if err != nil {
		return false
	}
	h := w.Header()
	h.Set("Content-Security-Policy", welcomeCSP)
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		w.Write([]byte(page))
	}
	return true
}

func (k *Kernel) hasRoute(id string) bool {
	for _, rt := range k.contract.Routes {
		if rt.ID == id {
			return true
		}
	}
	return false
}

// loopbackPeer checks the TCP peer, never forwarded headers: a proxy in front
// must not make a remote client look local.
func loopbackPeer(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// localSameOrigin accepts, in the local environment only, a request whose
// Origin is the server's own loopback address, so the welcome page can call
// the API. The Host must itself be a loopback name: a DNS-rebound domain
// pointing at 127.0.0.1 keeps its own name and is refused.
func (k *Kernel) localSameOrigin(r *http.Request, origin string) bool {
	if k.cfg.Env != config.EnvLocal || !loopbackPeer(r) || origin != "http://"+r.Host {
		return false
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}
