package strata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os/user"
	"time"

	"github.com/seha-framework/seha-core-go/data"
)

const historyTable = "seha_strata"

// Applied is one row of the history table.
type Applied struct {
	ID        string
	Checksum  string
	AppliedAt time.Time
	Batch     int
}

// Status pairs each known stratum with its history row, if any.
type Status struct {
	ID      string
	Applied *Applied
	Missing bool // applied but no longer on disk
}

// Engine runs strata against one database.
type Engine struct {
	DB     *data.DB
	Strata []*Stratum
	Now    func() time.Time
}

// ErrChecksum reports an applied stratum whose files changed.
var ErrChecksum = errors.New("checksum mismatch")

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now().UTC()
}

// withLock reserves a connection, takes the migration lock and
// ensures the history table exists.
func (e *Engine) withLock(ctx context.Context, fn func(*sql.Conn) error) error {
	conn, err := e.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	d := e.DB.Dialect()
	unlock, err := d.LockMigrations(ctx, conn)
	if err != nil {
		return fmt.Errorf("migration lock: %w", err)
	}
	defer unlock()
	ts, _ := d.ColumnType(data.Column{Type: "timestamp"})
	create := "CREATE TABLE IF NOT EXISTS " + d.Quote(historyTable) + " (" +
		d.Quote("id") + " varchar(120) PRIMARY KEY, " +
		d.Quote("checksum") + " char(64) NOT NULL, " +
		d.Quote("applied_at") + " " + ts + " NOT NULL, " +
		d.Quote("applied_by") + " varchar(255) NOT NULL, " +
		d.Quote("duration_ms") + " bigint NOT NULL, " +
		d.Quote("batch") + " integer NOT NULL)" + d.TableOptions()
	if _, err := conn.ExecContext(ctx, create); err != nil {
		return err
	}
	return fn(conn)
}

func (e *Engine) history(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[string]*Applied, int, error) {
	d := e.DB.Dialect()
	rows, err := q.QueryContext(ctx, "SELECT "+d.Quote("id")+", "+d.Quote("checksum")+", "+d.Quote("applied_at")+", "+d.Quote("batch")+" FROM "+d.Quote(historyTable))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := map[string]*Applied{}
	maxBatch := 0
	for rows.Next() {
		a := &Applied{}
		if err := rows.Scan(&a.ID, &a.Checksum, &a.AppliedAt, &a.Batch); err != nil {
			return nil, 0, err
		}
		out[a.ID] = a
		maxBatch = max(maxBatch, a.Batch)
	}
	return out, maxBatch, rows.Err()
}

// verify refuses applied strata that changed or vanished.
func (e *Engine) verify(applied map[string]*Applied) error {
	known := map[string]bool{}
	for _, s := range e.Strata {
		known[s.ID] = true
		if a, ok := applied[s.ID]; ok && a.Checksum != s.Checksum {
			return fmt.Errorf("%w: %s was modified after being applied", ErrChecksum, s.ID)
		}
	}
	for id := range applied {
		if !known[id] {
			return fmt.Errorf("%s is applied but missing from %s", id, Dir)
		}
	}
	return nil
}

// Status lists every stratum and its state.
func (e *Engine) Status(ctx context.Context) ([]Status, error) {
	var out []Status
	err := e.withLock(ctx, func(conn *sql.Conn) error {
		applied, _, err := e.history(ctx, conn)
		if err != nil {
			return err
		}
		for _, s := range e.Strata {
			out = append(out, Status{ID: s.ID, Applied: applied[s.ID]})
			delete(applied, s.ID)
		}
		for id, a := range applied {
			out = append(out, Status{ID: id, Applied: a, Missing: true})
		}
		return nil
	})
	return out, err
}

// Step is a stratum selected by Lay or Lift with the SQL it runs.
type Step struct {
	ID  string
	SQL []string
}

func appliedBy() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "unknown"
}

// Lay applies pending strata up to and including `to` (all if empty). With
// dryRun, nothing is executed and the planned SQL is returned.
func (e *Engine) Lay(ctx context.Context, to string, dryRun bool) ([]Step, error) {
	d := e.DB.Dialect()
	var steps []Step
	err := e.withLock(ctx, func(conn *sql.Conn) error {
		applied, batch, err := e.history(ctx, conn)
		if err != nil {
			return err
		}
		if err := e.verify(applied); err != nil {
			return err
		}
		if to != "" && !e.has(to) {
			return fmt.Errorf("unknown stratum %q", to)
		}
		batch++
		for _, s := range e.Strata {
			if to != "" && s.ID > to {
				break
			}
			if applied[s.ID] != nil {
				continue
			}
			plan, err := s.Compile(d)
			if err != nil {
				return fmt.Errorf("%s: %w", s.ID, err)
			}
			steps = append(steps, Step{ID: s.ID, SQL: plan.Up})
			if dryRun {
				continue
			}
			start := time.Now()
			err = inTx(ctx, conn, func(tx *sql.Tx) error {
				for _, stmt := range plan.Up {
					if _, err := tx.ExecContext(ctx, stmt); err != nil {
						return err
					}
				}
				ins := fmt.Sprintf("INSERT INTO %s (%s, %s, %s, %s, %s, %s) VALUES (%s, %s, %s, %s, %s, %s)",
					d.Quote(historyTable), d.Quote("id"), d.Quote("checksum"), d.Quote("applied_at"),
					d.Quote("applied_by"), d.Quote("duration_ms"), d.Quote("batch"),
					d.Placeholder(1), d.Placeholder(2), d.Placeholder(3), d.Placeholder(4), d.Placeholder(5), d.Placeholder(6))
				_, err := tx.ExecContext(ctx, ins, s.ID, s.Checksum, e.now(), appliedBy(), time.Since(start).Milliseconds(), batch)
				return err
			})
			if err != nil {
				return fmt.Errorf("%s: %w", s.ID, err)
			}
		}
		return nil
	})
	return steps, err
}

func (e *Engine) has(id string) bool {
	for _, s := range e.Strata {
		if s.ID == id {
			return true
		}
	}
	return false
}

// LiftOptions selects what Lift reverts.
type LiftOptions struct {
	Steps  int  // number of strata, most recent first (default 1)
	Batch  bool // the whole last batch
	DryRun bool
}

// Lift reverts applied strata, most recent first.
func (e *Engine) Lift(ctx context.Context, o LiftOptions) ([]Step, error) {
	d := e.DB.Dialect()
	var steps []Step
	err := e.withLock(ctx, func(conn *sql.Conn) error {
		applied, lastBatch, err := e.history(ctx, conn)
		if err != nil {
			return err
		}
		if err := e.verify(applied); err != nil {
			return err
		}
		n := max(o.Steps, 1)
		for i := len(e.Strata) - 1; i >= 0 && (o.Batch || len(steps) < n); i-- {
			s := e.Strata[i]
			a := applied[s.ID]
			if a == nil {
				continue
			}
			if o.Batch && a.Batch != lastBatch {
				continue
			}
			plan, err := s.Compile(d)
			if err != nil {
				return fmt.Errorf("%s: %w", s.ID, err)
			}
			if plan.Down == nil {
				return fmt.Errorf("%s is not reversible (add down.%s.sql or reversible operations)", s.ID, d.Name())
			}
			steps = append(steps, Step{ID: s.ID, SQL: plan.Down})
			if o.DryRun {
				continue
			}
			err = inTx(ctx, conn, func(tx *sql.Tx) error {
				for _, stmt := range plan.Down {
					if _, err := tx.ExecContext(ctx, stmt); err != nil {
						return err
					}
				}
				_, err := tx.ExecContext(ctx, "DELETE FROM "+d.Quote(historyTable)+" WHERE "+d.Quote("id")+" = "+d.Placeholder(1), s.ID)
				return err
			})
			if err != nil {
				return fmt.Errorf("%s: %w", s.ID, err)
			}
		}
		return nil
	})
	return steps, err
}

// DatabaseName returns the name used to confirm Lift in production.
func (e *Engine) DatabaseName(ctx context.Context) (string, error) {
	conn, err := e.DB.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return e.DB.Dialect().DatabaseName(ctx, conn)
}

func inTx(ctx context.Context, conn *sql.Conn, fn func(*sql.Tx) error) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
