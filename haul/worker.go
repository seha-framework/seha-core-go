package haul

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/i18n"
)

// Handler runs one job. input has already been validated against the job schema.
type Handler func(ctx context.Context, input json.RawMessage) error

// Worker claims and runs jobs.
type Worker struct {
	Q           *Queue
	Queues      []string // empty: every queue of the declared jobs
	Concurrency int
	Poll        time.Duration
	Log         io.Writer

	handlers map[string]Handler
	id       string
}

// Worker returns a worker for q.
func (q *Queue) Worker() *Worker {
	host, _ := os.Hostname()
	return &Worker{Q: q, Concurrency: 4, Poll: time.Second, Log: os.Stderr,
		handlers: map[string]Handler{}, id: fmt.Sprintf("%.40s:%d", host, os.Getpid())}
}

// Handle registers the handler of a declared job.
func (w *Worker) Handle(name string, h Handler) error {
	if w.Q.Set.Jobs[name] == nil {
		return i18n.Errorf("unknown job %q (declare it in contract/jobs.toml)", name)
	}
	if w.handlers[name] != nil {
		return i18n.Errorf("job %q has two handlers", name)
	}
	w.handlers[name] = h
	return nil
}

func (w *Worker) queues() []string {
	if len(w.Queues) > 0 {
		return w.Queues
	}
	seen := map[string]bool{}
	var out []string
	for _, j := range w.Q.Set.Jobs {
		if !seen[j.Queue] {
			seen[j.Queue] = true
			out = append(out, j.Queue)
		}
	}
	sort.Strings(out)
	return out
}

// Check refuses to start when a job of the served queues has no handler.
func (w *Worker) Check() error {
	serve := map[string]bool{}
	for _, q := range w.queues() {
		serve[q] = true
	}
	var errs []error
	for _, n := range w.Q.Set.Names() {
		if serve[w.Q.Set.Jobs[n].Queue] && w.handlers[n] == nil {
			errs = append(errs, i18n.Errorf("job %s has no handler", n))
		}
	}
	return errors.Join(errs...)
}

type claimed struct {
	id, job string
	input   string
	attempt int
}

// Run claims jobs until ctx ends, then waits for running jobs.
func (w *Worker) Run(ctx context.Context) error {
	if err := w.Check(); err != nil {
		return err
	}
	if w.Concurrency < 1 {
		w.Concurrency = 1
	}
	if w.Poll <= 0 {
		w.Poll = time.Second
	}
	slots := make(chan struct{}, w.Concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	tick := time.NewTicker(w.Poll)
	defer tick.Stop()
	for {
		if err := w.reap(ctx); err != nil && ctx.Err() == nil {
			i18n.Fprintf(w.Log, "haul: %v\n", err)
		}
		for free := cap(slots) - len(slots); free > 0 && ctx.Err() == nil; {
			jobs, err := w.claim(ctx, free)
			if err != nil {
				if ctx.Err() == nil {
					i18n.Fprintf(w.Log, "haul: %v\n", err)
				}
				break
			}
			if len(jobs) == 0 {
				break
			}
			for _, c := range jobs {
				slots <- struct{}{}
				wg.Add(1)
				go func(c claimed) {
					defer func() { <-slots; wg.Done() }()
					w.run(ctx, c)
				}(c)
			}
			free = cap(slots) - len(slots)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// RunOnce claims and runs the jobs that are due, then returns.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	if err := w.Check(); err != nil {
		return 0, err
	}
	n := 0
	for {
		jobs, err := w.claim(ctx, 16)
		if err != nil || len(jobs) == 0 {
			return n, err
		}
		for _, c := range jobs {
			w.run(ctx, c)
			n++
		}
	}
}

// claim reserves up to n due jobs. The UPDATE ... WHERE status = 'ready'
// succeeds for exactly one worker per job, on every engine.
func (w *Worker) claim(ctx context.Context, n int) ([]claimed, error) {
	now := w.Q.now()
	var out []claimed
	for _, queue := range w.queues() {
		var cand []claimed
		err := w.Q.DB.All(ctx, data.SQL(`SELECT "id", "job", "input", "attempts" FROM "seha_haul"
			WHERE "status" = 'ready' AND "queue" = ? AND "run_at" <= ? ORDER BY "run_at", "id" LIMIT ?`, queue, now, n-len(out)), func(r *data.Rows) error {
			var c claimed
			if err := r.Scan(&c.id, &c.job, &c.input, &c.attempt); err != nil {
				return err
			}
			cand = append(cand, c)
			return nil
		})
		if err != nil {
			return out, err
		}
		for _, c := range cand {
			j := w.Q.Set.Jobs[c.job]
			if j == nil {
				continue // declaration removed: left in place for lode haul:failed after review
			}
			res, err := w.Q.DB.Exec(ctx, data.SQL(`UPDATE "seha_haul" SET "status" = 'running', "attempts" = "attempts" + 1,
				"locked_by" = ?, "locked_until" = ?, "updated_at" = ? WHERE "id" = ? AND "status" = 'ready'`,
				w.id, now.Add(j.Timeout+30*time.Second), now, c.id))
			if err != nil {
				return out, err
			}
			if k, _ := res.RowsAffected(); k == 1 {
				c.attempt++
				out = append(out, c)
			}
		}
		if len(out) >= n {
			break
		}
	}
	return out, nil
}

func (w *Worker) run(ctx context.Context, c claimed) {
	j := w.Q.Set.Jobs[c.job]
	jctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), j.Timeout)
	start := time.Now()
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("panic: %v", p)
			}
		}()
		return w.handlers[c.job](jctx, json.RawMessage(c.input))
	}()
	if err == nil && jctx.Err() != nil {
		err = jctx.Err()
	}
	cancel()
	// Bookkeeping uses its own deadline: a stopping worker still records the outcome.
	bctx, bcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer bcancel()
	now := w.Q.now()
	if err == nil {
		_, derr := w.Q.DB.Exec(bctx, data.SQL(`DELETE FROM "seha_haul" WHERE "id" = ? AND "locked_by" = ?`, c.id, w.id))
		if derr != nil {
			i18n.Fprintf(w.Log, "haul: %v\n", derr)
		}
		i18n.Fprintf(w.Log, "haul: %s %s done in %s\n", c.job, c.id, time.Since(start).Round(time.Millisecond))
		return
	}
	msg := err.Error()
	if utf8.RuneCountInString(msg) > 1000 {
		msg = string([]rune(msg)[:1000])
	}
	var uerr error
	if c.attempt >= j.Attempts {
		_, uerr = w.Q.DB.Exec(bctx, data.SQL(`UPDATE "seha_haul" SET "status" = 'failed', "last_error" = ?, "locked_by" = NULL,
			"locked_until" = NULL, "updated_at" = ? WHERE "id" = ? AND "locked_by" = ?`, msg, now, c.id, w.id))
		i18n.Fprintf(w.Log, "haul: %s %s failed after %d attempts: %s\n", c.job, c.id, c.attempt, msg)
	} else {
		wait := j.Backoff << uint(min(c.attempt-1, 20))
		if wait > time.Hour || wait <= 0 {
			wait = time.Hour
		}
		_, uerr = w.Q.DB.Exec(bctx, data.SQL(`UPDATE "seha_haul" SET "status" = 'ready', "last_error" = ?, "locked_by" = NULL,
			"locked_until" = NULL, "run_at" = ?, "updated_at" = ? WHERE "id" = ? AND "locked_by" = ?`, msg, now.Add(wait), now, c.id, w.id))
		i18n.Fprintf(w.Log, "haul: %s %s attempt %d failed, retry in %s: %s\n", c.job, c.id, c.attempt, wait, msg)
	}
	if uerr != nil {
		i18n.Fprintf(w.Log, "haul: %v\n", uerr)
	}
}

// reap releases jobs whose worker stopped without recording an outcome.
func (w *Worker) reap(ctx context.Context) error {
	now := w.Q.now()
	if _, err := w.Q.DB.Exec(ctx, data.SQL(`UPDATE "seha_haul" SET "status" = 'failed', "last_error" = 'worker stopped while running the job',
		"locked_by" = NULL, "locked_until" = NULL, "updated_at" = ? WHERE "status" = 'running' AND "locked_until" < ? AND "attempts" >= "max_attempts"`, now, now)); err != nil {
		return err
	}
	_, err := w.Q.DB.Exec(ctx, data.SQL(`UPDATE "seha_haul" SET "status" = 'ready', "last_error" = 'worker stopped while running the job',
		"locked_by" = NULL, "locked_until" = NULL, "updated_at" = ? WHERE "status" = 'running' AND "locked_until" < ?`, now, now))
	return err
}

// ProcessEnv is set to "haul" by `lode haul`: the application then runs its
// workers instead of serving HTTP.
const ProcessEnv = "SEHA_PROCESS"

// WorkerMode reports whether the process was started by `lode haul`.
func WorkerMode() bool { return os.Getenv(ProcessEnv) == "haul" }

// Serve runs w the way `lode haul` asked: once, or until ctx ends.
func (w *Worker) Serve(ctx context.Context) error {
	if os.Getenv("SEHA_HAUL_ONCE") == "1" {
		n, err := w.RunOnce(ctx)
		if err == nil {
			i18n.Fprintf(w.Log, "haul: %d job(s) run\n", n)
		}
		return err
	}
	i18n.Fprintf(w.Log, "haul: worker started, queues %v; Ctrl+C stops\n", w.queues())
	return w.Run(ctx)
}
