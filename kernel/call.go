package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"net/netip"
	"strings"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/strictjson"
	"github.com/seha-framework/seha-core-go/unit"
)

// Call is the context given to a handler. All its data is validated.
type Call struct {
	ctx       context.Context
	Route     *contract.Route
	Trace     string
	Params    map[string]string
	Query     map[string]any
	ClientIP  netip.Addr
	Principal *Principal // nil on a public route
	input     any
	req       *http.Request
	cookies   []*http.Cookie
	page      *pageState
	list      *unit.Page
}

// Paginate adds meta.page to the response: the page size and the cursor of
// the next page (empty on the last page).
func (c *Call) Paginate(next string, limit int) { c.list = &unit.Page{Next: next, Limit: limit} }

// Cookie reads a request cookie.
func (c *Call) Cookie(name string) (string, bool) {
	ck, err := c.req.Cookie(name)
	if err != nil {
		return "", false
	}
	return ck.Value, true
}

// SetCookie sets a cookie on the response (success only).
func (c *Call) SetCookie(ck *http.Cookie) { c.cookies = append(c.cookies, ck) }

// Header reads a request header.
func (c *Call) Header(name string) string { return c.req.Header.Get(name) }

// Context returns the request context (cancelled when the client disconnects).
func (c *Call) Context() context.Context { return c.ctx }

// Input returns the validated body (map[string]any), or nil.
func (c *Call) Input() any { return c.input }

// Bind copies the validated body into dst (a Go struct). A field of dst missing
// from the schema is a programming error, not a client error.
func (c *Call) Bind(dst any) error {
	raw, err := json.Marshal(c.input)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func parseStrict(b []byte, depth int) (any, error) { return strictjson.Parse(b, depth) }

// jsonMediaType only accepts application/json, with at most charset=utf-8.
func jsonMediaType(v string) bool {
	mt, params, err := mime.ParseMediaType(v)
	if err != nil || mt != "application/json" {
		return false
	}
	for k, p := range params {
		if k != "charset" || !strings.EqualFold(p, "utf-8") {
			return false
		}
	}
	return true
}
