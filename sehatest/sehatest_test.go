package sehatest_test

import (
	"maps"
	"net/http"
	"testing"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/internal/fixture"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/sehatest"
)

const accounts = `id = "20260101_000000_accounts"
description = "accounts"
reversible = true

[[op]]
create_table = "accounts"
columns = [
  { name = "id",            type = "uuid",      primary = true },
  { name = "email",         type = "string",    length = 254, unique = true },
  { name = "password_hash", type = "string",    length = 255, secret = true },
  { name = "scopes",        type = "string",    length = 2000, default = "" },
  { name = "disabled",      type = "boolean",   default = false },
  { name = "created_at",    type = "timestamp", default = "now" },
  { name = "updated_at",    type = "timestamp", default = "now" },
]

[[op]]
create_table = "seha_refresh"
columns = [
  { name = "hash",              type = "string",    length = 64, primary = true, secret = true },
  { name = "family",            type = "string",    length = 64 },
  { name = "subject",           type = "string",    length = 255 },
  { name = "transport",         type = "string",    length = 8 },
  { name = "expires_at",        type = "timestamp" },
  { name = "family_expires_at", type = "timestamp" },
  { name = "used",              type = "boolean",   default = false },
  { name = "revoked",           type = "boolean",   default = false },
]

[[op]]
create_index = "seha_refresh_family_idx"
table = "seha_refresh"
keys = ["family"]

[[op]]
create_index = "seha_refresh_subject_idx"
table = "seha_refresh"
keys = ["subject"]

[[op]]
create_table = "seha_revoked_tokens"
columns = [
  { name = "jti",   type = "string",    length = 64, primary = true },
  { name = "until", type = "timestamp" },
]

[[op]]
create_table = "seha_revoked_subjects"
columns = [
  { name = "subject",        type = "string",    length = 255, primary = true },
  { name = "revoked_before", type = "timestamp" },
]

`

func project(t *testing.T) string {
	files := maps.Clone(fixture.AuthSchemas)
	files["contract/routes.toml"] = fixture.Base["contract/routes.toml"] + "\n" + fixture.AuthRoutes
	files["config/env/test.toml"] = "[password]\nmemory_kib = 8192\niterations = 1\n[security]\nhsts = false\n[database]\ndriver = \"sqlite\"\nurl = \"sqlite::memory:\"\n"
	files["data/strata/20260101_000000_accounts/strata.toml"] = accounts
	return fixture.Write(t, files)
}

func register(k *kernel.Kernel, _ *data.DB) {
	k.Handle("system.health", func(c *kernel.Call) (any, error) { return map[string]any{"status": "up"}, nil })
	k.Handle("notes.create", func(c *kernel.Call) (any, error) {
		return map[string]any{"id": "00000000-0000-4000-8000-000000000001", "title": "t"}, nil
	})
	k.Handle("notes.list", func(c *kernel.Call) (any, error) { return map[string]any{"count": 0}, nil })
	k.Handle("notes.show", func(c *kernel.Call) (any, error) {
		return map[string]any{"id": c.Params["id"], "title": c.Principal.Subject}, nil
	})
}

func TestStart(t *testing.T) {
	root := project(t)
	app := sehatest.Start(t, sehatest.Options{Root: root, Register: register})
	if app.Root == root {
		t.Fatal("the project itself must not be used")
	}
	app.Do("GET", "/v1/health", "", nil).Want(http.StatusOK)
	app.Do("GET", "/v1/notes/00000000-0000-4000-8000-000000000000", "", nil).Want(http.StatusUnauthorized)

	id := app.Account("reader@example.org", "notes:read")
	app.Account("plain@example.org")
	tok := app.Login("reader@example.org")
	var note struct{ ID, Title string }
	app.Do("GET", "/v1/notes/00000000-0000-4000-8000-000000000000", tok, nil).Want(http.StatusOK).Into(&note)
	if note.Title != id {
		t.Fatalf("subject %q, want %q", note.Title, id)
	}
	plain := app.Login("plain@example.org")
	app.Do("GET", "/v1/notes/00000000-0000-4000-8000-000000000000", plain, nil).WantError(http.StatusForbidden, "authz.scope_missing")
}
