package haul

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/strata"
)

const inputSchema = `{"type":"object","additionalProperties":false,"required":["to"],"properties":{"to":{"type":"string","format":"email"},"n":{"type":"integer"}}}`

func project(t *testing.T, jobs, shifts string) string {
	t.Helper()
	root := t.TempDir()
	write := func(p, body string) {
		p = filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("contract/jobs/mail.json", inputSchema)
	write("contract/jobs.toml", jobs)
	if shifts != "" {
		write("contract/shift.toml", shifts)
	}
	id := "20261217_120000_create_haul"
	write(filepath.Join(strata.Dir, id, "strata.toml"), fmt.Sprintf("id = %q\n", id)+Stratum)
	return root
}

const jobsToml = `
[[job]]
name = "mail.welcome"
input = "jobs/mail.json"
attempts = 2
backoff = "1m"
timeout = "5s"
`

func open(t *testing.T, root, driver string) *Queue {
	t.Helper()
	c := config.Database{Driver: "sqlite", URL: "sqlite:var/h.sqlite"}
	if driver == "mysql" {
		u := os.Getenv("SEHA_TEST_MYSQL_URL")
		if u == "" {
			t.Skip("SEHA_TEST_MYSQL_URL not set")
		}
		c = config.Database{Driver: "mysql", URL: u}
	}
	db, err := data.Open(root, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if driver == "mysql" {
		conn, _ := db.Conn(ctx)
		conn.ExecContext(ctx, `DROP TABLE IF EXISTS seha_haul, seha_shift, seha_strata`)
		conn.Close()
	}
	st, err := strata.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&strata.Engine{DB: db, Strata: st}).Lay(ctx, "", false); err != nil {
		t.Fatal(err)
	}
	q, err := Open(root, db)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestDeclarations(t *testing.T) {
	bad := map[string]string{
		"name":     "[[job]]\nname = \"Mail\"\ninput = \"jobs/mail.json\"\n",
		"input":    "[[job]]\nname = \"a.b\"\n",
		"missing":  "[[job]]\nname = \"a.b\"\ninput = \"jobs/none.json\"\n",
		"escape":   "[[job]]\nname = \"a.b\"\ninput = \"../secret.json\"\n",
		"attempts": "[[job]]\nname = \"a.b\"\ninput = \"jobs/mail.json\"\nattempts = 0\n",
		"timeout":  "[[job]]\nname = \"a.b\"\ninput = \"jobs/mail.json\"\ntimeout = \"2h\"\n",
		"unknown":  "[[job]]\nname = \"a.b\"\ninput = \"jobs/mail.json\"\nretries = 3\n",
		"dup":      jobsToml + jobsToml,
	}
	for name, body := range bad {
		if _, err := Load(project(t, body, "")); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	badShift := map[string]string{
		"zone":     "[[shift]]\nname = \"r.d\"\nevery = \"0 6 * * *\"\njob = \"mail.welcome\"\ninput = { to = \"a@b.c\" }\n",
		"local":    "[[shift]]\nname = \"r.d\"\nevery = \"0 6 * * *\"\nzone = \"Local\"\njob = \"mail.welcome\"\ninput = { to = \"a@b.c\" }\n",
		"cron":     "[[shift]]\nname = \"r.d\"\nevery = \"0 25 * * *\"\nzone = \"UTC\"\njob = \"mail.welcome\"\ninput = { to = \"a@b.c\" }\n",
		"never":    "[[shift]]\nname = \"r.d\"\nevery = \"0 6 30 2 *\"\nzone = \"UTC\"\njob = \"mail.welcome\"\ninput = { to = \"a@b.c\" }\n",
		"job":      "[[shift]]\nname = \"r.d\"\nevery = \"0 6 * * *\"\nzone = \"UTC\"\njob = \"nope\"\n",
		"input":    "[[shift]]\nname = \"r.d\"\nevery = \"0 6 * * *\"\nzone = \"UTC\"\njob = \"mail.welcome\"\ninput = { to = 3 }\n",
		"no-input": "[[shift]]\nname = \"r.d\"\nevery = \"0 6 * * *\"\nzone = \"UTC\"\njob = \"mail.welcome\"\n",
	}
	for name, body := range badShift {
		if _, err := Load(project(t, jobsToml, body)); err == nil {
			t.Errorf("shift %s accepted", name)
		}
	}
	set, err := Load(project(t, jobsToml, "[[shift]]\nname = \"r.d\"\nevery = \"30 6 * * 1-5\"\nzone = \"Europe/Paris\"\njob = \"mail.welcome\"\ninput = { to = \"a@b.c\", n = 2 }\n"))
	if err != nil {
		t.Fatal(err)
	}
	j := set.Jobs["mail.welcome"]
	if j.Queue != "default" || j.Attempts != 2 || j.Backoff != time.Minute || j.Timeout != 5*time.Second {
		t.Errorf("%+v", j)
	}
	// Saturday 2026-12-19 10:00 Paris: next weekday slot is Monday 06:30 Paris.
	sh := set.Shifts[0]
	n, _ := sh.Next(time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC))
	if got := n.UTC().Format(time.RFC3339); got != "2026-12-21T05:30:00Z" {
		t.Errorf("next: %s", got)
	}
}

func TestCron(t *testing.T) {
	cases := map[string][2]string{
		"*/15 * * * *":    {"2026-01-01T00:07:00Z", "2026-01-01T00:15:00Z"},
		"0 0 1 * *":       {"2026-01-15T00:00:00Z", "2026-02-01T00:00:00Z"},
		"0 12 * * 7":      {"2026-01-01T00:00:00Z", "2026-01-04T12:00:00Z"}, // Sunday
		"0 0 13 * 5":      {"2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z"}, // day 13 or Friday
		"5,10-12 3 * * *": {"2026-01-01T03:10:00Z", "2026-01-01T03:11:00Z"},
	}
	for expr, c := range cases {
		cr, err := parseCron(expr)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		from, _ := time.Parse(time.RFC3339, c[0])
		n, _ := (&Shift{Zone: time.UTC, cron: cr}).Next(from)
		if got := n.Format(time.RFC3339); got != c[1] {
			t.Errorf("%s from %s: %s, want %s", expr, c[0], got, c[1])
		}
	}
	for _, bad := range []string{"* * * *", "60 * * * *", "* * 0 * *", "*/0 * * * *", "5-1 * * * *", "a * * * *"} {
		if _, err := parseCron(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestQueue(t *testing.T) {
	for _, driver := range []string{"sqlite", "mysql"} {
		t.Run(driver, func(t *testing.T) {
			q := open(t, project(t, jobsToml, ""), driver)
			ctx := context.Background()
			clock := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
			q.Now = func() time.Time { return clock }

			if _, err := q.Send(ctx, "mail.welcome", map[string]any{"to": "nope"}); !errors.Is(err, ErrInvalidInput) {
				t.Errorf("invalid input: %v", err)
			}
			if _, err := q.Send(ctx, "mail.other", map[string]any{"to": "a@b.c"}); err == nil {
				t.Error("unknown job accepted")
			}
			// A job sent in a rolled back transaction never runs.
			q.DB.Tx(ctx, func(tx *data.Tx) error {
				q.SendWith(ctx, tx, "mail.welcome", map[string]any{"to": "rolled@b.c"}, 0)
				return errors.New("rollback")
			})

			w := q.Worker()
			w.Log = io.Discard
			if _, err := w.RunOnce(ctx); err == nil {
				t.Fatal("worker started without handler")
			}
			var got []string
			fail := true
			w.Handle("mail.welcome", func(_ context.Context, in json.RawMessage) error {
				var v struct{ To string }
				json.Unmarshal(in, &v)
				got = append(got, v.To)
				if v.To == "fail@b.c" && fail {
					return errors.New("smtp down")
				}
				return nil
			})
			if err := w.Handle("mail.welcome", nil); err == nil {
				t.Error("second handler accepted")
			}
			q.Send(ctx, "mail.welcome", map[string]any{"to": "ok@b.c"})
			q.SendAfter(ctx, time.Hour, "mail.welcome", map[string]any{"to": "later@b.c"})
			q.Send(ctx, "mail.welcome", map[string]any{"to": "fail@b.c"})
			if n, err := w.RunOnce(ctx); err != nil || n != 2 || len(got) != 2 || !strings.Contains(strings.Join(got, ","), "ok@b.c") || !strings.Contains(strings.Join(got, ","), "fail@b.c") {
				t.Fatalf("first run: %d %v %v", n, err, got)
			}
			// Attempt 2 is due after the backoff (1 min), not before.
			clock = clock.Add(59 * time.Second)
			if n, _ := w.RunOnce(ctx); n != 0 {
				t.Errorf("retried before backoff: %d", n)
			}
			clock = clock.Add(2 * time.Second)
			if n, _ := w.RunOnce(ctx); n != 1 {
				t.Errorf("retry: %d", n)
			}
			failed, err := q.Failed(ctx, 10)
			if err != nil || len(failed) != 1 || failed[0].Error != "smtp down" || failed[0].Attempts != 2 {
				t.Fatalf("failed: %+v %v", failed, err)
			}
			fail = false
			if n, _ := q.Retry(ctx, failed[0].ID); n != 1 {
				t.Errorf("retry count %d", n)
			}
			clock = clock.Add(2 * time.Hour)
			if n, _ := w.RunOnce(ctx); n != 2 {
				t.Errorf("after retry and delay: %d", n)
			}
			counts, _ := q.Counts(ctx)
			if len(counts) != 0 {
				t.Errorf("left: %v", counts)
			}
			for _, to := range got {
				if to == "rolled@b.c" {
					t.Error("rolled back job ran")
				}
			}
		})
	}
}

func TestOneClaimPerJob(t *testing.T) {
	for _, driver := range []string{"sqlite", "mysql"} {
		t.Run(driver, func(t *testing.T) {
			q := open(t, project(t, jobsToml, ""), driver)
			ctx := context.Background()
			for i := 0; i < 40; i++ {
				if _, err := q.Send(ctx, "mail.welcome", map[string]any{"to": "a@b.c", "n": i}); err != nil {
					t.Fatal(err)
				}
			}
			var calls atomic.Int64
			seen := sync.Map{}
			var wg sync.WaitGroup
			for k := 0; k < 4; k++ {
				w := q.Worker()
				w.Log = io.Discard
				w.id = fmt.Sprintf("w%d", k)
				w.Handle("mail.welcome", func(_ context.Context, in json.RawMessage) error {
					calls.Add(1)
					if _, dup := seen.LoadOrStore(string(in), true); dup {
						t.Errorf("ran twice: %s", in)
					}
					return nil
				})
				wg.Add(1)
				go func() { defer wg.Done(); w.RunOnce(ctx) }()
			}
			wg.Wait()
			if calls.Load() != 40 {
				t.Errorf("calls %d", calls.Load())
			}
		})
	}
}

func TestReapAndTimeout(t *testing.T) {
	q := open(t, project(t, strings.Replace(jobsToml, `timeout = "5s"`, `timeout = "1s"`, 1), ""), "sqlite")
	ctx := context.Background()
	q.Send(ctx, "mail.welcome", map[string]any{"to": "slow@b.c"})
	w := q.Worker()
	w.Log = io.Discard
	w.Handle("mail.welcome", func(ctx context.Context, _ json.RawMessage) error {
		<-ctx.Done()
		return ctx.Err()
	})
	start := time.Now()
	w.RunOnce(ctx)
	if time.Since(start) > 3*time.Second {
		t.Error("timeout not applied")
	}
	// Simulate a crashed worker: the job stays running past its lock.
	q.DB.Exec(ctx, data.SQL(`UPDATE "seha_haul" SET "status" = 'running', "locked_until" = ?, "run_at" = ?`, time.Now().UTC().Add(-time.Minute), time.Now().UTC().Add(-time.Minute)))
	if err := w.reap(ctx); err != nil {
		t.Fatal(err)
	}
	failed, _ := q.Failed(ctx, 10)
	counts, _ := q.Counts(ctx)
	if len(failed)+int(counts["ready"]) != 1 || counts["running"] != 0 {
		t.Errorf("reap: %v %v", failed, counts)
	}
}

func TestScheduler(t *testing.T) {
	for _, driver := range []string{"sqlite", "mysql"} {
		t.Run(driver, func(t *testing.T) {
			q := open(t, project(t, jobsToml, "[[shift]]\nname = \"mail.digest\"\nevery = \"*/10 * * * *\"\nzone = \"UTC\"\njob = \"mail.welcome\"\ninput = { to = \"digest@b.c\" }\n"), driver)
			ctx := context.Background()
			clock := time.Date(2026, 12, 17, 12, 3, 0, 0, time.UTC)
			q.Now = func() time.Time { return clock }
			a, b := q.Scheduler(), q.Scheduler()
			a.Log, b.Log = io.Discard, io.Discard
			a.Tick(ctx)
			b.Tick(ctx)
			clock = clock.Add(5 * time.Minute) // 12:08: nothing due
			if n, _ := a.Tick(ctx); n != 0 {
				t.Errorf("early: %d", n)
			}
			clock = clock.Add(3 * time.Minute) // 12:11: slot 12:10
			na, err := a.Tick(ctx)
			nb, err2 := b.Tick(ctx)
			if err != nil || err2 != nil || na+nb != 1 {
				t.Fatalf("slot sent %d+%d times (%v %v)", na, nb, err, err2)
			}
			clock = clock.Add(35 * time.Minute) // 12:46: three slots missed, one sent
			if n, _ := a.Tick(ctx); n != 1 {
				t.Errorf("catch-up: %d", n)
			}
			counts, _ := q.Counts(ctx)
			if counts["ready"] != 2 {
				t.Errorf("queued: %v", counts)
			}
		})
	}
}

// TestShared checks the cases every core runs (spec/conformance/haul).
func TestShared(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "spec", "conformance", "haul")
	raw, err := os.ReadFile(filepath.Join(dir, "cases.json"))
	if err != nil {
		t.Skip("spec/conformance/haul not found")
	}
	var c struct {
		Comment   string            `json:"comment"`
		Jobs      string            `json:"jobs"`
		BadJobs   map[string]string `json:"bad_jobs"`
		BadShifts map[string]string `json:"bad_shifts"`
		GoodShift string            `json:"good_shift"`
		Job       json.RawMessage   `json:"job"`
		BadCron   []string          `json:"bad_cron"`
		Next      []struct {
			Every string `json:"every"`
			Zone  string `json:"zone"`
			From  string `json:"from"`
			Next  string `json:"next,omitempty"`
			Label string `json:"label,omitempty"`
		} `json:"next"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	for name, body := range c.BadJobs {
		if _, err := Load(project(t, body, "")); err == nil {
			t.Errorf("job %s accepted", name)
		}
	}
	for name, body := range c.BadShifts {
		if _, err := Load(project(t, c.Jobs, body)); err == nil {
			t.Errorf("shift %s accepted", name)
		}
	}
	if _, err := Load(project(t, c.Jobs, c.GoodShift)); err != nil {
		t.Fatal(err)
	}
	for _, b := range c.BadCron {
		if _, err := parseCron(b); err == nil {
			t.Errorf("%q accepted", b)
		}
	}
	for i, n := range c.Next {
		cr, err := parseCron(n.Every)
		if err != nil {
			t.Fatal(err)
		}
		loc, err := time.LoadLocation(n.Zone)
		if err != nil {
			t.Fatal(err)
		}
		from, _ := time.Parse(time.RFC3339, n.From)
		got, _ := (&Shift{Zone: loc, cron: cr}).Next(from)
		next, label := got.UTC().Format(time.RFC3339), got.Format("2006-01-02 15:04 MST")
		if os.Getenv("SEHA_WRITE_CASES") == "1" {
			c.Next[i].Next, c.Next[i].Label = next, label
		} else if next != n.Next || label != n.Label {
			t.Errorf("%s %s from %s: %s %q, want %s %q", n.Every, n.Zone, n.From, next, label, n.Next, n.Label)
		}
	}
	if os.Getenv("SEHA_WRITE_CASES") == "1" {
		out, _ := json.MarshalIndent(c, "", " ")
		os.WriteFile(filepath.Join(dir, "cases.json"), append(out, '\n'), 0o644)
	}
}
