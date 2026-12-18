// Package sehatest runs a SEHA project inside a Go test: the project's config,
// contract and data files are copied to a temporary root, the test environment
// is loaded, strata are laid, the chosen deposits are run, and the gateway is
// served on a local httptest server.
package sehatest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/auth"
	"github.com/seha-framework/seha-core-go/auth/keys"
	"github.com/seha-framework/seha-core-go/auth/sqlstore"
	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/seed"
	"github.com/seha-framework/seha-core-go/strata"
)

// Options configures Start.
type Options struct {
	// Root is the project root; default ".". A test in app/handlers uses "../..".
	Root string
	// Deposits are run after the strata, with their dependencies.
	Deposits []string
	// Register attaches the application's handlers.
	Register func(k *kernel.Kernel, db *data.DB)
	// Now is the clock given to the kernel, the strata and the deposits.
	Now func() time.Time
}

// App is a running project.
type App struct {
	t      testing.TB
	URL    string
	Root   string
	Kernel *kernel.Kernel
	DB     *data.DB
	Auth   *auth.Service

	client   *http.Client
	accounts *sqlstore.Accounts
	mu       sync.Mutex
	secrets  map[string]string
}

var copied = []string{"seha.toml", "config", "contract", "data", "app/views", "public"}

// Start boots the project and stops it when the test ends. Any failure stops the test.
func Start(t testing.TB, o Options) *App {
	t.Helper()
	if o.Root == "" {
		o.Root = "."
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	src, err := filepath.Abs(o.Root)
	if err != nil {
		t.Fatalf("sehatest: %v", err)
	}
	root := t.TempDir()
	for _, name := range copied {
		if err := copyPath(filepath.Join(src, name), filepath.Join(root, name)); err != nil {
			t.Fatalf("sehatest: copy %s: %v", name, err)
		}
	}
	k, err := kernel.Boot(kernel.Options{
		Root: root, Env: config.EnvTest, Now: o.Now,
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("sehatest: boot: %v", err)
	}
	cfg := k.Config()
	if filepath.IsAbs(cfg.Tokens.KeyDir) {
		t.Fatalf("sehatest: tokens.key_dir must be relative to the project in the test environment")
	}
	if _, _, err := keys.Rotate(filepath.Join(root, cfg.Tokens.KeyDir), o.Now()); err != nil {
		t.Fatalf("sehatest: keys: %v", err)
	}
	db, err := data.Open(root, cfg.Database)
	if err != nil {
		t.Fatalf("sehatest: database: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	ctx := context.Background()
	list, err := strata.Load(root)
	if err != nil {
		t.Fatalf("sehatest: strata: %v", err)
	}
	if _, err := (&strata.Engine{DB: db, Strata: list, Now: o.Now}).Lay(ctx, "", false); err != nil {
		t.Fatalf("sehatest: strata: %v", err)
	}

	stores := sqlstore.New(db)
	svc, err := auth.New(cfg, auth.Options{
		Root: root, Accounts: stores.Accounts, Revocations: stores.Revocations, Refresh: stores.Refresh, Pages: stores.Pages, Now: o.Now,
	})
	if err != nil {
		t.Fatalf("sehatest: auth: %v", err)
	}
	if len(o.Deposits) > 0 {
		set, err := seed.Load(root)
		if err != nil {
			t.Fatalf("sehatest: deposits: %v", err)
		}
		deps, err := set.Order(o.Deposits)
		if err != nil {
			t.Fatalf("sehatest: deposits: %v", err)
		}
		if _, err := set.Run(ctx, db, deps, seed.Options{Seed: 1, Hasher: svc.Hasher(), Now: o.Now()}); err != nil {
			t.Fatalf("sehatest: deposits: %v", err)
		}
	}

	svc.Register(k)
	if o.Register != nil {
		o.Register(k, db)
	}
	if err := k.Check(); err != nil {
		t.Fatalf("sehatest: %v", err)
	}
	srv := httptest.NewServer(k)
	t.Cleanup(srv.Close)

	return &App{
		t: t, URL: srv.URL, Root: root, Kernel: k, DB: db, Auth: svc,
		client: srv.Client(), accounts: stores.Accounts, secrets: map[string]string{},
	}
}

func copyPath(src, dst string) error {
	fi, err := os.Lstat(src)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return os.CopyFS(dst, os.DirFS(src))
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}

// Account creates an account with a random password and returns its id.
func (a *App) Account(email string, scopes ...string) string {
	a.t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		a.t.Fatalf("sehatest: %v", err)
	}
	pw := hex.EncodeToString(b[:])
	hash, err := a.Auth.Hasher().Hash(pw)
	if err != nil {
		a.t.Fatalf("sehatest: %v", err)
	}
	id := newID()
	if scopes == nil {
		scopes = []string{}
	}
	if err := a.accounts.Create(context.Background(), auth.Account{ID: id, Email: email, PasswordHash: hash, Scopes: scopes}); err != nil {
		a.t.Fatalf("sehatest: account %s: %v", email, err)
	}
	a.mu.Lock()
	a.secrets[email] = pw
	a.mu.Unlock()
	return id
}

// Login signs in an account made by Account and returns its access token.
// The login route keeps its rate limit: a test logs in a handful of accounts at most.
func (a *App) Login(email string) string {
	a.t.Helper()
	a.mu.Lock()
	pw, ok := a.secrets[email]
	a.mu.Unlock()
	if !ok {
		a.t.Fatalf("sehatest: %s was not created by Account", email)
	}
	r := a.Do("POST", "/v1/auth/login", "", map[string]any{"email": email, "password": pw, "transport": "body"})
	var out struct {
		AccessToken string `json:"access_token"`
	}
	r.Want(http.StatusOK).Into(&out)
	return out.AccessToken
}

// Response is a decoded SEHA envelope.
type Response struct {
	t      testing.TB
	Status int
	Header http.Header
	OK     bool            `json:"ok"`
	Data   json.RawMessage `json:"data"`
	Error  *struct {
		Code    string `json:"code"`
		Kind    string `json:"kind"`
		Message string `json:"message"`
	} `json:"error"`
	Raw []byte `json:"-"`
}

// Do sends a request. body is encoded as JSON unless nil; token is sent as a bearer when not empty.
func (a *App) Do(method, path, token string, body any) *Response {
	a.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			a.t.Fatalf("sehatest: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.URL+path, rd)
	if err != nil {
		a.t.Fatalf("sehatest: %v", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := a.client.Do(req)
	if err != nil {
		a.t.Fatalf("sehatest: %s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		a.t.Fatalf("sehatest: %v", err)
	}
	r := &Response{t: a.t, Status: res.StatusCode, Header: res.Header, Raw: raw}
	if len(raw) > 0 && strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(raw, r); err != nil {
			a.t.Fatalf("sehatest: %s %s: invalid envelope: %v", method, path, err)
		}
	}
	return r
}

// Want stops the test unless the status matches.
func (r *Response) Want(status int) *Response {
	r.t.Helper()
	if r.Status != status {
		r.t.Fatalf("status %d, want %d: %s", r.Status, status, r.Raw)
	}
	return r
}

// WantError stops the test unless the response is an error of the given kind.
func (r *Response) WantError(status int, kind string) *Response {
	r.t.Helper()
	r.Want(status)
	if r.Error == nil || r.Error.Kind != kind {
		r.t.Fatalf("error kind %v, want %s: %s", r.Error, kind, r.Raw)
	}
	return r
}

// Into decodes data into v.
func (r *Response) Into(v any) *Response {
	r.t.Helper()
	if err := json.Unmarshal(r.Data, v); err != nil {
		r.t.Fatalf("decode data: %v: %s", err, r.Raw)
	}
	return r
}

func newID() string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (40 - 8*i))
	}
	rand.Read(b[6:])
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
