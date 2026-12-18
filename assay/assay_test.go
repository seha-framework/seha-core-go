package assay_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/assay"
	"github.com/seha-framework/seha-core-go/internal/fixture"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fails(fs []assay.Finding, control string) []string {
	var out []string
	for _, f := range fs {
		if f.Control == control && f.Level == assay.Fail {
			out = append(out, f.String())
		}
	}
	return out
}

func TestCleanProject(t *testing.T) {
	root := fixture.Write(t, nil)
	write(t, root, "seha.toml", "[project]\nname = \"demo\"\nlang = \"go\"\n")
	for _, f := range assay.Run(root, assay.Options{}) {
		if f.Level == assay.Fail {
			t.Errorf("unexpected failure: %s %s", f.Control, f)
		}
	}
}

func TestFindings(t *testing.T) {
	root := fixture.Write(t, nil)
	write(t, root, "seha.toml", "[project]\nname = \"demo\"\nlang = \"go\"\n")
	write(t, root, ".gitignore", "/var/\n*.pem\n")
	write(t, root, "app/store.go", "package app\n\nimport (\n\t\"database/sql\"\n)\n\nvar _ *sql.DB\n")
	write(t, root, "units/notes/main.php", "<?php\n$db->query(\"SELECT * FROM t WHERE id = \" . $id);\n$db->query('SELECT 1');\n")
	write(t, root, "units/py/main.py", "cur.execute(f\"SELECT * FROM t WHERE id = {i}\")\ncur.execute(\"SELECT 1 WHERE a = ?\", (a,))\n")
	write(t, root, "config/extra.toml", "api_key = \"Zq8vR2mT9xLp4WnB7cKd\"\nother = \"changeme-placeholder\"\n")
	write(t, root, "README.md", "url = postgres://admin:hunter22@db/prod\n")
	write(t, root, ".env", "X=1\n")
	write(t, root, "certs/server.pem", "x\n")
	write(t, root, "var/notes.txt", "ghp_"+strings.Repeat("a", 36)+"\n")

	fs := assay.Run(root, assay.Options{})
	sql := strings.Join(fails(fs, "sql"), "\n")
	for _, want := range []string{"app/store.go:4", "units/notes/main.php:2", "units/py/main.py:1"} {
		if !strings.Contains(sql, want) {
			t.Errorf("sql: missing %s in\n%s", want, sql)
		}
	}
	if strings.Contains(sql, "main.php:3") || strings.Contains(sql, "main.py:2") {
		t.Errorf("sql: parameterised query flagged\n%s", sql)
	}
	sec := strings.Join(fails(fs, "secrets"), "\n")
	for _, want := range []string{"config/extra.toml:1", "README.md:1", ".env"} {
		if !strings.Contains(sec, want) {
			t.Errorf("secrets: missing %s in\n%s", want, sec)
		}
	}
	for _, not := range []string{"extra.toml:2", "server.pem", "var/"} {
		if strings.Contains(sec, not) {
			t.Errorf("secrets: %s should not fail\n%s", not, sec)
		}
	}
}

func TestBrokenContractAndConfig(t *testing.T) {
	root := fixture.Write(t, nil)
	write(t, root, "seha.toml", "[project]\nname = \"demo\"\nlang = \"go\"\n")
	write(t, root, "contract/routes.toml", "[[route]]\nid = \"a.b\"\nmethod = \"GET\"\npath = \"/v1/a\"\noutput = \"schemas/health.out.json\"\n")
	write(t, root, "config/env/prod.toml", "[server]\ndebug = true\n")
	fs := assay.Run(root, assay.Options{})
	if len(fails(fs, "routes")) == 0 {
		t.Error("route without access not reported")
	}
	if len(fails(fs, "config")) == 0 {
		t.Error("debug in prod not reported")
	}
}

func TestVulncheckMissing(t *testing.T) {
	root := fixture.Write(t, nil)
	write(t, root, "seha.toml", "[project]\nname = \"demo\"\nlang = \"go\"\n")
	write(t, root, "go.mod", "module demo\n")
	write(t, root, "go.sum", "")
	fs := assay.Run(root, assay.Options{Vulncheck: true, LookPath: func(string) (string, error) { return "", os.ErrNotExist }})
	warned := false
	for _, f := range fs {
		if f.Control == "deps" && f.Level == assay.Warn {
			warned = true
		}
	}
	if !warned {
		t.Error("missing govulncheck not reported")
	}
}

func TestNativeGatewayLockAtRoot(t *testing.T) {
	root := fixture.Write(t, nil)
	write(t, root, "seha.toml", "[project]\nname = \"demo\"\nlang = \"php\"\n")
	write(t, root, "composer.json", "{}\n")
	if got := strings.Join(fails(assay.Run(root, assay.Options{}), "deps"), "\n"); !strings.Contains(got, "composer.lock") {
		t.Errorf("missing root composer.lock not reported: %q", got)
	}
	write(t, root, "composer.lock", "{}\n")
	if got := fails(assay.Run(root, assay.Options{}), "deps"); len(got) != 0 {
		t.Errorf("unexpected: %v", got)
	}
}
