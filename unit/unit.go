// Package unit implements the SEHA unit protocol v1,
// ): a gateway calls operations served by units written in
// any SEHA core, over an authenticated local socket.
package unit

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/seha-framework/seha-core-go/strictjson"
)

// Protocol constants.
const (
	Version        = 1
	MaxFrame       = 1 << 20
	TokenEnv       = "SEHA_UNIT_TOKEN"
	handshakeLimit = 2 * time.Second
)

var (
	// ErrHandshake is returned when mutual authentication fails.
	ErrHandshake = errors.New("unit handshake failed")
	// ErrFrameTooLarge is returned for frames over MaxFrame.
	ErrFrameTooLarge = errors.New("unit frame too large")
)

// Principal is the authenticated identity forwarded by the gateway.
type Principal struct {
	Subject string    `json:"sub"`
	Scopes  []string  `json:"scopes"`
	Expires time.Time `json:"exp"`
}

// Request is a call message.
type Request struct {
	T          string            `json:"t"`
	ID         uint64            `json:"id"`
	Op         string            `json:"op"`
	Trace      string            `json:"trace"`
	DeadlineMS int64             `json:"deadline_ms"`
	Principal  *Principal        `json:"principal"`
	Params     map[string]string `json:"params"`
	Query      map[string]any    `json:"query"`
	Input      json.RawMessage   `json:"input"`
}

// Error is a protocol error.
type Error struct {
	Kind    string          `json:"kind"`
	Message string          `json:"message"`
	Fields  json.RawMessage `json:"fields,omitempty"`
}

func (e *Error) Error() string { return e.Kind + ": " + e.Message }

// Response is a result message.
type Response struct {
	T     string          `json:"t"`
	ID    uint64          `json:"id"`
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Page  *Page           `json:"page,omitempty"`
	Error *Error          `json:"error,omitempty"`
}

// ── framing ────────────────────────────────────────────────────

func writeFrame(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxFrame {
		return ErrFrameTooLarge
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(b)))
	if _, err := w.Write(append(hdr[:], b...)); err != nil {
		return err
	}
	return nil
}

func readFrame(r io.Reader, v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > MaxFrame {
		return ErrFrameTooLarge
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	if _, err := strictjson.Parse(b, 64); err != nil {
		return fmt.Errorf("unit frame: %w", err)
	}
	return json.Unmarshal(b, v)
}

// ── handshake ──────────────────────────────────────────────────

// opsMsg asks a unit for, and carries, the list of the operations it serves.
type opsMsg struct {
	T   string   `json:"t"`
	ID  uint64   `json:"id"`
	Ops []string `json:"ops,omitempty"`
}

type hsMsg struct {
	T     string `json:"t"`
	V     int    `json:"v,omitempty"`
	Nonce string `json:"nonce,omitempty"`
	Proof string `json:"proof,omitempty"`
}

func proof(token []byte, role string, nonce []byte) string {
	m := hmac.New(sha256.New, token)
	m.Write([]byte("seha-unit/" + role))
	m.Write(nonce)
	return hex.EncodeToString(m.Sum(nil))
}

func checkProof(token []byte, role string, nonce []byte, got string) bool {
	return hmac.Equal([]byte(proof(token, role, nonce)), []byte(got))
}

// NewToken returns a random 32-byte token encoded for SEHA_UNIT_TOKEN.
func NewToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeToken checks and decodes a token.
func DecodeToken(s string) ([]byte, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != 32 {
		return nil, errors.New("unit token must be 32 bytes, base64url")
	}
	return b, nil
}

// Page describes the position of a list response: the page size and the
// cursor of the next page, empty on the last page.
type Page struct {
	Next  string `json:"next,omitempty"`
	Limit int    `json:"limit"`
}

// Paged is returned by a handler that answers with one page of a list.
type Paged struct {
	Data any
	Page Page
}

// ── unit side ─────────────────────────────────────────────────────────────

// Handler serves one operation.
type Handler func(ctx context.Context, req *Request) (any, error)

// Server serves operations to an authenticated gateway.
type Server struct {
	Token    []byte
	Handlers map[string]Handler
	wg       sync.WaitGroup
	mu       sync.Mutex
	conns    map[net.Conn]bool
}

// Listen creates the socket with permissions; dir must be owner-only.
func Listen(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a directory with mode 0700", dir)
	}
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Serve accepts connections until ctx ends.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	go func() {
		<-ctx.Done()
		l.Close()
		s.mu.Lock()
		for c := range s.conns {
			c.Close()
		}
		s.mu.Unlock()
	}()
	for {
		c, err := l.Accept()
		if err != nil {
			s.wg.Wait()
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		s.mu.Lock()
		if s.conns == nil {
			s.conns = map[net.Conn]bool{}
		}
		s.conns[c] = true
		s.mu.Unlock()
		if ctx.Err() != nil {
			c.Close()
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				c.Close()
			}()
			s.serveConn(ctx, c)
		}()
	}
}

func (s *Server) serveConn(ctx context.Context, c net.Conn) {
	nonce := make([]byte, 32)
	rand.Read(nonce)
	c.SetDeadline(time.Now().Add(handshakeLimit))
	r := bufio.NewReader(c)
	if writeFrame(c, hsMsg{T: "challenge", V: Version, Nonce: base64.RawURLEncoding.EncodeToString(nonce)}) != nil {
		return
	}
	var hello hsMsg
	if readFrame(r, &hello) != nil || hello.T != "hello" || !checkProof(s.Token, "gateway", nonce, hello.Proof) {
		return
	}
	if writeFrame(c, hsMsg{T: "ready", Proof: proof(s.Token, "unit", nonce)}) != nil {
		return
	}
	c.SetDeadline(time.Time{})
	for {
		var req Request
		if err := readFrame(r, &req); err != nil {
			return
		}
		var out any
		switch req.T {
		case "call":
			out = s.dispatch(ctx, &req)
		case "ops":
			out = opsMsg{T: "ops", ID: req.ID, Ops: slices.Sorted(maps.Keys(s.Handlers))}
		default:
			return
		}
		if writeFrame(c, out) != nil {
			return
		}
	}
}

func (s *Server) dispatch(ctx context.Context, req *Request) (resp Response) {
	resp = Response{T: "result", ID: req.ID}
	h := s.Handlers[req.Op]
	if h == nil {
		resp.Error = &Error{Kind: "resource.not_found", Message: "unknown operation"}
		return
	}
	if req.DeadlineMS <= 0 || req.DeadlineMS > 60000 {
		resp.Error = &Error{Kind: "request.malformed", Message: "invalid deadline"}
		return
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(req.DeadlineMS)*time.Millisecond)
	defer cancel()
	defer func() {
		if recover() != nil {
			resp = Response{T: "result", ID: req.ID, Error: &Error{Kind: "system.fault", Message: "unit handler failed"}}
		}
	}()
	out, err := h(cctx, req)
	if err != nil {
		var ue *Error
		if errors.As(err, &ue) {
			resp.Error = ue
		} else {
			resp.Error = &Error{Kind: "system.fault", Message: "unit handler failed"}
		}
		return
	}
	if p, ok := out.(Paged); ok {
		out = p.Data
		pg := p.Page
		resp.Page = &pg
	}
	b, err := json.Marshal(out)
	if err != nil {
		resp.Error = &Error{Kind: "system.fault", Message: "unit output not serializable"}
		return
	}
	resp.OK, resp.Data = true, b
	return
}

// ── gateway side ──────────────────────────────────────────────────────────

// Client calls one unit. Connections are pooled; each carries one call at a time.
type Client struct {
	Path  string
	Token []byte
	mu    sync.Mutex
	idle  []*conn
	next  uint64
}

type conn struct {
	c net.Conn
	r *bufio.Reader
}

func (cl *Client) dial(ctx context.Context) (*conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", cl.Path)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(handshakeLimit))
	r := bufio.NewReader(c)
	var ch hsMsg
	if err := readFrame(r, &ch); err != nil || ch.T != "challenge" || ch.V != Version {
		c.Close()
		return nil, ErrHandshake
	}
	nonce, err := base64.RawURLEncoding.Strict().DecodeString(ch.Nonce)
	if err != nil || len(nonce) != 32 {
		c.Close()
		return nil, ErrHandshake
	}
	if writeFrame(c, hsMsg{T: "hello", Proof: proof(cl.Token, "gateway", nonce)}) != nil {
		c.Close()
		return nil, ErrHandshake
	}
	var ready hsMsg
	if err := readFrame(r, &ready); err != nil || ready.T != "ready" || !checkProof(cl.Token, "unit", nonce, ready.Proof) {
		c.Close()
		return nil, ErrHandshake
	}
	c.SetDeadline(time.Time{})
	return &conn{c: c, r: r}, nil
}

// Call sends req and waits for the result until timeout.
func (cl *Client) Call(ctx context.Context, req Request, timeout time.Duration) (*Response, error) {
	cl.mu.Lock()
	cl.next++
	req.ID = cl.next
	var cn *conn
	if n := len(cl.idle); n > 0 {
		cn, cl.idle = cl.idle[n-1], cl.idle[:n-1]
	}
	cl.mu.Unlock()
	if cn == nil {
		var err error
		if cn, err = cl.dial(ctx); err != nil {
			return nil, err
		}
	}
	req.T = "call"
	req.DeadlineMS = timeout.Milliseconds()
	cn.c.SetDeadline(time.Now().Add(timeout))
	var resp Response
	err := writeFrame(cn.c, req)
	if err == nil {
		err = readFrame(cn.r, &resp)
	}
	if err == nil && (resp.T != "result" || resp.ID != req.ID) {
		err = errors.New("unit protocol violation")
	}
	if err != nil {
		cn.c.Close()
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, &Error{Kind: "system.unavailable", Message: "unit timeout"}
		}
		return nil, err
	}
	cn.c.SetDeadline(time.Time{})
	cl.mu.Lock()
	if len(cl.idle) < 16 {
		cl.idle = append(cl.idle, cn)
		cn = nil
	}
	cl.mu.Unlock()
	if cn != nil {
		cn.c.Close()
	}
	return &resp, nil
}

// Ops asks the unit for the operations it serves, on a fresh connection.
func (cl *Client) Ops(ctx context.Context, timeout time.Duration) ([]string, error) {
	cn, err := cl.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer cn.c.Close()
	cl.mu.Lock()
	cl.next++
	id := cl.next
	cl.mu.Unlock()
	cn.c.SetDeadline(time.Now().Add(timeout))
	if err := writeFrame(cn.c, opsMsg{T: "ops", ID: id}); err != nil {
		return nil, err
	}
	var resp opsMsg
	if err := readFrame(cn.r, &resp); err != nil {
		return nil, err
	}
	if resp.T != "ops" || resp.ID != id {
		return nil, errors.New("unit protocol violation")
	}
	return resp.Ops, nil
}

// Close closes idle connections.
func (cl *Client) Close() {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	for _, c := range cl.idle {
		c.c.Close()
	}
	cl.idle = nil
}
