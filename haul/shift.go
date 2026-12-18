package haul

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/i18n"
)

// Scheduler sends the jobs of contract/shift.toml when their slot comes.
// Slots missed while no scheduler ran are not caught up.
type Scheduler struct {
	Q    *Queue
	Log  io.Writer
	Poll time.Duration
	next map[string]time.Time
}

// Scheduler returns a scheduler for q.
func (q *Queue) Scheduler() *Scheduler {
	return &Scheduler{Q: q, Log: os.Stderr, Poll: 5 * time.Second}
}

// Tick sends every job whose slot has come since the previous tick and
// returns how many this process sent. A slot is claimed in seha_shift in the
// same transaction as the job, so several schedulers send it once.
func (s *Scheduler) Tick(ctx context.Context) (int, error) {
	now := s.Q.now()
	if s.next == nil {
		s.next = map[string]time.Time{}
		for _, sh := range s.Q.Set.Shifts {
			n, _ := sh.Next(now)
			s.next[sh.Name] = n
		}
		return 0, nil
	}
	sent := 0
	for _, sh := range s.Q.Set.Shifts {
		slot := s.next[sh.Name]
		if now.Before(slot) {
			continue
		}
		for {
			n, ok := sh.Next(slot)
			if !ok || n.After(now) {
				break
			}
			slot = n
		}
		s.next[sh.Name], _ = sh.Next(slot)
		id := sh.Name + "@" + slot.UTC().Format(time.RFC3339)
		claimed := true
		err := s.Q.DB.Tx(ctx, func(tx *data.Tx) error {
			_, err := tx.Exec(ctx, data.SQL(`INSERT INTO "seha_shift" ("id", "shift", "slot", "ran_at") VALUES (?, ?, ?, ?)`,
				id, sh.Name, slot.UTC(), now))
			if err != nil {
				if isDuplicate(err) {
					claimed = false
					return nil
				}
				return err
			}
			_, err = s.Q.SendWith(ctx, tx, sh.Job, sh.Input, 0)
			return err
		})
		if err != nil {
			return sent, err
		}
		if claimed {
			sent++
			i18n.Fprintf(s.Log, "shift: %s sent %s for %s\n", sh.Name, sh.Job, slot.Format("2006-01-02 15:04 MST"))
		}
	}
	return sent, nil
}

// Run ticks until ctx ends.
func (s *Scheduler) Run(ctx context.Context) error {
	if s.Poll <= 0 {
		s.Poll = 5 * time.Second
	}
	t := time.NewTicker(s.Poll)
	defer t.Stop()
	for {
		if _, err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			i18n.Fprintf(s.Log, "shift: %v\n", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
