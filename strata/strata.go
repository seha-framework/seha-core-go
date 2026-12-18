// Package strata applies and reverts schema migrations stored in data/strata/
package strata

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/seha-framework/seha-core-go/data"
)

// Dir is the strata directory relative to the project root.
const Dir = "data/strata"

var idRe = regexp.MustCompile(`^[0-9]{8}_[0-9]{6}_[a-z0-9_]{1,80}$`)

// Op is one declarative operation. Exactly one verb field is set.
type Op struct {
	CreateTable string `toml:"create_table"`
	DropTable   string `toml:"drop_table"`
	AddColumn   string `toml:"add_column"`
	DropColumn  string `toml:"drop_column"`
	CreateIndex string `toml:"create_index"`
	DropIndex   string `toml:"drop_index"`

	CreateCollection string `toml:"create_collection"`
	Indexes          []any  `toml:"indexes"`
	Validator        any    `toml:"validator"`

	Columns []data.Column `toml:"columns"` // create_table, and drop_table to make it reversible
	Column  *data.Column  `toml:"column"`  // add_column, drop_column
	Table   string        `toml:"table"`   // create_index, drop_index
	Keys    []string      `toml:"keys"`    // create_index, drop_index
	Unique  bool          `toml:"unique"`
}

// Stratum is one migration directory.
type Stratum struct {
	ID          string `toml:"id"`
	Description string `toml:"description"`
	Reversible  bool   `toml:"reversible"`
	Ops         []Op   `toml:"op"`

	Checksum string            `toml:"-"`
	files    map[string][]byte // override files: up.<dialect>.sql, down.<dialect>.sql
}

var allowedFiles = regexp.MustCompile(`^(strata\.toml|(up|down)\.(postgres|sqlite|mysql|sqlserver|oracle)\.sql)$`)

// Load reads every stratum under root/data/strata, sorted by id.
func Load(root string) ([]*Stratum, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	fsys := r.FS()
	entries, err := fs.ReadDir(fsys, Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Stratum
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !e.IsDir() || !idRe.MatchString(name) {
			return nil, fmt.Errorf("%s/%s: expected a directory named YYYYMMDD_HHMMSS_name", Dir, name)
		}
		s, err := loadOne(fsys, path.Join(Dir, name))
		if err != nil {
			return nil, fmt.Errorf("%s/%s: %w", Dir, name, err)
		}
		if s.ID != name {
			return nil, fmt.Errorf("%s/%s: id %q differs from the directory name", Dir, name, s.ID)
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func loadOne(fsys fs.FS, dir string) (*Stratum, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	s := &Stratum{files: map[string][]byte{}}
	var meta []byte
	for _, e := range entries { // ReadDir returns sorted names: the checksum is stable
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !e.Type().IsRegular() || !allowedFiles.MatchString(name) {
			return nil, fmt.Errorf("unexpected file %q", name)
		}
		b, err := fs.ReadFile(fsys, path.Join(dir, name))
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(b))
		h.Write(b)
		if name == "strata.toml" {
			meta = b
		} else {
			s.files[name] = b
		}
	}
	if meta == nil {
		return nil, errors.New("strata.toml missing")
	}
	md, err := toml.NewDecoder(bytes.NewReader(meta)).Decode(s)
	if err != nil {
		return nil, err
	}
	if u := md.Undecoded(); len(u) > 0 {
		return nil, fmt.Errorf("unknown key %q", u[0].String())
	}
	if len(s.Ops) == 0 && len(s.files) == 0 {
		return nil, errors.New("no operation")
	}
	s.Checksum = hex.EncodeToString(h.Sum(nil))
	return s, nil
}

// HasOverride reports whether the stratum carries SQL files that replace its operations.
func (s *Stratum) HasOverride() bool { return len(s.files) > 0 }

// Plan is the SQL of one stratum for one dialect.
type Plan struct {
	Up   []string
	Down []string // nil when the stratum cannot be reverted
}

// Compile turns the stratum into SQL for d. Override files win.
func (s *Stratum) Compile(d data.Dialect) (Plan, error) {
	var p Plan
	var downs [][]string
	reversible := s.Reversible
	for i, op := range s.Ops {
		up, down, err := compileOp(d, op)
		if err != nil {
			return Plan{}, fmt.Errorf("op %d: %w", i+1, err)
		}
		p.Up = append(p.Up, up...)
		if down == nil {
			reversible = false
		}
		downs = append(downs, down)
	}
	if reversible {
		for i := len(downs) - 1; i >= 0; i-- {
			p.Down = append(p.Down, downs[i]...)
		}
	}
	if b, ok := s.files["up."+d.Name()+".sql"]; ok {
		p.Up = SplitSQL(string(b))
	}
	if b, ok := s.files["down."+d.Name()+".sql"]; ok {
		p.Down = SplitSQL(string(b))
	} else if !s.Reversible {
		p.Down = nil
	}
	if len(p.Up) == 0 {
		return Plan{}, errors.New("no SQL for dialect " + d.Name())
	}
	return p, nil
}

func ident(kind, s string) error {
	if !data.ValidIdent(s) {
		return fmt.Errorf("invalid %s name %q", kind, s)
	}
	return nil
}

func compileOp(d data.Dialect, op Op) (up, down []string, err error) {
	verbs := 0
	for _, v := range []string{op.CreateTable, op.DropTable, op.AddColumn, op.DropColumn, op.CreateIndex, op.DropIndex, op.CreateCollection} {
		if v != "" {
			verbs++
		}
	}
	if verbs != 1 {
		return nil, nil, errors.New("exactly one operation verb is required")
	}
	q := d.Quote
	switch {
	case op.CreateCollection != "":
		return nil, nil, errors.New("create_collection requires a document database driver")

	case op.CreateTable != "":
		ct, err := createTable(d, op.CreateTable, op.Columns)
		if err != nil {
			return nil, nil, err
		}
		return []string{ct}, []string{"DROP TABLE " + q(op.CreateTable)}, nil

	case op.DropTable != "":
		if err := ident("table", op.DropTable); err != nil {
			return nil, nil, err
		}
		up = []string{"DROP TABLE " + q(op.DropTable)}
		if len(op.Columns) > 0 {
			ct, err := createTable(d, op.DropTable, op.Columns)
			if err != nil {
				return nil, nil, err
			}
			return up, []string{ct}, nil
		}
		return up, nil, nil

	case op.AddColumn != "", op.DropColumn != "":
		table := op.AddColumn + op.DropColumn
		if err := ident("table", table); err != nil {
			return nil, nil, err
		}
		if op.Column == nil {
			return nil, nil, errors.New("column is required")
		}
		def, err := columnDef(d, *op.Column, false)
		if err != nil {
			return nil, nil, err
		}
		add := "ALTER TABLE " + q(table) + " ADD COLUMN " + def
		drop := "ALTER TABLE " + q(table) + " DROP COLUMN " + q(op.Column.Name)
		if op.AddColumn != "" {
			if !op.Column.Nullable && op.Column.Default == nil {
				return nil, nil, fmt.Errorf("column %s: a new column must be nullable or have a default", op.Column.Name)
			}
			return []string{add}, []string{drop}, nil
		}
		return []string{drop}, []string{add}, nil

	case op.CreateIndex != "", op.DropIndex != "":
		name := op.CreateIndex + op.DropIndex
		if err := ident("index", name); err != nil {
			return nil, nil, err
		}
		dropIdx := "DROP INDEX " + q(name)
		if op.DropIndex != "" && len(op.Keys) == 0 {
			return []string{dropIdx}, nil, nil
		}
		if err := ident("table", op.Table); err != nil {
			return nil, nil, err
		}
		if len(op.Keys) == 0 {
			return nil, nil, errors.New("keys are required")
		}
		cols := make([]string, len(op.Keys))
		for i, k := range op.Keys {
			if err := ident("column", k); err != nil {
				return nil, nil, err
			}
			cols[i] = q(k)
		}
		kw := "CREATE INDEX "
		if op.Unique {
			kw = "CREATE UNIQUE INDEX "
		}
		create := kw + q(name) + " ON " + q(op.Table) + " (" + strings.Join(cols, ", ") + ")"
		if op.CreateIndex != "" {
			return []string{create}, []string{dropIdx}, nil
		}
		return []string{dropIdx}, []string{create}, nil
	}
	return nil, nil, errors.New("unreachable")
}

func createTable(d data.Dialect, table string, cols []data.Column) (string, error) {
	if err := ident("table", table); err != nil {
		return "", err
	}
	if len(cols) == 0 {
		return "", errors.New("columns are required")
	}
	seen := map[string]bool{}
	var defs, pk []string
	for _, c := range cols {
		if seen[c.Name] {
			return "", fmt.Errorf("duplicate column %q", c.Name)
		}
		seen[c.Name] = true
		def, err := columnDef(d, c, true)
		if err != nil {
			return "", err
		}
		defs = append(defs, def)
		if c.Primary {
			pk = append(pk, d.Quote(c.Name))
		}
	}
	if len(pk) == 0 {
		return "", errors.New("a primary key is required")
	}
	defs = append(defs, "PRIMARY KEY ("+strings.Join(pk, ", ")+")")
	return "CREATE TABLE " + d.Quote(table) + " (\n  " + strings.Join(defs, ",\n  ") + "\n)" + d.TableOptions(), nil
}

func columnDef(d data.Dialect, c data.Column, inTable bool) (string, error) {
	if err := ident("column", c.Name); err != nil {
		return "", err
	}
	typ, err := d.ColumnType(c)
	if err != nil {
		return "", err
	}
	def := d.Quote(c.Name) + " " + typ
	if !c.Nullable || c.Primary {
		def += " NOT NULL"
	}
	if c.Unique && !c.Primary {
		def += " UNIQUE"
	}
	if c.Default != nil {
		lit, err := defaultLiteral(d, c)
		if err != nil {
			return "", err
		}
		def += " DEFAULT " + lit
	}
	if c.References != "" {
		t, col, ok := strings.Cut(c.References, ".")
		if !ok || !data.ValidIdent(t) || !data.ValidIdent(col) {
			return "", fmt.Errorf("column %s: references must be \"table.column\"", c.Name)
		}
		def += " REFERENCES " + d.Quote(t) + " (" + d.Quote(col) + ")"
		switch c.OnDelete {
		case "", "restrict":
		case "cascade":
			def += " ON DELETE CASCADE"
		case "set_null":
			if !c.Nullable {
				return "", fmt.Errorf("column %s: on_delete = \"set_null\" needs nullable = true", c.Name)
			}
			def += " ON DELETE SET NULL"
		default:
			return "", fmt.Errorf("column %s: on_delete must be restrict, cascade or set_null", c.Name)
		}
	} else if c.OnDelete != "" {
		return "", fmt.Errorf("column %s: on_delete needs references", c.Name)
	}
	if c.Primary && !inTable {
		return "", fmt.Errorf("column %s: primary keys are declared in create_table", c.Name)
	}
	return def, nil
}

func defaultLiteral(d data.Dialect, c data.Column) (string, error) {
	switch v := c.Default.(type) {
	case string:
		if v == "now" && c.Type == "timestamp" {
			return d.DefaultNow(), nil
		}
		if strings.ContainsRune(v, 0) || len(v) > 255 {
			return "", fmt.Errorf("column %s: invalid default", c.Name)
		}
		return "'" + strings.ReplaceAll(v, "'", "''") + "'", nil
	case bool:
		return d.BoolLiteral(v), nil
	case int64:
		return fmt.Sprint(v), nil
	}
	return "", fmt.Errorf("column %s: unsupported default %T", c.Name, c.Default)
}

// SplitSQL splits a script on semicolons outside quotes and comments.
func SplitSQL(script string) []string {
	var out []string
	var b strings.Builder
	var quote byte
	for i := 0; i < len(script); i++ {
		c := script[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '-' && i+1 < len(script) && script[i+1] == '-':
			for i < len(script) && script[i] != '\n' {
				i++
			}
			b.WriteByte('\n')
			continue
		case c == ';':
			if s := strings.TrimSpace(b.String()); s != "" {
				out = append(out, s)
			}
			b.Reset()
			continue
		}
		b.WriteByte(c)
	}
	if s := strings.TrimSpace(b.String()); s != "" {
		out = append(out, s)
	}
	return out
}
