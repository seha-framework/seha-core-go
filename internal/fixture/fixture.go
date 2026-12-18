// Package fixture builds a minimal SEHA project for tests.
package fixture

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// Base mirrors config/ and contract/ as `seha new` generates them.
var Base = map[string]string{
	"seha.toml": "[project]\nname = \"demo\"\n",
	"config/base.toml": `
[server]
host = "127.0.0.1"
port = 8080
body_limit = "1KiB"
json_max_depth = 8
read_timeout = "10s"
write_timeout = "15s"

[cors]
origins = []

[security]
trusted_proxies = []
hsts = true
hsts_preload = false

[tokens]
format = "paseto.v4.public"
issuer = "seha-test"
audience = "seha-test"
key_dir = "var/keys"
access_ttl = "10m"
refresh_ttl_sliding = "14d"
refresh_ttl_absolute = "90d"
clock_skew = "30s"

[password]
algorithm = "argon2id"
memory_kib = 65536
iterations = 3
parallelism = 1
min_length = 12
max_length = 128

[rate]
global = "300/min/ip"
auth = "5/min/ip"
auth_account = "10/h/account"
authenticated = "600/min/user"

[database]
driver = "postgres"
url_env = "SEHA_DB_URL"
statement_timeout = "5s"
pool_min = 2
pool_max = 20
pool_idle = "5m"
pool_lifetime = "30m"

[log]
format = "json"
level = "info"
`,
	"config/env/local.toml": "[server]\ndebug = true\n[cors]\norigins = [\"http://localhost:5173\"]\n[security]\nhsts = false\n",
	"config/env/test.toml":  "[password]\nmemory_kib = 8192\niterations = 1\n",
	"config/env/prod.toml":  "[server]\nhost = \"0.0.0.0\"\n",
	"contract/routes.toml": `
[[route]]
id = "system.health"
method = "GET"
path = "/v1/health"
access = "public"
public_reason = "Orchestrator readiness probe."
output = "schemas/health.out.json"
rate = "3/min/ip"

[[route]]
id = "notes.create"
method = "POST"
path = "/v1/notes"
access = "public"
public_reason = "Route de test publique avec corps."
input = "schemas/note.in.json"
output = "schemas/note.out.json"

[[route]]
id = "notes.list"
method = "GET"
path = "/v1/notes"
access = "public"
public_reason = "Public test route with a query."
query = "schemas/notes.query.json"
output = "schemas/notes.out.json"

[[route]]
id = "notes.show"
method = "GET"
path = "/v1/notes/{id}"
access = "scope"
scopes = ["notes:read"]
params = { id = "uuid" }
output = "schemas/note.out.json"
`,
	"contract/schemas/health.out.json": `{"type":"object","additionalProperties":false,"required":["status"],
		"properties":{"status":{"type":"string","enum":["up"]}}}`,
	"contract/schemas/note.in.json": `{"type":"object","additionalProperties":false,"required":["title"],
		"properties":{"title":{"type":"string","minLength":1,"maxLength":40}}}`,
	"contract/schemas/note.out.json": `{"type":"object","additionalProperties":false,"required":["id","title"],
		"properties":{"id":{"type":"string","format":"uuid"},"title":{"type":"string","maxLength":40}}}`,
	"contract/schemas/notes.query.json": `{"type":"object","additionalProperties":false,
		"properties":{"limit":{"type":"integer","minimum":1,"maximum":100}}}`,
	"contract/schemas/notes.out.json": `{"type":"object","additionalProperties":false,
		"properties":{"count":{"type":"integer"}}}`,
}

// Write creates the project in a temporary directory; override replaces or adds
// files (an empty value removes one).
func Write(t testing.TB, override map[string]string) string {
	t.Helper()
	files := maps.Clone(Base)
	for k, v := range override {
		if v == "" {
			delete(files, k)
		} else {
			files[k] = v
		}
	}
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
