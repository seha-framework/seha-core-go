// Package seed loads deposits (data/deposits) and ores (data/ore) and inserts
// the records they describe.
package seed

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	mrand "math/rand/v2"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/seha-framework/seha-core-go/data"
)

// Ore is a factory: one generator expression per column.
type Ore struct {
	Name   string            `toml:"-"`
	Model  string            `toml:"model"`
	Table  string            `toml:"table"`
	Fields map[string]string `toml:"fields"`
	gens   []field
}

// Produce asks for count generated rows of an ore.
type Produce struct {
	Ore   string `toml:"ore"`
	Count int    `toml:"count"`
}

// Record is a fixed row.
type Record struct {
	Table  string         `toml:"table"`
	Values map[string]any `toml:"values"`
}

// Deposit is one file of data/deposits.
type Deposit struct {
	Name      string    `toml:"-"`
	Reference bool      `toml:"reference"`
	Depends   []string  `toml:"depends"`
	Records   []Record  `toml:"records"`
	Produce   []Produce `toml:"produce"`
}

// Set is every deposit and ore of a project.
type Set struct {
	Deposits map[string]*Deposit
	Ores     map[string]*Ore
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

func decode(b []byte, v any) error {
	md, err := toml.NewDecoder(bytes.NewReader(b)).Decode(v)
	if err != nil {
		return err
	}
	if u := md.Undecoded(); len(u) > 0 {
		// values of fixed records are free-form maps
		for _, k := range u {
			if len(k) < 1 || k[0] != "records" {
				return fmt.Errorf("unknown key %q", k.String())
			}
		}
	}
	return nil
}

func readDir(fsys fs.FS, dir string, fn func(name string, b []byte) error) error {
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, ".") {
			continue
		}
		base, ok := strings.CutSuffix(n, ".toml")
		if !ok || !e.Type().IsRegular() || !nameRe.MatchString(base) {
			return fmt.Errorf("%s/%s: expected <name>.toml", dir, n)
		}
		b, err := fs.ReadFile(fsys, path.Join(dir, n))
		if err != nil {
			return err
		}
		if err := fn(base, b); err != nil {
			return fmt.Errorf("%s/%s: %w", dir, n, err)
		}
	}
	return nil
}

// Load reads and validates data/deposits and data/ore under root.
func Load(root string) (*Set, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	fsys := r.FS()
	s := &Set{Deposits: map[string]*Deposit{}, Ores: map[string]*Ore{}}
	err = readDir(fsys, "data/ore", func(name string, b []byte) error {
		o := &Ore{Name: name}
		if err := decode(b, o); err != nil {
			return err
		}
		if !data.ValidIdent(o.Table) {
			return fmt.Errorf("table %q is invalid or missing", o.Table)
		}
		if len(o.Fields) == 0 {
			return errors.New("no fields")
		}
		keys := make([]string, 0, len(o.Fields))
		for k := range o.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !data.ValidIdent(k) {
				return fmt.Errorf("invalid column %q", k)
			}
			g, err := parse(o.Fields[k])
			if err != nil {
				return fmt.Errorf("field %s: %w", k, err)
			}
			if g.fn == "same" && o.Fields[g.args[0]] == "" {
				return fmt.Errorf("field %s: same(%s) refers to an unknown field", k, g.args[0])
			}
			o.gens = append(o.gens, field{name: k, gen: g})
		}
		s.Ores[name] = o
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = readDir(fsys, "data/deposits", func(name string, b []byte) error {
		d := &Deposit{Name: name}
		if err := decode(b, d); err != nil {
			return err
		}
		for _, rec := range d.Records {
			if !data.ValidIdent(rec.Table) || len(rec.Values) == 0 {
				return fmt.Errorf("record: invalid table %q or no values", rec.Table)
			}
			for k := range rec.Values {
				if !data.ValidIdent(k) {
					return fmt.Errorf("record: invalid column %q", k)
				}
			}
		}
		for _, p := range d.Produce {
			if s.Ores[p.Ore] == nil {
				return fmt.Errorf("unknown ore %q", p.Ore)
			}
			if p.Count < 1 || p.Count > 100000 {
				return fmt.Errorf("produce %s: count must be 1 to 100000", p.Ore)
			}
			if d.Reference {
				return errors.New("a reference deposit cannot produce generated rows")
			}
		}
		s.Deposits[name] = d
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, d := range s.Deposits {
		for _, dep := range d.Depends {
			if s.Deposits[dep] == nil {
				return nil, fmt.Errorf("deposit %s depends on unknown %q", d.Name, dep)
			}
		}
	}
	return s, nil
}

// Order returns the deposits needed for targets (all if empty), dependencies first.
func (s *Set) Order(targets []string) ([]*Deposit, error) {
	if len(targets) == 0 {
		for n := range s.Deposits {
			targets = append(targets, n)
		}
		sort.Strings(targets)
	}
	var out []*Deposit
	state := map[string]int{} // 1 visiting, 2 done
	var visit func(string) error
	visit = func(n string) error {
		d := s.Deposits[n]
		if d == nil {
			return fmt.Errorf("unknown deposit %q", n)
		}
		switch state[n] {
		case 1:
			return fmt.Errorf("dependency cycle through %q", n)
		case 2:
			return nil
		}
		state[n] = 1
		deps := append([]string(nil), d.Depends...)
		sort.Strings(deps)
		for _, dep := range deps {
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[n] = 2
		out = append(out, d)
		return nil
	}
	for _, t := range targets {
		if err := visit(t); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Hasher hashes generated passwords; auth/password satisfies it.
type Hasher interface {
	Hash(pw string) (string, error)
}

// Options controls Run.
type Options struct {
	Seed   uint64
	Prod   bool // only reference deposits are allowed
	Hasher Hasher
	Now    time.Time
}

// Result counts inserted rows per deposit.
type Result struct {
	Deposit string
	Rows    int
}

// Run inserts the deposits in one transaction.
func (s *Set) Run(ctx context.Context, db *data.DB, deps []*Deposit, o Options) ([]Result, error) {
	if o.Prod {
		for _, d := range deps {
			if !d.Reference {
				return nil, fmt.Errorf("deposit %s is not a reference deposit and is refused in prod", d.Name)
			}
		}
	}
	if o.Now.IsZero() {
		o.Now = time.Now().UTC()
	}
	if o.Seed == 0 {
		var b [8]byte
		rand.Read(b[:])
		o.Seed = binary.LittleEndian.Uint64(b[:])
	}
	g := &genCtx{rng: mrand.New(mrand.NewPCG(o.Seed, o.Seed^0x5e4a)), now: o.Now, hasher: o.Hasher}
	var res []Result
	err := db.Tx(ctx, func(tx *data.Tx) error {
		for _, d := range deps {
			n := 0
			for _, rec := range d.Records {
				if err := insert(ctx, tx, rec.Table, rec.Values); err != nil {
					return fmt.Errorf("%s: %w", d.Name, err)
				}
				n++
			}
			for _, p := range d.Produce {
				ore := s.Ores[p.Ore]
				for range p.Count {
					row, err := g.row(ore)
					if err != nil {
						return fmt.Errorf("%s/%s: %w", d.Name, ore.Name, err)
					}
					if err := insert(ctx, tx, ore.Table, row); err != nil {
						return fmt.Errorf("%s/%s: %w", d.Name, ore.Name, err)
					}
					n++
				}
			}
			res = append(res, Result{Deposit: d.Name, Rows: n})
		}
		return nil
	})
	return res, err
}

func insert(ctx context.Context, tx *data.Tx, table string, values map[string]any) error {
	cols := make([]string, 0, len(values))
	for k := range values {
		cols = append(cols, k)
	}
	t := data.DefineTable(table, cols...) // identifiers validated by Load
	_, err := tx.Exec(ctx, t.Insert(values))
	return err
}

// ── generators ────────────────────────────────────────────────────────────

type gen struct {
	fn   string
	args []string
	sub  *gen
}

type field struct {
	name string
	gen  gen
}

var callRe = regexp.MustCompile(`^([a-z_0-9]+)\((.*)\)$`)

var arity = map[string][2]int{
	"uuid7": {0, 0}, "email": {0, 0}, "name": {0, 0}, "now": {0, 0},
	"int": {2, 2}, "pick": {1, 50}, "date_between": {2, 2},
	"random": {1, 1}, "argon2id": {1, 1}, "same": {1, 1}, "text": {1, 1}, "bool": {0, 0},
}

func parse(expr string) (gen, error) {
	expr = strings.TrimSpace(expr)
	if expr == "now" {
		return gen{fn: "now"}, nil
	}
	m := callRe.FindStringSubmatch(expr)
	if m == nil {
		return gen{}, fmt.Errorf("invalid generator %q", expr)
	}
	g := gen{fn: m[1]}
	ar, ok := arity[g.fn]
	if !ok {
		return gen{}, fmt.Errorf("unknown generator %q", g.fn)
	}
	inner := strings.TrimSpace(m[2])
	if g.fn == "argon2id" {
		sub, err := parse(inner)
		if err != nil {
			return gen{}, err
		}
		g.sub = &sub
		return g, nil
	}
	if inner != "" {
		for _, a := range strings.Split(inner, ",") {
			g.args = append(g.args, strings.Trim(strings.TrimSpace(a), `"'`))
		}
	}
	if len(g.args) < ar[0] || len(g.args) > ar[1] {
		return gen{}, fmt.Errorf("%s expects %d to %d arguments", g.fn, ar[0], ar[1])
	}
	switch g.fn {
	case "int":
		a, err1 := strconv.Atoi(g.args[0])
		b, err2 := strconv.Atoi(g.args[1])
		if err1 != nil || err2 != nil || a > b {
			return gen{}, errors.New("int(a, b) expects integers with a <= b")
		}
	case "random":
		n, err := strconv.Atoi(g.args[0])
		if err != nil || n < 8 || n > 128 {
			return gen{}, errors.New("random(n) expects 8 to 128")
		}
	case "date_between":
		for _, a := range g.args {
			if _, err := offset(a); err != nil {
				return gen{}, err
			}
		}
	case "same":
		if !data.ValidIdent(g.args[0]) {
			return gen{}, errors.New("same(field) expects a field name")
		}
	}
	return g, nil
}

// offset parses "now" or a signed duration in days ("-365d").
func offset(s string) (time.Duration, error) {
	if s == "now" {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
	if err != nil || !strings.HasSuffix(s, "d") || n < -36500 || n > 36500 {
		return 0, fmt.Errorf("invalid date offset %q (use now or ±Nd)", s)
	}
	return time.Duration(n) * 24 * time.Hour, nil
}

type genCtx struct {
	rng    *mrand.Rand
	now    time.Time
	hasher Hasher
	serial int
}

var (
	firstNames = []string{"ada", "alan", "grace", "linus", "margaret", "ken", "barbara", "dennis", "frances", "edsger", "radia", "niklaus"}
	lastNames  = []string{"lovelace", "turing", "hopper", "torvalds", "hamilton", "thompson", "liskov", "ritchie", "allen", "dijkstra", "perlman", "wirth"}
)

func (c *genCtx) row(o *Ore) (map[string]any, error) {
	c.serial++
	row := map[string]any{}
	var deferred []field
	for _, f := range o.gens {
		if f.gen.fn == "same" {
			deferred = append(deferred, f)
			continue
		}
		v, err := c.eval(f.gen)
		if err != nil {
			return nil, err
		}
		row[f.name] = v
	}
	for _, f := range deferred {
		row[f.name] = row[f.gen.args[0]]
	}
	return row, nil
}

func (c *genCtx) eval(g gen) (any, error) {
	switch g.fn {
	case "now":
		return c.now, nil
	case "uuid7":
		var b [16]byte
		binary.BigEndian.PutUint64(b[:8], uint64(c.now.UnixMilli())<<16)
		binary.BigEndian.PutUint64(b[8:], c.rng.Uint64())
		binary.BigEndian.PutUint16(b[6:8], uint16(c.rng.Uint32()))
		b[6] = b[6]&0x0f | 0x70
		b[8] = b[8]&0x3f | 0x80
		h := hex.EncodeToString(b[:])
		return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
	case "name":
		return firstNames[c.rng.IntN(len(firstNames))] + " " + lastNames[c.rng.IntN(len(lastNames))], nil
	case "email":
		// example.org is reserved (RFC 2606): generated addresses never reach anyone.
		return fmt.Sprintf("%s.%s%d@example.org", firstNames[c.rng.IntN(len(firstNames))], lastNames[c.rng.IntN(len(lastNames))], c.serial), nil
	case "int":
		a, _ := strconv.Atoi(g.args[0])
		b, _ := strconv.Atoi(g.args[1])
		return a + c.rng.IntN(b-a+1), nil
	case "bool":
		return c.rng.IntN(2) == 1, nil
	case "pick":
		return g.args[c.rng.IntN(len(g.args))], nil
	case "text":
		return g.args[0], nil
	case "date_between":
		a, _ := offset(g.args[0])
		b, _ := offset(g.args[1])
		if b < a {
			a, b = b, a
		}
		span := int64(b - a)
		d := a
		if span > 0 {
			d += time.Duration(c.rng.Int64N(span))
		}
		return c.now.Add(d).Truncate(time.Second), nil
	case "random":
		n, _ := strconv.Atoi(g.args[0])
		const alphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[c.rng.IntN(len(alphabet))]
		}
		return string(b), nil
	case "argon2id":
		if c.hasher == nil {
			return nil, errors.New("argon2id() needs a password hasher")
		}
		v, err := c.eval(*g.sub)
		if err != nil {
			return nil, err
		}
		s, ok := v.(string)
		if !ok {
			return nil, errors.New("argon2id() expects a string")
		}
		return c.hasher.Hash(s)
	}
	return nil, fmt.Errorf("generator %q cannot be evaluated here", g.fn)
}
