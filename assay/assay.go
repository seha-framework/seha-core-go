// Package assay audits a project: contract, configuration of every
// environment, database access in application code, secrets left in clear,
// lock files and known vulnerabilities.
package assay

import (
	"bufio"
	"bytes"
	"errors"
	"github.com/seha-framework/seha-core-go/i18n"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/project"
)

// Level of a finding.
type Level int

const (
	Fail Level = iota + 1
	Warn
)

// Finding is one problem.
type Finding struct {
	Control string
	Level   Level
	File    string // relative to the project root, slash-separated; may be empty
	Line    int
	Message string
}

func (f Finding) String() string {
	loc := f.File
	if f.Line > 0 {
		loc += ":" + strconv.Itoa(f.Line)
	}
	if loc != "" {
		return loc + " " + f.Message
	}
	return f.Message
}

// Controls lists the controls in report order.
var Controls = []string{"routes", "config", "sql", "secrets", "deps", "crypto"}

// Options tunes a run.
type Options struct {
	// Vulncheck runs govulncheck when it is installed.
	Vulncheck bool
	// LookPath finds external tools; exec.LookPath by default.
	LookPath func(string) (string, error)
}

// Run audits the project at root.
func Run(root string, o Options) []Finding {
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	var out []Finding
	out = append(out, routes(root)...)
	out = append(out, configs(root)...)
	files, walkErr := projectFiles(root)
	if walkErr != nil {
		out = append(out, Finding{Control: "secrets", Level: Fail, Message: walkErr.Error()})
	}
	out = append(out, sqlAccess(root, files)...)
	out = append(out, secrets(root, files)...)
	out = append(out, deps(root, o)...)
	sort.SliceStable(out, func(i, j int) bool {
		return index(out[i].Control) < index(out[j].Control)
	})
	return out
}

func index(c string) int {
	for i, x := range Controls {
		if x == c {
			return i
		}
	}
	return len(Controls)
}

func routes(root string) []Finding {
	if _, err := contract.Load(root); err != nil {
		return split("routes", "contract/routes.toml", err)
	}
	return nil
}

func configs(root string) []Finding {
	var out []Finding
	for _, env := range []string{config.EnvLocal, config.EnvTest, config.EnvProd} {
		cfg, err := config.Load(root, env)
		if err != nil {
			for _, f := range split("config", "config/env/"+env+".toml", err) {
				if strings.Contains(f.Message, "Argon2id") || strings.Contains(f.Message, "tokens.format") {
					f.Control = "crypto"
				}
				out = append(out, f)
			}
			continue
		}
		if env == config.EnvProd && cfg.Security.HSTSPreload {
			out = append(out, Finding{Control: "config", Level: Warn, File: "config/env/prod.toml",
				Message: i18n.T("hsts_preload is on: a commitment that is hard to undo")})
		}
		if env == config.EnvProd && len(cfg.CORS.Origins) == 0 {
			out = append(out, Finding{Control: "config", Level: Warn, File: "config/env/prod.toml",
				Message: i18n.T("no CORS origin: browsers on other domains will be refused")})
		}
	}
	return out
}

func split(control, file string, err error) []Finding {
	var out []Finding
	for _, line := range strings.Split(err.Error(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, Finding{Control: control, Level: Fail, File: file, Message: line})
		}
	}
	return out
}

// skipDirs are never scanned: build output, dependencies, runtime state.
var skipDirs = map[string]bool{".git": true, "var": true, "bin": true, "vendor": true, "node_modules": true, "__pycache__": true, ".venv": true, "target": true}

const maxScan = 1 << 20

func projectFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	return files, err
}

var directDrivers = map[string]bool{
	"database/sql": true, "github.com/jackc/pgx/v5": true, "github.com/jackc/pgx/v5/pgxpool": true,
	"modernc.org/sqlite": true, "github.com/mattn/go-sqlite3": true, "github.com/go-sql-driver/mysql": true,
}

var (
	phpRawSQL = regexp.MustCompile(`(?i)(->\s*(query|exec|prepare)\s*\(|\b(mysqli_query|pg_query|sqlite_query)\s*\()[^;]*(\$\w+|"\s*\.|\.\s*")`)
	pyRawSQL  = regexp.MustCompile(`\.(execute|executemany|executescript)\s*\(\s*(f["']|[^,)]*%\s*[(\w]|[^,)]*\.format\(|[^,)]*\+)`)
)

func sqlAccess(root string, files []string) []Finding {
	var out []Finding
	fset := token.NewFileSet()
	for _, f := range files {
		inApp := strings.HasPrefix(f, "app/") || strings.HasPrefix(f, "units/")
		if !inApp {
			continue
		}
		switch filepath.Ext(f) {
		case ".go":
			af, err := parser.ParseFile(fset, filepath.Join(root, f), nil, parser.ImportsOnly)
			if err != nil {
				continue
			}
			for _, im := range af.Imports {
				path, _ := strconv.Unquote(im.Path.Value)
				if directDrivers[path] {
					out = append(out, Finding{Control: "sql", Level: Fail, File: f, Line: fset.Position(im.Pos()).Line,
						Message: i18n.Sprintf("direct import of %q: go through the data package", path)})
				}
			}
		case ".php":
			out = append(out, grep(root, f, phpRawSQL, "sql", i18n.T("SQL built from a variable: use bound parameters"))...)
		case ".py":
			out = append(out, grep(root, f, pyRawSQL, "sql", i18n.T("SQL built by string formatting: use bound parameters"))...)
		}
	}
	return out
}

func grep(root, f string, re *regexp.Regexp, control, msg string) []Finding {
	b, err := readLimited(filepath.Join(root, f))
	if err != nil {
		return nil
	}
	var out []Finding
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), maxScan)
	for n := 1; sc.Scan(); n++ {
		if re.Match(sc.Bytes()) {
			out = append(out, Finding{Control: control, Level: Fail, File: f, Line: n, Message: msg})
		}
	}
	return out
}

func readLimited(p string) ([]byte, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if fi.Size() > maxScan {
		return nil, errors.New("too large")
	}
	return os.ReadFile(p)
}

var secretPatterns = []struct {
	re  *regexp.Regexp
	msg string
}{
	{regexp.MustCompile(`-----BEGIN ([A-Z]+ )?PRIVATE KEY-----`), "plaintext private key"},
	{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), "AWS key id"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`), "GitHub token"},
	{regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`), "Slack token"},
	{regexp.MustCompile(`\bsk_live_[A-Za-z0-9]{16,}\b`), "live Stripe key"},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`), "Google API key"},
	{regexp.MustCompile(`\b[a-z][a-z0-9+.-]*://[^\s:/@"']+:[^\s@"'/]{3,}@`), "URL with a password"},
}

var secretAssign = regexp.MustCompile(`(?i)\b[\w.-]*(pass(word)?|secret|token|api_?key|private_?key)[\w.-]*["']?\s*[:=]>?\s*["']([^"'\s]{12,})["']`)

// sensitiveNames must not exist in the working tree outside ignored folders.
var sensitiveNames = regexp.MustCompile(`(^|/)(\.env(\..+)?|[^/]+\.(key|pem|p12|pfx)|id_(rsa|ed25519|ecdsa))$`)

func secrets(root string, files []string) []Finding {
	var out []Finding
	ignored := gitignored(root)
	for _, f := range files {
		if sensitiveNames.MatchString(f) && !strings.HasSuffix(f, ".env.example") {
			lvl := Fail
			msg := i18n.T("sensitive file not ignored by git")
			if ignored(f) {
				lvl, msg = Warn, i18n.T("sensitive file present (ignored by git)")
			}
			out = append(out, Finding{Control: "secrets", Level: lvl, File: f, Message: msg})
			continue
		}
		if f == "config/vault.sealed" || isBinaryExt(f) {
			continue
		}
		b, err := readLimited(filepath.Join(root, f))
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			continue
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 64*1024), maxScan)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			for _, p := range secretPatterns {
				if p.re.MatchString(line) {
					out = append(out, Finding{Control: "secrets", Level: Fail, File: f, Line: n, Message: i18n.T(p.msg)})
				}
			}
			if m := secretAssign.FindStringSubmatch(line); m != nil {
				v := m[len(m)-1]
				if entropy(v) >= 3.5 && !placeholder(v) {
					out = append(out, Finding{Control: "secrets", Level: Fail, File: f, Line: n,
						Message: i18n.T("probable plaintext secret: put it in the vault (lode vault:seal)")})
				}
			}
		}
	}
	return out
}

func isBinaryExt(f string) bool {
	switch strings.ToLower(filepath.Ext(f)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".pdf", ".zip", ".gz", ".woff", ".woff2", ".db", ".sqlite":
		return true
	}
	return f == "go.sum" || strings.HasSuffix(f, ".lock")
}

var generatorCall = regexp.MustCompile(`^[a-z_][a-z0-9_]*\(.*\)$`)

func placeholder(v string) bool {
	if generatorCall.MatchString(v) {
		return true
	}
	l := strings.ToLower(v)
	for _, w := range []string{"example", "changeme", "xxxx", "placeholder", "your_", "<", "${", "{{"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

func entropy(s string) float64 {
	freq := map[rune]float64{}
	for _, r := range s {
		freq[r]++
	}
	var h float64
	n := float64(len([]rune(s)))
	for _, c := range freq {
		p := c / n
		h -= p * math.Log2(p)
	}
	return h
}

// gitignored returns a matcher for the simple patterns of the root .gitignore:
// "name", "*.ext", "/dir/" and "dir/". Negations are not supported and count as
// not ignored, which errs on the side of reporting.
func gitignored(root string) func(string) bool {
	b, _ := os.ReadFile(filepath.Join(root, ".gitignore"))
	var pats []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "!") {
			pats = append(pats, l)
		}
	}
	return func(f string) bool {
		for _, p := range pats {
			anchored := strings.HasPrefix(p, "/")
			p = strings.Trim(p, "/")
			if anchored {
				if f == p || strings.HasPrefix(f, p+"/") {
					return true
				}
				continue
			}
			for _, part := range append(strings.Split(f, "/"), f) {
				if ok, _ := filepath.Match(p, part); ok {
					return true
				}
			}
		}
		return false
	}
}

func deps(root string, o Options) []Finding {
	var out []Finding
	m, err := project.Load(root)
	if err != nil {
		return []Finding{{Control: "deps", Level: Fail, File: "seha.toml", Message: err.Error()}}
	}
	need := map[string]string{}
	for _, u := range m.Units {
		// A gateway in another language than Go lives at the project root.
		dir := "units/" + u.Name + "/"
		if u.Gateway {
			dir = ""
		}
		switch u.Lang {
		case "go":
			need["go.sum"] = "go"
		case "php":
			need[dir+"composer.lock"] = "php"
		case "python":
			need[dir+"requirements.lock"] = "python"
		case "rust":
			need[dir+"Cargo.lock"] = "rust"
		}
	}
	for f, lang := range need {
		manifest := map[string]string{"go": "go.mod", "php": "composer.json", "python": "requirements.txt", "rust": "Cargo.toml"}[lang]
		dir := filepath.Dir(f)
		if _, err := os.Stat(filepath.Join(root, dir, manifest)); err != nil {
			continue // no dependency manifest, nothing to lock
		}
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			out = append(out, Finding{Control: "deps", Level: Fail, File: f, Message: i18n.T("lock file missing")})
		}
	}
	if !o.Vulncheck {
		return out
	}
	if _, ok := need["go.sum"]; ok {
		bin, err := o.LookPath("govulncheck")
		if err != nil {
			out = append(out, Finding{Control: "deps", Level: Warn,
				Message: i18n.T("govulncheck missing: Go vulnerabilities not checked (go install golang.org/x/vuln/cmd/govulncheck@latest)")})
		} else {
			cmd := exec.Command(bin, "./...")
			cmd.Dir = root
			res, err := cmd.CombinedOutput()
			if err != nil {
				msg := strings.TrimSpace(string(res))
				if len(msg) > 2000 {
					msg = msg[:2000] + "…"
				}
				out = append(out, Finding{Control: "deps", Level: Fail, Message: "govulncheck :\n" + msg})
			}
		}
	}
	var locks []string
	for f, lang := range need {
		if lang == "rust" {
			locks = append(locks, f)
		}
	}
	sort.Strings(locks)
	for _, f := range locks {
		bin, err := o.LookPath("cargo-audit")
		if err != nil {
			out = append(out, Finding{Control: "deps", Level: Warn,
				Message: i18n.T("cargo-audit missing: Rust vulnerabilities not checked (cargo install cargo-audit)")})
			continue
		}
		cmd := exec.Command(bin, "audit")
		cmd.Dir = filepath.Join(root, filepath.Dir(f))
		if res, err := cmd.CombinedOutput(); err != nil {
			msg := strings.TrimSpace(string(res))
			if len(msg) > 2000 {
				msg = msg[:2000] + "…"
			}
			out = append(out, Finding{Control: "deps", Level: Fail, Message: "cargo-audit :\n" + msg})
		}
	}
	return out
}
