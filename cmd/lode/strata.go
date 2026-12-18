package main

import (
	"context"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/strata"
)

// User-facing strings here are French until the i18n catalog lands (see SUIVI.md).

var strataName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,79}$`)

func cmdStrataNew(root string, args []string, out, errw io.Writer) int {
	if len(args) != 1 || !strataName.MatchString(args[0]) {
		fmt.Fprintln(errw, i18n.T("usage: lode strata:new <name> (lowercase letters, digits, _)"))
		return 2
	}
	id := time.Now().UTC().Format("20060102_150405") + "_" + args[0]
	dir := filepath.Join(root, strata.Dir, id)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		i18n.Fprintf(errw, "lode strata:new: %v\n", err)
		return 1
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		i18n.Fprintf(errw, "lode strata:new: %v\n", err)
		return 1
	}
	body := fmt.Sprintf("id          = %q\ndescription = \"\"\nreversible  = true\n\n# [[op]]\n# create_table = \"%s\"\n# columns = [\n#   { name = \"id\", type = \"uuid\", primary = true },\n# ]\n", id, args[0])
	f, err := os.OpenFile(filepath.Join(dir, "strata.toml"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err == nil {
		_, err = f.WriteString(body)
		err = joinClose(err, f)
	}
	if err != nil {
		i18n.Fprintf(errw, "lode strata:new: %v\n", err)
		return 1
	}
	fmt.Fprintln(out, filepath.Join(strata.Dir, id, "strata.toml"))
	return 0
}

func joinClose(err error, f *os.File) error {
	if cerr := f.Close(); err == nil {
		return cerr
	}
	return err
}

func openEngine(root string) (*strata.Engine, *config.Config, error) {
	env := envOrLocal()
	cfg, err := config.Load(root, env)
	if err != nil {
		return nil, nil, err
	}
	st, err := strata.Load(root)
	if err != nil {
		return nil, nil, err
	}
	db, err := data.Open(root, cfg.Database)
	if err != nil {
		return nil, nil, err
	}
	return &strata.Engine{DB: db, Strata: st}, cfg, nil
}

func printSteps(out io.Writer, steps []strata.Step, verb string, dry bool) {
	if len(steps) == 0 {
		fmt.Fprintln(out, i18n.T("nothing to do"))
		return
	}
	for _, s := range steps {
		if dry {
			fmt.Fprintf(out, "-- %s\n%s;\n\n", s.ID, strings.Join(s.SQL, ";\n\n"))
			continue
		}
		fmt.Fprintf(out, "%s  %s\n", verb, s.ID)
	}
}

// nonAtomic warns when strata DDL cannot be rolled back, and refuses it in
// production unless accepted.
func nonAtomic(e *strata.Engine, cfg *config.Config, accept, dry bool, errw io.Writer) bool {
	d := e.DB.Dialect()
	if dry || d.TransactionalDDL() {
		return true
	}
	if cfg.Env == config.EnvProd && !accept {
		i18n.Fprintf(errw, "lode: %s cannot roll back a stratum that fails halfway; add --accept-non-atomic to run it in production\n", d.Name())
		return false
	}
	i18n.Fprintf(errw, "lode: note: %s cannot roll back a stratum that fails halfway\n", d.Name())
	return true
}

func cmdStrataLay(root string, args []string, out, errw io.Writer) int {
	var to string
	dry, accept := false, false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--accept-non-atomic":
			accept = true
		case args[i] == "--dry-run":
			dry = true
		case args[i] == "--to" && i+1 < len(args):
			i++
			to = args[i]
		default:
			fmt.Fprintln(errw, i18n.T("usage: lode strata:lay [--to <id>] [--dry-run]"))
			return 2
		}
	}
	e, cfg, err := openEngine(root)
	if err != nil {
		i18n.Fprintf(errw, "lode strata:lay: %v\n", err)
		return 1
	}
	defer e.DB.Close()
	if !nonAtomic(e, cfg, accept, dry, errw) {
		return 1
	}
	steps, err := e.Lay(context.Background(), to, dry)
	if err == nil || len(steps) > 0 {
		printSteps(out, steps, i18n.T("laid   "), dry)
	}
	if err != nil {
		i18n.Fprintf(errw, "lode strata:lay: %v\n", err)
		return 1
	}
	return 0
}

func cmdStrataLift(root string, args []string, out, errw io.Writer) int {
	var o strata.LiftOptions
	var confirm string
	accept := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--accept-non-atomic":
			accept = true
		case args[i] == "--dry-run":
			o.DryRun = true
		case args[i] == "--batch":
			o.Batch = true
		case args[i] == "--steps" && i+1 < len(args):
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 || n > 1000 {
				fmt.Fprintln(errw, i18n.T("lode strata:lift: --steps expects an integer from 1 to 1000"))
				return 2
			}
			o.Steps = n
		case args[i] == "--confirm" && i+1 < len(args):
			i++
			confirm = args[i]
		default:
			fmt.Fprintln(errw, i18n.T("usage: lode strata:lift [--steps n | --batch] [--dry-run] [--confirm <database>]"))
			return 2
		}
	}
	e, cfg, err := openEngine(root)
	if err != nil {
		i18n.Fprintf(errw, "lode strata:lift: %v\n", err)
		return 1
	}
	defer e.DB.Close()
	ctx := context.Background()
	if cfg.Env == config.EnvProd && !o.DryRun {
		name, err := e.DatabaseName(ctx)
		if err != nil {
			i18n.Fprintf(errw, "lode strata:lift: %v\n", err)
			return 1
		}
		if confirm != name {
			i18n.Fprintf(errw, "lode strata:lift: in prod, confirm with --confirm %s\n", name)
			return 1
		}
	}
	if !nonAtomic(e, cfg, accept, o.DryRun, errw) {
		return 1
	}
	steps, err := e.Lift(ctx, o)
	if err == nil || len(steps) > 0 {
		printSteps(out, steps, i18n.T("lifted "), o.DryRun)
	}
	if err != nil {
		i18n.Fprintf(errw, "lode strata:lift: %v\n", err)
		return 1
	}
	return 0
}

func cmdStrataCore(root string, out, errw io.Writer) int {
	e, _, err := openEngine(root)
	if err != nil {
		i18n.Fprintf(errw, "lode strata:core: %v\n", err)
		return 1
	}
	defer e.DB.Close()
	st, err := e.Status(context.Background())
	if err != nil {
		i18n.Fprintf(errw, "lode strata:core: %v\n", err)
		return 1
	}
	byID := map[string]string{}
	for _, s := range e.Strata {
		byID[s.ID] = s.Checksum
	}
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, i18n.T("STRATUM\tSTATE\tBATCH\tLAID AT"))
	code := 0
	for _, s := range st {
		switch {
		case s.Missing:
			i18n.Fprintf(tw, "%s\tmissing from disk\t%d\t%s\n", s.ID, s.Applied.Batch, s.Applied.AppliedAt.Format(time.RFC3339))
			code = 1
		case s.Applied == nil:
			i18n.Fprintf(tw, "%s\tpending\t-\t-\n", s.ID)
		case s.Applied.Checksum != byID[s.ID]:
			i18n.Fprintf(tw, "%s\tchanged after laying\t%d\t%s\n", s.ID, s.Applied.Batch, s.Applied.AppliedAt.Format(time.RFC3339))
			code = 1
		default:
			i18n.Fprintf(tw, "%s\tlaid\t%d\t%s\n", s.ID, s.Applied.Batch, s.Applied.AppliedAt.Format(time.RFC3339))
		}
	}
	tw.Flush()
	return code
}

func cmdStrataSQL(root string, args []string, out, errw io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(errw, i18n.T("usage: lode strata:sql <id>"))
		return 2
	}
	cfg, err := config.Load(root, envOrLocal())
	if err != nil {
		i18n.Fprintf(errw, "lode strata:sql: %v\n", err)
		return 1
	}
	st, err := strata.Load(root)
	if err != nil {
		i18n.Fprintf(errw, "lode strata:sql: %v\n", err)
		return 1
	}
	d, err := data.DialectFor(cfg.Database.Driver)
	if err != nil {
		i18n.Fprintf(errw, "lode strata:sql: %v\n", err)
		return 1
	}
	for _, s := range st {
		if s.ID != args[0] {
			continue
		}
		plan, err := s.Compile(d)
		if err != nil {
			i18n.Fprintf(errw, "lode strata:sql: %v\n", err)
			return 1
		}
		fmt.Fprintf(out, "-- up (%s)\n%s;\n", d.Name(), strings.Join(plan.Up, ";\n\n"))
		if plan.Down != nil {
			fmt.Fprintf(out, "\n-- down\n%s;\n", strings.Join(plan.Down, ";\n\n"))
		} else {
			fmt.Fprintln(out, i18n.T("\n-- down: not reversible"))
		}
		return 0
	}
	i18n.Fprintf(errw, "lode strata:sql: unknown stratum %q\n", args[0])
	return 1
}
