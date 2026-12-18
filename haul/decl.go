// Package haul runs background jobs declared in contract/jobs.toml and
// scheduled tasks declared in contract/shift.toml.
package haul

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // explicit zones must load on hosts without a zoneinfo database

	"github.com/BurntSushi/toml"

	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/schema"
)

var (
	jobNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}(\.[a-z][a-z0-9_]{0,40}){0,3}$`)
	queueRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
)

// Job is one declared job.
type Job struct {
	Name      string
	Queue     string
	Input     *schema.Schema
	InputFile string
	Timeout   time.Duration
	Attempts  int
	Backoff   time.Duration
}

// Shift is one scheduled task.
type Shift struct {
	Name  string
	Every string
	Zone  *time.Location
	Job   string
	Input map[string]any
	cron  *cron
}

// Set holds the declarations of a project.
type Set struct {
	Jobs   map[string]*Job
	Shifts []*Shift
}

// Names returns the job names, sorted.
func (s *Set) Names() []string {
	out := make([]string, 0, len(s.Jobs))
	for n := range s.Jobs {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

type rawJob struct {
	Name     string `toml:"name"`
	Queue    string `toml:"queue"`
	Input    string `toml:"input"`
	Timeout  string `toml:"timeout"`
	Attempts *int   `toml:"attempts"`
	Backoff  string `toml:"backoff"`
}

type rawShift struct {
	Name  string         `toml:"name"`
	Every string         `toml:"every"`
	Zone  string         `toml:"zone"`
	Job   string         `toml:"job"`
	Input map[string]any `toml:"input"`
}

func decode(path string, v any) (bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	md, err := toml.Decode(string(raw), v)
	if err != nil {
		return false, err
	}
	if und := md.Undecoded(); len(und) > 0 {
		keys := make([]string, len(und))
		for i, k := range und {
			keys[i] = k.String()
		}
		return false, i18n.Errorf("unknown keys: %s", strings.Join(keys, ", "))
	}
	return true, nil
}

func duration(s string, def, lo, hi time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < lo || d > hi {
		return 0, i18n.Errorf("duration %q must be between %s and %s", s, lo, hi)
	}
	return d, nil
}

// Load reads the declarations; both files are optional.
func Load(root string) (*Set, error) {
	dir := filepath.Join(root, "contract")
	set := &Set{Jobs: map[string]*Job{}}
	var jobs struct {
		Job []rawJob `toml:"job"`
	}
	if _, err := decode(filepath.Join(dir, "jobs.toml"), &jobs); err != nil {
		return nil, i18n.Errorf("contract/jobs.toml: %w", err)
	}
	files, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	var errs []error
	for i, rj := range jobs.Job {
		j, err := buildJob(rj, files)
		if err != nil {
			label := rj.Name
			if label == "" {
				label = fmt.Sprintf("#%d", i+1)
			}
			errs = append(errs, i18n.Errorf("job %s: %w", label, err))
			continue
		}
		if set.Jobs[j.Name] != nil {
			errs = append(errs, i18n.Errorf("job %s: duplicate name", j.Name))
			continue
		}
		set.Jobs[j.Name] = j
	}
	var shifts struct {
		Shift []rawShift `toml:"shift"`
	}
	if _, err := decode(filepath.Join(dir, "shift.toml"), &shifts); err != nil {
		errs = append(errs, i18n.Errorf("contract/shift.toml: %w", err))
	}
	seen := map[string]bool{}
	for i, rs := range shifts.Shift {
		s, err := buildShift(rs, set)
		if err != nil {
			label := rs.Name
			if label == "" {
				label = fmt.Sprintf("#%d", i+1)
			}
			errs = append(errs, i18n.Errorf("shift %s: %w", label, err))
			continue
		}
		if seen[s.Name] {
			errs = append(errs, i18n.Errorf("shift %s: duplicate name", s.Name))
			continue
		}
		seen[s.Name] = true
		set.Shifts = append(set.Shifts, s)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return set, nil
}

func buildJob(rj rawJob, files *os.Root) (*Job, error) {
	if !jobNameRe.MatchString(rj.Name) {
		return nil, i18n.New("name must look like mail.welcome (lowercase, dot-separated)")
	}
	j := &Job{Name: rj.Name, Queue: rj.Queue, InputFile: rj.Input, Attempts: 3}
	if j.Queue == "" {
		j.Queue = "default"
	}
	if !queueRe.MatchString(j.Queue) {
		return nil, i18n.Errorf("invalid queue %q", j.Queue)
	}
	if rj.Input == "" {
		return nil, i18n.New("input is required (JSON Schema file in contract/)")
	}
	raw, err := files.ReadFile(rj.Input)
	if err != nil {
		return nil, i18n.Errorf("input: %w", err)
	}
	if j.Input, err = schema.Compile(raw); err != nil {
		return nil, i18n.Errorf("input %s: %w", rj.Input, err)
	}
	if j.Timeout, err = duration(rj.Timeout, time.Minute, time.Second, time.Hour); err != nil {
		return nil, i18n.Errorf("timeout: %w", err)
	}
	if j.Backoff, err = duration(rj.Backoff, 10*time.Second, time.Second, time.Hour); err != nil {
		return nil, i18n.Errorf("backoff: %w", err)
	}
	if rj.Attempts != nil {
		if *rj.Attempts < 1 || *rj.Attempts > 25 {
			return nil, i18n.New("attempts must be between 1 and 25")
		}
		j.Attempts = *rj.Attempts
	}
	return j, nil
}

func buildShift(rs rawShift, set *Set) (*Shift, error) {
	if !jobNameRe.MatchString(rs.Name) {
		return nil, i18n.New("name must look like reports.daily (lowercase, dot-separated)")
	}
	if rs.Zone == "" {
		return nil, i18n.New("zone is required (for example \"UTC\" or \"Europe/Paris\")")
	}
	loc, err := time.LoadLocation(rs.Zone)
	if err != nil || rs.Zone == "Local" {
		return nil, i18n.Errorf("unknown zone %q", rs.Zone)
	}
	c, err := parseCron(rs.Every)
	if err != nil {
		return nil, i18n.Errorf("every %q: %w", rs.Every, err)
	}
	j := set.Jobs[rs.Job]
	if j == nil {
		return nil, i18n.Errorf("unknown job %q", rs.Job)
	}
	in := rs.Input
	if in == nil {
		in = map[string]any{}
	}
	// Round-trip through JSON so TOML integers validate like JSON numbers.
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	doc, err := decodeJSON(b)
	if err != nil {
		return nil, err
	}
	if _, fe := j.Input.Validate(doc); len(fe) > 0 {
		return nil, i18n.Errorf("input does not match %s: %s %s", j.InputFile, fe[0].Path, fe[0].Rule)
	}
	sh := &Shift{Name: rs.Name, Every: rs.Every, Zone: loc, Job: rs.Job, Input: in, cron: c}
	if _, ok := sh.Next(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)); !ok {
		return nil, i18n.Errorf("every %q: never runs", rs.Every)
	}
	return sh, nil
}

// ── Schedule expressions: minute hour day-of-month month day-of-week ─────

type cron struct {
	min, hour, dom, mon, dow uint64
	domAny, dowAny           bool
}

func parseField(f string, lo, hi int) (uint64, bool, error) {
	var bits uint64
	any := f == "*"
	for _, part := range strings.Split(f, ",") {
		step := 1
		if base, s, ok := strings.Cut(part, "/"); ok {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > hi {
				return 0, false, i18n.Errorf("invalid step in %q", part)
			}
			step, part = n, base
		}
		a, b := lo, hi
		switch {
		case part == "*":
		case strings.Contains(part, "-"):
			x, y, _ := strings.Cut(part, "-")
			var e1, e2 error
			a, e1 = strconv.Atoi(x)
			b, e2 = strconv.Atoi(y)
			if e1 != nil || e2 != nil || a > b {
				return 0, false, i18n.Errorf("invalid range %q", part)
			}
		default:
			n, err := strconv.Atoi(part)
			if err != nil {
				return 0, false, i18n.Errorf("invalid value %q", part)
			}
			a, b = n, n
			if step > 1 {
				b = hi
			}
		}
		if a < lo || b > hi {
			return 0, false, i18n.Errorf("%q is outside %d-%d", part, lo, hi)
		}
		for v := a; v <= b; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, any, nil
}

func parseCron(s string) (*cron, error) {
	f := strings.Fields(s)
	if len(f) != 5 {
		return nil, i18n.New("five fields expected: minute hour day month weekday")
	}
	c := &cron{}
	var err error
	if c.min, _, err = parseField(f[0], 0, 59); err != nil {
		return nil, err
	}
	if c.hour, _, err = parseField(f[1], 0, 23); err != nil {
		return nil, err
	}
	if c.dom, c.domAny, err = parseField(f[2], 1, 31); err != nil {
		return nil, err
	}
	if c.mon, _, err = parseField(f[3], 1, 12); err != nil {
		return nil, err
	}
	if c.dow, c.dowAny, err = parseField(f[4], 0, 7); err != nil {
		return nil, err
	}
	if c.dow&(1<<7) != 0 {
		c.dow |= 1 // 7 is Sunday too
	}
	return c, nil
}

func (c *cron) match(t time.Time) bool {
	if c.min&(1<<uint(t.Minute())) == 0 || c.hour&(1<<uint(t.Hour())) == 0 || c.mon&(1<<uint(t.Month())) == 0 {
		return false
	}
	dom := c.dom&(1<<uint(t.Day())) != 0
	dow := c.dow&(1<<uint(t.Weekday())) != 0
	switch {
	case c.domAny && c.dowAny:
		return true
	case c.domAny:
		return dow
	case c.dowAny:
		return dom
	}
	return dom || dow
}

// Next returns the first slot strictly after t, in the shift's zone.
func (s *Shift) Next(t time.Time) (time.Time, bool) {
	t = t.In(s.Zone).Truncate(time.Minute).Add(time.Minute)
	for i := 0; i < 366*24*60*5; i++ {
		if s.cron.match(t) {
			return t, true
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}, false
}
