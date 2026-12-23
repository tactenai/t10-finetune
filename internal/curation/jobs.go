package curation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// JobState is where a job is.
type JobState string

const (
	JobQueued      JobState = "queued"
	JobRunning     JobState = "running"
	JobSucceeded   JobState = "succeeded"
	JobFailed      JobState = "failed"
	JobCancelled   JobState = "cancelled"
	JobInterrupted JobState = "interrupted" // its worker stopped while it ran; a person starts it again
)

// Done reports whether the job has finished, one way or another.
func (s JobState) Done() bool { return s != JobQueued && s != JobRunning && s != JobAwaiting }

// Job is one long or paid operation the worker runs.
type Job struct {
	ID, Tenant, Project, Kind, LockKey string
	Inputs, Estimate, Result           json.RawMessage
	StartedBy                          string
	State                              JobState
	Progress, Log, Error               string
	CostUSD                            float64
	CancelRequested                    bool
	Worker                             string
	HeartbeatAt, CreatedAt             time.Time
	StartedAt, FinishedAt              time.Time
	// After is the job this one was queued after, by the module itself; "" for one a person
	// started.
	After string
}

// ErrJobConflict is returned for a job whose lock another queued or running job holds.
var ErrJobConflict = errors.New("a job on the same thing is already queued or running")

// MaxJobLog is how many log lines a job keeps (the newest).
const MaxJobLog = 5000

const jobCols = `tenant_id, project_id, id, kind, lock_key, inputs, estimate, started_by, state, progress, cost_usd, log, result, error, cancel_requested, worker, heartbeat_at, created_at, started_at, finished_at, after_job`

func scanJob(sc interface{ Scan(...any) error }) (*Job, error) {
	var j Job
	var inputs, estimate, result, hb, created, started, finished string
	var cancel int
	if err := sc.Scan(&j.Tenant, &j.Project, &j.ID, &j.Kind, &j.LockKey, &inputs, &estimate, &j.StartedBy, &j.State, &j.Progress, &j.CostUSD,
		&j.Log, &result, &j.Error, &cancel, &j.Worker, &hb, &created, &started, &finished, &j.After); err != nil {
		return nil, err
	}
	j.Inputs, j.Estimate, j.Result = json.RawMessage(inputs), json.RawMessage(estimate), json.RawMessage(result)
	j.CancelRequested = cancel != 0
	j.HeartbeatAt, j.CreatedAt, j.StartedAt, j.FinishedAt = parseTS(hb), parseTS(created), parseTS(started), parseTS(finished)
	return &j, nil
}

// CreateJob queues a job in the handle's project. lock names what it may not run beside
// (such as one dataset build per project): a queued or running job holding it answers
// ErrJobConflict, naming that job.
func (s *Store) CreateJob(ctx context.Context, kind, lock string, inputs, estimate any, by Author) (*Job, error) {
	return s.CreateJobAfter(ctx, kind, lock, inputs, estimate, by, "")
}

// CreateJobAfter queues a job as CreateJob does, recording the job it follows.
func (s *Store) CreateJobAfter(ctx context.Context, kind, lock string, inputs, estimate any, by Author, after string) (*Job, error) {
	return s.createJob(ctx, kind, lock, inputs, estimate, by, after, "")
}

// StartJob records a job a process runs itself (a CLI command), already running with worker
// as its worker, under the same lock as a queued one. The process heartbeats and finishes it.
func (s *Store) StartJob(ctx context.Context, kind, lock string, inputs any, by Author, worker string) (*Job, error) {
	return s.createJob(ctx, kind, lock, inputs, map[string]any{}, by, "", worker)
}

func (s *Store) createJob(ctx context.Context, kind, lock string, inputs, estimate any, by Author, after, worker string) (*Job, error) {
	id := newID("job_")
	err := s.inTx(ctx, func(tx *Tx) error {
		var other, otherKind, otherBy string
		err := tx.QueryRowContext(ctx, `SELECT id, kind, started_by FROM jobs WHERE @scope AND lock_key = ? AND state IN ('queued', 'running')`, lock).Scan(&other, &otherKind, &otherBy)
		if err == nil {
			return fmt.Errorf("%w: %s (%s, started by %s)", ErrJobConflict, other, otherKind, otherBy)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if worker == "" {
			_, err = tx.ExecContext(ctx, `INSERT INTO jobs (@scols, id, kind, lock_key, inputs, estimate, started_by, state, created_at, after_job) VALUES (@svals, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, kind, lock, mustJSON(inputs), mustJSON(estimate), by.Name, JobQueued, s.ts(), after)
		} else {
			now := s.ts()
			_, err = tx.ExecContext(ctx, `INSERT INTO jobs (@scols, id, kind, lock_key, inputs, estimate, started_by, state, created_at, after_job, worker, started_at, heartbeat_at) VALUES (@svals, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, kind, lock, mustJSON(inputs), mustJSON(estimate), by.Name, JobRunning, now, after, worker, now, now)
		}
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "unique") {
			return fmt.Errorf("%w (%s)", ErrJobConflict, kind)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Job(ctx, id)
}

// Job is one of the project's jobs.
func (s *Store) Job(ctx context.Context, id string) (*Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE @scope AND id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("job %s: %w", id, ErrNotFound)
	}
	return j, err
}

// Jobs are the project's jobs, newest first.
func (s *Store) Jobs(ctx context.Context, limit int) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE @scope ORDER BY created_at DESC, id LIMIT `+fmt.Sprint(max(limit, 1)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// CancelJob stops a job: one that is queued or waits for its estimate to be confirmed at once,
// a running one when its worker next checks.
func (s *Store) CancelJob(ctx context.Context, id string) error {
	now := s.ts()
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET state = ?, finished_at = ? WHERE @scope AND id = ? AND state IN (?, ?)`, JobCancelled, now, id, JobQueued, JobAwaiting)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	res, err = s.db.ExecContext(ctx, `UPDATE jobs SET cancel_requested = 1 WHERE @scope AND id = ? AND state = ?`, id, JobRunning)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := s.Job(ctx, id); err != nil {
			return err
		}
		return fmt.Errorf("job %s: %w", id, ErrNotPending)
	}
	return nil
}

// ---- The worker's side: every tenant's jobs, so these use the root handle's raw queries on
// purpose. A job's own project is in its row. ----

func (s *Store) raw(q string) string { return s.db.Dialect.rebind(q) }

// ClaimJob takes the oldest queued job for worker, marking it running, or returns nil when
// none waits. On Postgres two workers never take the same job (FOR UPDATE SKIP LOCKED).
func (s *Store) ClaimJob(ctx context.Context, worker string) (*Job, error) {
	lock := ""
	if s.db.Dialect == Postgres {
		lock = " FOR UPDATE SKIP LOCKED"
	}
	now := s.ts()
	row := s.db.DB.QueryRowContext(ctx, s.raw(`UPDATE jobs SET state = 'running', worker = ?, started_at = ?, heartbeat_at = ?
		WHERE id = (SELECT id FROM jobs WHERE state = 'queued' ORDER BY created_at, id LIMIT 1`+lock+`)
		RETURNING `+jobCols), worker, now, now)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return j, err
}

// HeartbeatJob records that the job's worker is alive, and answers whether it must stop:
// someone asked to cancel the job, or it is no longer running (its heartbeats stopped for long
// enough that it was marked interrupted, so another may already run in its place).
func (s *Store) HeartbeatJob(ctx context.Context, id string) (cancel bool, err error) {
	var c int
	err = s.db.DB.QueryRowContext(ctx, s.raw(`UPDATE jobs SET heartbeat_at = ? WHERE id = ? AND state = 'running' RETURNING cancel_requested`), s.ts(), id).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return c != 0, err
}

// JobProgress sets a job's one-line progress and cost so far, and adds lines to its log,
// keeping the newest MaxJobLog lines.
func (s *Store) JobProgress(ctx context.Context, id, progress string, costUSD float64, lines string) error {
	return s.inTx(ctx, func(tx *Tx) error {
		var log string
		if err := tx.Tx.QueryRowContext(ctx, s.raw(`SELECT log FROM jobs WHERE id = ?`), id).Scan(&log); err != nil {
			return err
		}
		log += lines
		parts := strings.SplitAfter(log, "\n")
		if parts[len(parts)-1] == "" {
			parts = parts[:len(parts)-1]
		}
		if len(parts) > MaxJobLog {
			log = strings.Join(parts[len(parts)-MaxJobLog:], "")
		}
		_, err := tx.Tx.ExecContext(ctx, s.raw(`UPDATE jobs SET progress = CASE WHEN ? = '' THEN progress ELSE ? END, cost_usd = ?, log = ? WHERE id = ?`),
			progress, progress, costUSD, log, id)
		return err
	})
}

// FinishJob ends a running job in state with its result and error text.
func (s *Store) FinishJob(ctx context.Context, id string, state JobState, result any, errText string, costUSD float64) error {
	_, err := s.db.DB.ExecContext(ctx, s.raw(`UPDATE jobs SET state = ?, result = ?, error = ?, cost_usd = ?, finished_at = ? WHERE id = ? AND state = 'running'`),
		state, mustJSON(result), errText, costUSD, s.ts(), id)
	return err
}

// SweepJobs marks running jobs whose heartbeat is older than stale as interrupted: their worker
// stopped. They are never run again unless a person starts them again.
func (s *Store) SweepJobs(ctx context.Context, stale time.Duration) (int, error) {
	cut := s.now().Add(-stale).Format(time.RFC3339Nano)
	res, err := s.db.DB.ExecContext(ctx, s.raw(`UPDATE jobs SET state = 'interrupted', finished_at = ?, error = 'its worker stopped while it ran'
		WHERE state = 'running' AND heartbeat_at < ?`), s.ts(), cut)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// JobAwaiting is a paid job whose estimate waits for a person to confirm it.
const JobAwaiting JobState = "awaiting_confirmation"

// JobEstimate is what a paid job will cost, as its estimate pass found, and whether a person
// confirmed it.
type JobEstimate struct {
	What      string    `json:"what,omitempty"`
	USD       float64   `json:"usd"`
	LimitUSD  float64   `json:"limit_usd"`
	At        time.Time `json:"at"`
	Confirmed bool      `json:"confirmed"`
}

// AwaitConfirmation ends a job's estimate pass: it waits, with its estimate, for a person.
func (s *Store) AwaitConfirmation(ctx context.Context, id string, est JobEstimate) error {
	_, err := s.db.DB.ExecContext(ctx, s.raw(`UPDATE jobs SET state = ?, estimate = ?, progress = ? WHERE id = ? AND state = 'running'`),
		JobAwaiting, mustJSON(est), fmt.Sprintf("estimate $%.4f: %s", est.USD, est.What), id)
	return err
}

// ConfirmJob queues an awaiting job again with its estimate confirmed, so its next pass may
// spend up to it. It answers ErrNotPending for a job that isn't waiting.
func (s *Store) ConfirmJob(ctx context.Context, id string, est JobEstimate) error {
	est.Confirmed = true
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET state = ?, estimate = ?, worker = '' WHERE @scope AND id = ? AND state = ?`, JobQueued, mustJSON(est), id, JobAwaiting)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return fmt.Errorf("%w: another job holds its lock now", ErrJobConflict)
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("job %s: %w", id, ErrNotPending)
	}
	return nil
}

// AwaitingJobs are the jobs startedBy started whose estimates wait to be confirmed, for
// notifications.
func (s *Store) AwaitingJobs(ctx context.Context, startedBy string, limit int) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE @scope AND started_by = ? AND state = ?
		ORDER BY created_at DESC LIMIT `+fmt.Sprint(max(limit, 1)), startedBy, JobAwaiting)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// FinishedJobsSince are the project's jobs that ended after t, for notifications.
func (s *Store) FinishedJobsSince(ctx context.Context, startedBy string, t time.Time, limit int) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE @scope AND started_by = ? AND finished_at > ? AND state IN ('succeeded', 'failed', 'interrupted')
		ORDER BY finished_at DESC LIMIT `+fmt.Sprint(max(limit, 1)), startedBy, t.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// Spend is what one person's jobs of one kind cost.
type Spend struct {
	Kind, StartedBy string
	Jobs            int     // jobs that cost anything
	TotalUSD        float64 // ever
	RecentUSD       float64 // started since the time asked
}

// JobSpend is what the project's jobs cost, by kind and person: in all, and those started
// since t. Jobs that cost nothing are left out, and so are dry runs (inputs with "fake":
// true), whose made-up model calls report made-up costs.
func (s *Store) JobSpend(ctx context.Context, t time.Time) ([]Spend, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, started_by, COUNT(*), SUM(cost_usd), SUM(CASE WHEN created_at >= ? THEN cost_usd ELSE 0 END)
		FROM jobs WHERE @scope AND cost_usd > 0 AND inputs NOT LIKE '%"fake":true%' GROUP BY kind, started_by ORDER BY kind, started_by`, t.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Spend
	for rows.Next() {
		var sp Spend
		if err := rows.Scan(&sp.Kind, &sp.StartedBy, &sp.Jobs, &sp.TotalUSD, &sp.RecentUSD); err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}
