package ratelimit

import (
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestGCRA(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	l := New(100, c.now)

	for i := range 5 {
		d := l.Allow("k", 5, time.Minute)
		if !d.Allowed || d.Remaining != 4-i {
			t.Fatalf("request %d: %+v", i, d)
		}
	}
	d := l.Allow("k", 5, time.Minute)
	if d.Allowed || d.RetryAfter != 12*time.Second {
		t.Fatalf("6th request: %+v", d)
	}

	c.t = c.t.Add(12 * time.Second) // one emission interval later: one token
	if d := l.Allow("k", 5, time.Minute); !d.Allowed {
		t.Fatalf("after refill: %+v", d)
	}
	if d := l.Allow("k", 5, time.Minute); d.Allowed {
		t.Fatalf("only one token refilled: %+v", d)
	}
	if d := l.Allow("autre", 5, time.Minute); !d.Allowed {
		t.Fatal("keys are not isolated")
	}
}

func TestBoundedKeys(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	l := New(2, c.now)
	l.Allow("a", 10, time.Minute)
	l.Allow("b", 10, time.Minute)
	if d := l.Allow("c", 10, time.Minute); d.Allowed {
		t.Fatal("full table accepted a new key")
	}
	c.t = c.t.Add(time.Minute) // a and b are replenished and can be swept
	if d := l.Allow("c", 10, time.Minute); !d.Allowed {
		t.Fatal("sweep did nothing")
	}
	if l.Len() != 1 {
		t.Errorf("%d keys after sweep", l.Len())
	}
}
