package auth

import (
	"testing"
	"time"
)

func TestLockoutBackoff(t *testing.T) {
	l := newLockout(10)
	now := time.Unix(1_800_000_000, 0)
	for range lockFreeAttempts - 1 {
		l.fail("k", now)
	}
	if l.wait("k", now) != 0 {
		t.Fatal("verrouillé avant le 5e échec")
	}
	l.fail("k", now)
	if w := l.wait("k", now); w != time.Second {
		t.Fatalf("5e échec : %v", w)
	}
	l.fail("k", now)
	if w := l.wait("k", now); w != 2*time.Second {
		t.Fatalf("6e échec : %v", w)
	}
	for range 20 {
		l.fail("k", now)
	}
	if w := l.wait("k", now); w != lockMax {
		t.Fatalf("plafond : %v", w)
	}
	l.reset("k")
	if l.wait("k", now) != 0 {
		t.Fatal("réinitialisation sans effet")
	}
}
