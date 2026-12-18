// Command lode is the local CLI of a SEHA project (Go).
//
// Exit codes: 0 success, 1 failure, 2 wrong usage or command not shipped.
package main

import (
	"errors"
	"fmt"
	"github.com/seha-framework/seha-core-go/haul"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/seha-framework/seha-core-go/auth/keys"
	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/cut"
	"github.com/seha-framework/seha-core-go/matcho"
	"github.com/seha-framework/seha-core-go/strata"
	"github.com/seha-framework/seha-core-go/vault"
)

var version = "0.1.1-dev"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errw io.Writer) int {
	if root, err := findRoot(); err == nil {
		i18n.SetLocale(i18n.Project(root))
	} else {
		i18n.SetLocale(i18n.System())
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		usage(out)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	root, err := findRoot()
	if err != nil && args[0] != "version" {
		i18n.Fprintf(errw, "lode: %v\n", err)
		return 1
	}
	if args[0] != "version" && !strings.HasPrefix(args[0], "vault:") {
		if _, err := vault.Apply(root, envOrLocal() == config.EnvLocal); err != nil {
			i18n.Fprintf(errw, "lode: %v\n", err)
			return 1
		}
	}
	switch args[0] {
	case "version":
		fmt.Fprintf(out, "lode %s (seha-core-go)\n", version)
		return 0
	case "run":
		return cmdRun(root, args[1:], errw)
	case "routes":
		return cmdRoutes(root, out, errw)
	case "contract:check":
		return cmdCheck(root, args[1:], out, errw)
	case "keys:rotate":
		return cmdRotate(root, out, errw)
	case "vault:seal":
		return cmdVaultSeal(root, args[1:], out, errw)
	case "vault:open":
		return cmdVaultOpen(root, args[1:], out, errw)
	case "vault:rotate":
		return cmdVaultRotate(root, args[1:], out, errw)
	case "assay":
		return cmdAssay(root, args[1:], out, errw)
	case "cut":
		return cmdCut(root, args[1:], out, errw)
	case "sift":
		return cmdSift(root, args[1:], out, errw)
	case "contract:emit":
		return cmdEmit(root, args[1:], out, errw)
	case "deposit":
		return cmdDeposit(root, args[1:], out, errw)
	case "account:new":
		return cmdAccountNew(root, args[1:], out, errw)
	case "haul", "haul:failed", "haul:retry", "haul:stratum", "shift", "shift:list":
		return cmdHaul(root, args[0], args[1:], out, errw)
	case "quarry":
		return cmdQuarry(root, args[1:], out, errw)
	case "db:create":
		return cmdDBCreate(root, out, errw)
	case "strata:new":
		return cmdStrataNew(root, args[1:], out, errw)
	case "strata:lay":
		return cmdStrataLay(root, args[1:], out, errw)
	case "strata:lift":
		return cmdStrataLift(root, args[1:], out, errw)
	case "strata:core":
		if len(args) > 1 {
			fmt.Fprintln(errw, i18n.T("usage: lode strata:core"))
			return 2
		}
		return cmdStrataCore(root, out, errw)
	case "strata:sql":
		return cmdStrataSQL(root, args[1:], out, errw)
	}
	i18n.Fprintf(errw, "lode: unknown command %q\n", args[0])
	return 2
}

func usage(w io.Writer) {
	i18n.Fprintf(w, `lode %s — local SEHA CLI

  lode run [--port N]           local server (SEHA_ENV=local by default)
  lode routes                   routes and their access level
  lode contract:check [--env E] checks config and contract (default: local, test, prod)
  lode contract:emit [--openapi] [--ts] [--check]
                                writes contract/emitted/openapi.json and client.d.ts
  lode vault:seal NAME [--remove] secret read without echo, encrypted in config/vault.sealed
  lode vault:open [NAME]        secret names, or the value of one secret
  lode vault:rotate             new vault key, secrets re-encrypted
  lode assay [--offline] [--strict]
                                audit: contract, config, SQL, secrets, dependencies, crypto
  lode cut route <id> --method M --path P --access A [...]
                                adds a route, its schemas and its handler
  lode cut handler <id>         creates the handler of an existing route
  lode cut page <id> --path P --access A [...]
                                adds a page: route, schemas, handler and view
  lode cut model <name> --field name:type[:option...] [...]
                                declares a model, its first stratum and its Go code
  lode cut controller <resource> [--model m] [--page] [...]
                                adds a resource, its controller and its views
  lode cut gallery <model>      administration pages of a model (matcho views)
  lode sift [--all]             empties var/cache (and var/tmp with --all)
  lode keys:rotate              new signing key; removes keys replaced more than 2 h ago
  lode strata:new <name>        new stratum in data/strata/
  lode strata:lay [--to id] [--dry-run]
                                lays pending strata
  lode strata:lift [--steps n | --batch] [--dry-run] [--confirm database]
                                lifts the last strata
  lode strata:core              state of the strata
  lode strata:sql <id>          generated SQL, not executed
  lode deposit [name...] [--seed N]
                                inserts the data of data/deposits (prod: reference data only)
  lode account:new --email E [--scopes a,b]
                                creates an account (password read without echo)
  lode db:create                creates the database when missing (MySQL; refused in prod)
  lode quarry [--port N]        database console on 127.0.0.1 (refused in prod)
  lode haul [--once]            run the jobs of contract/jobs.toml (worker)
  lode haul:failed              failed jobs
  lode haul:retry <id> | --all  put failed jobs back in the queue
  lode haul:stratum             stratum that creates the job tables
  lode shift                    send the jobs of contract/shift.toml when due
  lode shift:list               scheduled tasks and their next slot
  lode version
`, version)
}

// findRoot walks up to the directory that holds seha.toml.
func findRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if fi, err := os.Stat(filepath.Join(dir, "seha.toml")); err == nil && fi.Mode().IsRegular() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", i18n.New("seha.toml not found: run lode from a SEHA project")
		}
		dir = parent
	}
}

func cmdRun(root string, args []string, errw io.Writer) int {
	env := os.Environ()
	if os.Getenv("SEHA_ENV") == "" {
		env = append(env, "SEHA_ENV=local")
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--port":
			if i+1 >= len(args) {
				fmt.Fprintln(errw, i18n.T("lode run: --port without a value"))
				return 2
			}
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n < 1 || n > 65535 {
				i18n.Fprintf(errw, "lode run: invalid port %q\n", args[i+1])
				return 2
			}
			env = append(env, "SEHA_PORT="+strconv.Itoa(n))
			i++
		default:
			i18n.Fprintf(errw, "lode run: unexpected argument %q\n", args[i])
			return 2
		}
	}

	// Check first, so contract errors are readable before compiling.
	e := os.Getenv("SEHA_ENV")
	if e == "" {
		e = config.EnvLocal
	}
	if err := check(root, e); err != nil {
		i18n.Fprintf(errw, "lode run: start refused\n%v\n", err)
		return 1
	}
	// Local only: the first signing key is created automatically.
	if e == config.EnvLocal {
		dir, err := keyDir(root, e)
		if err != nil {
			i18n.Fprintf(errw, "lode run: %v\n", err)
			return 1
		}
		if _, err := keys.Load(dir); errors.Is(err, keys.ErrNoKey) {
			kid, _, err := keys.Rotate(dir, time.Now())
			if err != nil {
				i18n.Fprintf(errw, "lode run: %v\n", err)
				return 1
			}
			i18n.Fprintf(errw, "lode: signing key created (%s)\n", kid)
		}
	}

	return runUnits(root, env, errw)
}

func envOrLocal() string {
	if e := os.Getenv("SEHA_ENV"); e != "" {
		return e
	}
	return config.EnvLocal
}

func keyDir(root, env string) (string, error) {
	cfg, err := config.Load(root, env)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(cfg.Tokens.KeyDir) {
		return cfg.Tokens.KeyDir, nil
	}
	return filepath.Join(root, cfg.Tokens.KeyDir), nil
}

func cmdRotate(root string, out, errw io.Writer) int {
	dir, err := keyDir(root, envOrLocal())
	if err != nil {
		i18n.Fprintf(errw, "lode keys:rotate: %v\n", err)
		return 1
	}
	kid, removed, err := keys.Rotate(dir, time.Now())
	if err != nil {
		i18n.Fprintf(errw, "lode keys:rotate: %v\n", err)
		return 1
	}
	i18n.Fprintf(out, "active key   %s\n", kid)
	for _, r := range removed {
		i18n.Fprintf(out, "removed key  %s\n", r)
	}
	fmt.Fprintln(out, i18n.T("restart the server to load the new key"))
	return 0
}

func check(root, env string) error {
	_, cerr := config.Load(root, env)
	c, rerr := contract.Load(root)
	if rerr == nil {
		rerr = staleModels(root, c)
	}
	_, herr := haul.Load(root)
	return errors.Join(cerr, rerr, herr)
}

// staleModels refuses generated model code that no longer matches its model,
// and models that disagree with the tables the strata build.
func staleModels(root string, c *contract.Contract) error {
	if len(c.Models) == 0 {
		return nil
	}
	if stale := cut.StaleModels(root, c.Models); len(stale) > 0 {
		sort.Strings(stale)
		return i18n.Errorf("generated model code is out of date: %s (run ./lode cut model <name> --sync)", strings.Join(stale, ", "))
	}
	all, err := strata.Load(root)
	if err != nil {
		return err
	}
	return c.Models.CheckStrata(all)
}

func cmdCheck(root string, args []string, out, errw io.Writer) int {
	envs := []string{config.EnvLocal, config.EnvTest, config.EnvProd}
	if len(args) == 2 && args[0] == "--env" {
		envs = []string{args[1]}
	} else if len(args) != 0 {
		fmt.Fprintln(errw, i18n.T("usage: lode contract:check [--env local|test|prod]"))
		return 2
	}
	failed := false
	c, err := contract.Load(root)
	if err == nil {
		_, err = matcho.LoadProject(root, c)
	}
	if err == nil {
		err = staleModels(root, c)
	}
	if err != nil {
		i18n.Fprintf(out, "contract    FAILED\n%s\n", indent(err))
		failed = true
	} else {
		fmt.Fprintln(out, i18n.T("contract    ok"))
	}
	for _, e := range envs {
		if _, err := config.Load(root, e); err != nil {
			i18n.Fprintf(out, "config %-5s FAILED\n%s\n", e, indent(err))
			failed = true
		} else {
			fmt.Fprintf(out, "config %-5s ok\n", e)
		}
	}
	if failed {
		return 1
	}
	return 0
}

func indent(err error) string {
	return "  " + strings.ReplaceAll(err.Error(), "\n", "\n  ")
}

func cmdRoutes(root string, out, errw io.Writer) int {
	c, err := contract.Load(root)
	if err != nil {
		i18n.Fprintf(errw, "lode routes:\n%s\n", indent(err))
		return 1
	}
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, i18n.T("ID\tMETHOD\tPATH\tACCESS\tRATE"))
	for _, r := range c.Routes {
		access := r.Access
		if r.Access == contract.AccessScope {
			access += " " + strings.Join(r.Scopes, ",")
		}
		rate := "-"
		if r.Rate != nil {
			rate = r.Rate.String()
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.Method, r.Path, access, rate)
	}
	tw.Flush()
	return 0
}
