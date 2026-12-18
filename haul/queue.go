package haul

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/i18n"
)

// ErrInvalidInput is returned when a job input does not match its schema.
var ErrInvalidInput = errors.New("job input does not match its schema")

// Queue sends jobs and manages failed ones.
type Queue struct {
	DB  *data.DB
	Set *Set
	Now func() time.Time
}

// Open loads the declarations of root.
func Open(root string, db *data.DB) (*Queue, error) {
	set, err := Load(root)
	if err != nil {
		return nil, err
	}
	return &Queue{DB: db, Set: set}, nil
}

func (q *Queue) now() time.Time {
	if q.Now != nil {
		return q.Now().UTC()
	}
	return time.Now().UTC()
}

func newID(now time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(now.UnixMilli())<<16)
	if _, err := rand.Read(b[6:]); err != nil {
		panic("seha: random source unavailable")
	}
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// encode validates input against the job schema and returns its JSON.
func (q *Queue) encode(name string, input any) (*Job, string, error) {
	j := q.Set.Jobs[name]
	if j == nil {
		return nil, "", i18n.Errorf("unknown job %q", name)
	}
	b, err := json.Marshal(input)
	if err != nil {
		return nil, "", err
	}
	doc, err := decodeJSON(b)
	if err != nil {
		return nil, "", err
	}
	norm, fe := j.Input.Validate(doc)
	if len(fe) > 0 {
		return nil, "", errors.Join(ErrInvalidInput, i18n.Errorf("job %s: %s %s", name, fe[0].Path, fe[0].Rule))
	}
	out, err := json.Marshal(norm)
	return j, string(out), err
}

// Send queues a job to run as soon as a worker is free.
func (q *Queue) Send(ctx context.Context, name string, input any) (string, error) {
	return q.SendWith(ctx, q.DB, name, input, 0)
}

// SendAfter queues a job that runs after delay.
func (q *Queue) SendAfter(ctx context.Context, delay time.Duration, name string, input any) (string, error) {
	return q.SendWith(ctx, q.DB, name, input, delay)
}

// SendWith queues a job through x; with a *data.Tx the job becomes visible
// only when the transaction commits.
func (q *Queue) SendWith(ctx context.Context, x data.Querier, name string, input any, delay time.Duration) (string, error) {
	if delay < 0 {
		return "", errors.New("negative delay")
	}
	j, body, err := q.encode(name, input)
	if err != nil {
		return "", err
	}
	now := q.now()
	id := newID(now)
	_, err = x.Exec(ctx, data.SQL(`INSERT INTO "seha_haul" ("id", "queue", "job", "input", "attempts", "max_attempts", "status", "run_at", "created_at", "updated_at")
		VALUES (?, ?, ?, ?, 0, ?, 'ready', ?, ?, ?)`, id, j.Queue, j.Name, body, j.Attempts, now.Add(delay), now, now))
	return id, err
}

// Record is a stored job.
type Record struct {
	ID        string
	Job       string
	Queue     string
	Attempts  int
	Error     string
	UpdatedAt time.Time
}

// Failed lists failed jobs, most recent first.
func (q *Queue) Failed(ctx context.Context, limit int) ([]Record, error) {
	var out []Record
	err := q.DB.All(ctx, data.SQL(`SELECT "id", "job", "queue", "attempts", "last_error", "updated_at" FROM "seha_haul"
		WHERE "status" = 'failed' ORDER BY "updated_at" DESC LIMIT ?`, limit), func(r *data.Rows) error {
		var rec Record
		var msg data.NullString
		if err := r.Scan(&rec.ID, &rec.Job, &rec.Queue, &rec.Attempts, &msg, &rec.UpdatedAt); err != nil {
			return err
		}
		rec.Error = msg.String
		out = append(out, rec)
		return nil
	})
	return out, err
}

// Retry puts a failed job back in the queue with fresh attempts; id "" retries all.
func (q *Queue) Retry(ctx context.Context, id string) (int64, error) {
	now := q.now()
	var res data.Result
	var err error
	if id == "" {
		res, err = q.DB.Exec(ctx, data.SQL(`UPDATE "seha_haul" SET "status" = 'ready', "attempts" = 0, "run_at" = ?, "updated_at" = ?
			WHERE "status" = 'failed'`, now, now))
	} else {
		res, err = q.DB.Exec(ctx, data.SQL(`UPDATE "seha_haul" SET "status" = 'ready', "attempts" = 0, "run_at" = ?, "updated_at" = ?
			WHERE "status" = 'failed' AND "id" = ?`, now, now, id))
	}
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Counts returns the number of jobs by status.
func (q *Queue) Counts(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	err := q.DB.All(ctx, data.SQL(`SELECT "status", COUNT(*) FROM "seha_haul" GROUP BY "status"`), func(r *data.Rows) error {
		var s string
		var n int64
		if err := r.Scan(&s, &n); err != nil {
			return err
		}
		out[s] = n
		return nil
	})
	return out, err
}

// decodeJSON keeps numbers as json.Number, as the schema validator expects.
func decodeJSON(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func isDuplicate(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "unique") || strings.Contains(m, "duplicate") || strings.Contains(m, "23505")
}

// Stratum is the strata.toml body that creates the tables used by haul and shift.
const Stratum = `description = "Background jobs and scheduled tasks"
reversible  = true

[[op]]
create_table = "seha_haul"
columns = [
  { name = "id",           type = "uuid",      primary = true },
  { name = "queue",        type = "string",    length = 64 },
  { name = "job",          type = "string",    length = 200 },
  { name = "input",        type = "text" },
  { name = "attempts",     type = "integer",   default = 0 },
  { name = "max_attempts", type = "integer" },
  { name = "status",       type = "string",    length = 16 },
  { name = "run_at",       type = "timestamp" },
  { name = "locked_by",    type = "string",    length = 64, nullable = true },
  { name = "locked_until", type = "timestamp", nullable = true },
  { name = "last_error",   type = "text",      nullable = true },
  { name = "created_at",   type = "timestamp" },
  { name = "updated_at",   type = "timestamp" },
]

[[op]]
create_index = "seha_haul_ready_idx"
table = "seha_haul"
keys = ["status", "queue", "run_at"]

[[op]]
create_table = "seha_shift"
columns = [
  { name = "id",     type = "string",    length = 255, primary = true },
  { name = "shift",  type = "string",    length = 200 },
  { name = "slot",   type = "timestamp" },
  { name = "ran_at", type = "timestamp" },
]
`
