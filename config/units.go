package config

import (
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"strconv"
	"strings"
	"time"
)

// Duration accepts the time.ParseDuration suffixes plus "d" (days).
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	s := string(b)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days < 0 || days > 3650 {
			return i18n.Errorf("invalid duration %q", s)
		}
		*d = Duration(time.Duration(days) * 24 * time.Hour)
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil || v < 0 {
		return i18n.Errorf("invalid duration %q", s)
	}
	*d = Duration(v)
	return nil
}

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Size accepts a number of bytes followed by B, KiB or MiB.
type Size int64

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Size) UnmarshalText(b []byte) error {
	str := string(b)
	mult := int64(1)
	// Order matters: "KiB" also ends with "B".
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}} {
		if n, ok := strings.CutSuffix(str, u.suffix); ok {
			str, mult = n, u.mult
			break
		}
	}
	n, err := strconv.ParseInt(str, 10, 64)
	if err != nil || n <= 0 || n > (64<<20)/mult {
		return i18n.Errorf("invalid size %q (1 B to 64 MiB)", string(b))
	}
	*s = Size(n * mult)
	return nil
}

// Rate is a quota "N/unit/scope", e.g. "30/min/user".
type Rate struct {
	Count  int
	Period time.Duration
	Scope  string // ip | user | account
}

var rateUnits = map[string]time.Duration{
	"s": time.Second, "min": time.Minute, "h": time.Hour, "d": 24 * time.Hour,
}

// ParseRate reads a quota.
func ParseRate(s string) (Rate, error) {
	parts := strings.Split(s, "/")
	if len(parts) != 3 {
		return Rate{}, i18n.Errorf("rate %q: N/unit/scope expected", s)
	}
	n, err := strconv.Atoi(parts[0])
	if err != nil || n < 1 || n > 1_000_000 {
		return Rate{}, i18n.Errorf("rate %q: invalid number", s)
	}
	period, ok := rateUnits[parts[1]]
	if !ok {
		return Rate{}, i18n.Errorf("rate %q: unit among s, min, h, d", s)
	}
	switch parts[2] {
	case "ip", "user", "account":
	default:
		return Rate{}, i18n.Errorf("rate %q: scope among ip, user, account", s)
	}
	return Rate{Count: n, Period: period, Scope: parts[2]}, nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (r *Rate) UnmarshalText(b []byte) error {
	v, err := ParseRate(string(b))
	if err != nil {
		return err
	}
	*r = v
	return nil
}

// String returns the text form.
func (r Rate) String() string {
	for _, u := range []string{"s", "min", "h", "d"} {
		if rateUnits[u] == r.Period {
			return fmt.Sprintf("%d/%s/%s", r.Count, u, r.Scope)
		}
	}
	return fmt.Sprintf("%d/%s/%s", r.Count, r.Period, r.Scope)
}
