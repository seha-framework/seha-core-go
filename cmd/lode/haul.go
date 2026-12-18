package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/haul"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/project"
	"github.com/seha-framework/seha-core-go/strata"
)

func cmdHaul(root, cmd string, args []string, out, errw io.Writer) int {
	switch cmd {
	case "haul":
		return cmdHaulRun(root, args, errw)
	case "haul:stratum":
		if len(args) != 0 {
			i18n.Fprintf(errw, "usage: lode haul:stratum\n")
			return 2
		}
		id := time.Now().UTC().Format("20060102_150405") + "_create_haul"
		dir := filepath.Join(root, strata.Dir, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			i18n.Fprintf(errw, "lode %s: %v\n", cmd, err)
			return 1
		}
		body := fmt.Sprintf("id          = %q\n", id) + haul.Stratum
		if err := os.WriteFile(filepath.Join(dir, "strata.toml"), []byte(body), 0o644); err != nil {
			i18n.Fprintf(errw, "lode %s: %v\n", cmd, err)
			return 1
		}
		fmt.Fprintln(out, filepath.Join(strata.Dir, id, "strata.toml"))
		return 0
	}
	cfg, err := config.Load(root, envOrLocal())
	if err != nil {
		i18n.Fprintf(errw, "lode %s: %v\n", cmd, err)
		return 1
	}
	db, err := data.Open(root, cfg.Database)
	if err != nil {
		i18n.Fprintf(errw, "lode %s: %v\n", cmd, err)
		return 1
	}
	defer db.Close()
	q, err := haul.Open(root, db)
	if err != nil {
		i18n.Fprintf(errw, "lode %s: %v\n", cmd, err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch cmd {
	case "haul:failed":
		recs, err := q.Failed(ctx, 100)
		if err != nil {
			i18n.Fprintf(errw, "lode %s: %v\n", cmd, err)
			return 1
		}
		if len(recs) == 0 {
			fmt.Fprintln(out, i18n.T("no failed job"))
			return 0
		}
		tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		fmt.Fprintln(tw, i18n.T("ID\tJOB\tATTEMPTS\tFAILED AT\tERROR"))
		for _, r := range recs {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%.80s\n", r.ID, r.Job, r.Attempts, r.UpdatedAt.UTC().Format(time.RFC3339), r.Error)
		}
		tw.Flush()
	case "haul:retry":
		id := ""
		switch {
		case len(args) == 1 && args[0] == "--all":
		case len(args) == 1:
			id = args[0]
		default:
			i18n.Fprintf(errw, "usage: lode haul:retry <id> | --all\n")
			return 2
		}
		n, err := q.Retry(ctx, id)
		if err != nil {
			i18n.Fprintf(errw, "lode %s: %v\n", cmd, err)
			return 1
		}
		i18n.Fprintf(out, "%d job(s) back in the queue\n", n)
	case "shift:list":
		if len(q.Set.Shifts) == 0 {
			fmt.Fprintln(out, i18n.T("no scheduled task (contract/shift.toml)"))
			return 0
		}
		tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		fmt.Fprintln(tw, i18n.T("SHIFT\tEVERY\tJOB\tNEXT"))
		for _, s := range q.Set.Shifts {
			n, _ := s.Next(time.Now())
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Name, s.Every, s.Job, n.Format("2006-01-02 15:04 MST"))
		}
		tw.Flush()
	case "shift":
		if len(args) != 0 {
			i18n.Fprintf(errw, "usage: lode shift\n")
			return 2
		}
		i18n.Fprintf(errw, "shift: %d scheduled task(s); Ctrl+C stops\n", len(q.Set.Shifts))
		s := q.Scheduler()
		s.Log = errw
		if err := s.Run(ctx); err != nil {
			i18n.Fprintf(errw, "lode %s: %v\n", cmd, err)
			return 1
		}
	}
	return 0
}

// cmdHaulRun builds the application and starts it as a worker: the app's main
// sees SEHA_PROCESS=haul and runs its job handlers instead of serving HTTP.
func cmdHaulRun(root string, args []string, errw io.Writer) int {
	env := os.Environ()
	if os.Getenv("SEHA_ENV") == "" {
		env = append(env, "SEHA_ENV=local")
	}
	for _, a := range args {
		switch a {
		case "--once":
			env = append(env, "SEHA_HAUL_ONCE=1")
		default:
			i18n.Fprintf(errw, "usage: lode haul [--once]\n")
			return 2
		}
	}
	m, err := project.Load(root)
	if err != nil {
		i18n.Fprintf(errw, "lode haul: %v\n", err)
		return 1
	}
	if len(m.Units) != 1 {
		i18n.Fprintf(errw, "lode haul: projects with several units are not supported yet\n")
		return 1
	}
	if err := check(root, envOrLocal()); err != nil {
		i18n.Fprintf(errw, "lode haul: start refused\n%v\n", err)
		return 1
	}
	return runUnits(root, append(env, haul.ProcessEnv+"=haul"), errw)
}
