package auth_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/auth"
	"github.com/seha-framework/seha-core-go/auth/keys"
	"github.com/seha-framework/seha-core-go/internal/fixture"
	"github.com/seha-framework/seha-core-go/kernel"
)

func signupProject(t *testing.T) string {
	files := maps.Clone(fixture.AuthSchemas)
	maps.Copy(files, fixture.RegisterSchemas)
	files["contract/routes.toml"] = fixture.Base["contract/routes.toml"] + "\n" + fixture.AuthRoutes + fixture.RegisterRoute
	files["config/env/test.toml"] = "[password]\nmemory_kib = 8192\niterations = 1\n[cors]\norigins = [\"" + origin + "\"]\n[security]\nhsts = false\n"
	root := fixture.Write(t, files)
	if _, _, err := keys.Rotate(filepath.Join(root, "var/keys"), time.Now()); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRegisterThenLogin(t *testing.T) {
	e := setup(t, signupProject(t))
	r := e.req("POST", "/v1/auth/register", `{"email":"Bea@Exemple.fr","password":"`+secret+`"}`)
	if r.code != 202 || r.body["data"].(map[string]any)["accepted"] != true {
		t.Fatalf("register: %d %v", r.code, r.body)
	}
	a, _ := e.acc.FindByEmail(context.Background(), "bea@exemple.fr")
	if a == nil || a.PasswordHash == "" || strings.Contains(a.PasswordHash, secret) || len(a.Scopes) != 0 {
		t.Fatalf("stored account: %+v", a)
	}
	r = e.req("POST", "/v1/auth/login", `{"email":"bea@exemple.fr","password":"`+secret+`","transport":"body"}`)
	if r.code != 200 || r.data("access_token") == "" {
		t.Fatalf("login after register: %d %v", r.code, r.body)
	}
}

func TestRegisterExistingAddressLooksTheSame(t *testing.T) {
	e := setup(t, signupProject(t))
	other := "another long passphrase here"
	r := e.req("POST", "/v1/auth/register", `{"email":"`+email+`","password":"`+other+`"}`)
	if r.code != 202 || r.body["data"].(map[string]any)["accepted"] != true {
		t.Fatalf("register taken address: %d %v", r.code, r.body)
	}
	if r := e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+other+`","transport":"body"}`); r.code != 401 {
		t.Fatalf("taken address must keep its password: %d", r.code)
	}
	if r := e.req("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+secret+`","transport":"body"}`); r.code != 200 {
		t.Fatalf("original password: %d", r.code)
	}
}

func TestRegisterRejects(t *testing.T) {
	e := setup(t, signupProject(t))
	r := e.req("POST", "/v1/auth/register", `{"email":"c@exemple.fr","password":"short"}`)
	if r.code != 422 || r.kind() != "input.invalid" || !strings.Contains(stringify(r.body), "password_policy") {
		t.Fatalf("weak password: %d %v", r.code, r.body)
	}
	r = e.req("POST", "/v1/auth/register", `{"email":"c@exemple.fr","password":"`+secret+`","scopes":["admin"]}`)
	if r.code != 422 {
		t.Fatalf("extra field: %d %v", r.code, r.body)
	}
	if a, _ := e.acc.FindByEmail(context.Background(), "c@exemple.fr"); a != nil {
		t.Fatal("no account may be created by a rejected request")
	}
	for i := range 10 {
		r = e.req("POST", "/v1/auth/register", `{"email":"d`+string(rune('a'+i))+`@exemple.fr","password":"`+secret+`"}`)
	}
	if r.code != 429 {
		t.Fatalf("rate limit: %d", r.code)
	}
}

// readOnly hides Create: auth.register must then stop the boot.
type readOnly struct{ m *auth.MemoryAccounts }

func (r readOnly) FindByEmail(ctx context.Context, e string) (*auth.Account, error) {
	return r.m.FindByEmail(ctx, e)
}
func (r readOnly) FindByID(ctx context.Context, id string) (*auth.Account, error) {
	return r.m.FindByID(ctx, id)
}
func (r readOnly) UpdatePasswordHash(ctx context.Context, id, h string) error {
	return r.m.UpdatePasswordHash(ctx, id, h)
}

func TestRegisterNeedsWritableStore(t *testing.T) {
	root := signupProject(t)
	k, err := kernel.Boot(kernel.Options{Root: root, Env: "test", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := auth.New(k.Config(), auth.Options{Root: root, Accounts: readOnly{auth.NewMemoryAccounts()}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"system.health", "notes.create", "notes.list", "notes.show"} {
		k.Handle(id, func(*kernel.Call) (any, error) { return nil, nil })
	}
	svc.Register(k)
	if err := k.Check(); err == nil || !strings.Contains(err.Error(), "auth.register") {
		t.Fatalf("boot must fail without a writable account store: %v", err)
	}
}

func stringify(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
