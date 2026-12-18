package cut

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/model"
)

// ParseField reads "name:type[:option...]" into a model field. Options:
// required, unique, secret, readonly, index; a number (string length, text
// max_length); "min..max" (int); "a|b|c" (enum values); a model name (ref).
func ParseField(spec string) (model.Field, error) {
	parts := strings.Split(spec, ":")
	if len(parts) < 2 {
		return model.Field{}, i18n.Errorf("field %q: name:type expected", spec)
	}
	f := model.Field{Name: parts[0], Type: parts[1]}
	for _, o := range parts[2:] {
		switch {
		case o == "required":
			f.Required = true
		case o == "unique":
			f.Unique = true
		case o == "secret":
			f.Secret = true
		case o == "readonly":
			f.Readonly = true
		case o == "index":
			f.Index = true
		case o == "public":
			f.Public = true
		case f.Type == "int" && strings.Contains(o, ".."):
			lo, hi, _ := strings.Cut(o, "..")
			a, err1 := strconv.ParseInt(lo, 10, 64)
			b, err2 := strconv.ParseInt(hi, 10, 64)
			if err1 != nil || err2 != nil {
				return f, i18n.Errorf("field %q: bounds min..max expected", spec)
			}
			f.Min, f.Max = &a, &b
		case f.Type == "enum":
			f.Values = strings.Split(o, "|")
		case f.Type == "ref":
			f.Model = o
		default:
			n, err := strconv.Atoi(o)
			if err != nil {
				return f, i18n.Errorf("field %q: unknown option %q", spec, o)
			}
			if f.Type == "text" {
				f.MaxLength = n
			} else {
				f.Length = n
			}
		}
	}
	return f, nil
}

func modelTOML(m *model.Model) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Model %s: declared once, read by every core.\nmodel      = %q\ntable      = %q\nkey        = %q\ntimestamps = %t\n", m.Name, m.Name, m.Table, m.Key, m.Timestamps)
	for _, f := range m.Fields {
		fmt.Fprintf(&b, "\n[[field]]\nname = %q\ntype = %q\n", f.Name, f.Type)
		if f.Length > 0 {
			fmt.Fprintf(&b, "length = %d\n", f.Length)
		}
		if f.MaxLength > 0 {
			fmt.Fprintf(&b, "max_length = %d\n", f.MaxLength)
		}
		if f.Min != nil {
			fmt.Fprintf(&b, "min = %d\nmax = %d\n", *f.Min, *f.Max)
		}
		if len(f.Values) > 0 {
			q := make([]string, len(f.Values))
			for i, v := range f.Values {
				q[i] = strconv.Quote(v)
			}
			fmt.Fprintf(&b, "values = [%s]\n", strings.Join(q, ", "))
		}
		if f.Model != "" {
			fmt.Fprintf(&b, "model = %q\n", f.Model)
		}
		for _, o := range []struct {
			on   bool
			name string
		}{{f.Required, "required"}, {f.Unique, "unique"}, {f.Secret, "secret"}, {f.Readonly, "readonly"}, {f.Index, "index"}, {f.Public, "public"}} {
			if o.on {
				fmt.Fprintf(&b, "%s = true\n", o.name)
			}
		}
	}
	return b.String()
}

// Model writes contract/models/<name>.toml, its first stratum and, in a Go
// project, app/models/<name>.go. Nothing is written if the model is refused.
func Model(root, name string, fields []string, now time.Time) ([]string, error) {
	m := &model.Model{Name: name, Table: name + "s", Key: "uuid", Timestamps: true}
	for _, spec := range fields {
		f, err := ParseField(spec)
		if err != nil {
			return nil, err
		}
		m.Fields = append(m.Fields, f)
	}
	body := modelTOML(m)
	parsed, err := model.Parse([]byte(body))
	if err != nil {
		return nil, err
	}
	set, err := model.Load(root)
	if err != nil {
		return nil, err
	}
	if set[name] != nil {
		return nil, i18n.Errorf("model %s exists already", name)
	}
	if set, err = set.With(parsed); err != nil {
		return nil, err
	}
	j := &journal{root: root, restored: map[string][]byte{}}
	ok := false
	defer func() {
		if !ok {
			j.undo()
		}
	}()
	id := now.UTC().Format("20060102_150405") + "_create_" + parsed.Table
	files := []string{"contract/models/" + name + ".toml", "data/strata/" + id + "/strata.toml"}
	if err := j.create(files[0], []byte(body)); err != nil {
		return nil, err
	}
	if err := j.create(files[1], []byte(set.StratumTOML(name, id))); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
		digest, err := model.Digest(root, name)
		if err != nil {
			return nil, err
		}
		rel := "app/models/" + name + ".go"
		if err := j.create(rel, []byte(set.GoSource(name, digest))); err != nil {
			return nil, err
		}
		files = append(files, rel)
	}
	ok = true
	return files, nil
}

// SyncModel rewrites app/models/<name>.go from the current model file.
func SyncModel(root, name string) (string, error) {
	set, err := model.Load(root)
	if err != nil {
		return "", err
	}
	if set[name] == nil {
		return "", i18n.Errorf("unknown model %q", name)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return "", errors.New(i18n.T("typed model code is generated for Go projects only"))
	}
	digest, err := model.Digest(root, name)
	if err != nil {
		return "", err
	}
	rel := "app/models/" + name + ".go"
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	return rel, os.WriteFile(p, []byte(set.GoSource(name, digest)), 0o644)
}

// StaleModels lists the generated Go files whose digest no longer matches
// their model file.
func StaleModels(root string, set model.Set) []string {
	var stale []string
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return nil
	}
	for name := range set {
		rel := "app/models/" + name + ".go"
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if errors.Is(err, os.ErrNotExist) {
			stale = append(stale, rel)
			continue
		}
		want, derr := model.Digest(root, name)
		if err != nil || derr != nil || model.GoDigest(src) != want {
			stale = append(stale, rel)
		}
	}
	return stale
}

// Account adds columns to the account: contract/account.toml and a stratum
// that adds them to the accounts table. Nothing is written if one is refused.
func Account(root string, fields []string, now time.Time) ([]string, error) {
	acc, err := model.LoadAccount(root)
	if err != nil {
		return nil, err
	}
	added := &model.Model{Name: "account", Table: "accounts", Key: "uuid"}
	for _, spec := range fields {
		f, err := ParseField(spec)
		if err != nil {
			return nil, err
		}
		added.Fields = append(added.Fields, f)
	}
	all := &model.Model{Name: "account", Fields: append(append([]model.Field(nil), acc.Fields...), added.Fields...)}
	body := "# Columns added to the account; public = true lets a relation show them.\n"
	if t := modelTOML(all); strings.Contains(t, "\n[[field]]") {
		body += t[strings.Index(t, "\n[[field]]"):]
	}
	if _, err := model.ParseAccount([]byte(body)); err != nil {
		return nil, err
	}
	j := &journal{root: root, restored: map[string][]byte{}}
	ok := false
	defer func() {
		if !ok {
			j.undo()
		}
	}()
	id := now.UTC().Format("20060102_150405") + "_account_columns"
	files := []string{"contract/account.toml", "data/strata/" + id + "/strata.toml"}
	write := j.create
	if len(acc.Fields) > 0 {
		write = j.rewrite
	}
	if err := write(files[0], []byte(body)); err != nil {
		return nil, err
	}
	if err := j.create(files[1], []byte(model.AccountStratumTOML(added, id))); err != nil {
		return nil, err
	}
	ok = true
	return files, nil
}
