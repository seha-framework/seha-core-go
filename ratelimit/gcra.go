// Package ratelimit is an in-memory GCRA (Generic Cell Rate Algorithm) limiter.
//
// For N requests per period P: emission interval T = P/N, burst N. One
// timestamp per key.
//
// The key count is bounded. When the table is still full after a sweep, new
// keys are refused rather than letting memory grow.
package ratelimit

import (
	"sync"
	"time"
)

// Decision is the outcome of Allow.
type Decision struct {
	Allowed    bool
	Limit      int
	Remaining  int
	RetryAfter time.Duration // set when denied
	Reset      time.Duration // time until the quota is full again
}

// Limiter stores the theoretical arrival time (TAT) of each key.
type Limiter struct {
	mu      sync.Mutex
	tat     map[string]time.Time
	maxKeys int
	now     func() time.Time
}

// New returns a limiter tracking at most maxKeys keys.
func New(maxKeys int, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{tat: map[string]time.Time{}, maxKeys: maxKeys, now: now}
}

// Allow consumes one unit of a count-per-period quota for key.
func (l *Limiter) Allow(key string, count int, period time.Duration) Decision {
	interval := period / time.Duration(count)
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	tat, known := l.tat[key]
	if !known {
		if len(l.tat) >= l.maxKeys {
			l.sweepLocked(now)
		}
		if len(l.tat) >= l.maxKeys {
			return Decision{Allowed: false, Limit: count, RetryAfter: time.Second}
		}
	}
	if tat.Before(now) {
		tat = now
	}
	next := tat.Add(interval)
	if next.Sub(now) > period {
		retry := next.Sub(now) - period
		return Decision{Allowed: false, Limit: count, RetryAfter: retry, Reset: tat.Sub(now)}
	}
	l.tat[key] = next
	used := next.Sub(now)
	remaining := int((period - used) / interval)
	return Decision{Allowed: true, Limit: count, Remaining: remaining, Reset: used}
}

// Sweep drops keys whose quota is fully replenished.
func (l *Limiter) Sweep() {
	l.mu.Lock()
	l.sweepLocked(l.now())
	l.mu.Unlock()
}

func (l *Limiter) sweepLocked(now time.Time) {
	for k, t := range l.tat {
		if !t.After(now) {
			delete(l.tat, k)
		}
	}
}

// Len returns the number of tracked keys.
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.tat)
}
