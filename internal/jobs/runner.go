package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/runs"
)

// ErrAwait ends a job's estimate pass at its first cost.
var ErrAwait = errors.New("waiting for a person to confirm the estimate")

// Gate is a job's estimate pass. Before it is confirmed, the first cost stops the job with
// ErrAwait and keeps the estimate; once confirmed, the job may spend up to what was confirmed.
type Gate struct {
	confirmed curation.JobEstimate
	// Estimate is what the estimate pass stopped at.
	Estimate curation.JobEstimate
}

// NewGate is the gate for a claimed job, from the estimate it carries.
func NewGate(j *curation.Job) *Gate {
	g := &Gate{}
	json.Unmarshal(j.Estimate, &g.confirmed)
	return g
}

// Check is an ops.Env's Confirm: what is about to be spent, and the spend limit.
func (g *Gate) Check(what string, usd, limit float64) error {
	if !g.confirmed.Confirmed {
		g.Estimate = curation.JobEstimate{What: what, USD: usd, LimitUSD: limit, At: time.Now().UTC()}
		return ErrAwait
	}
	if usd > g.confirmed.USD*1.01+0.0001 {
		return fmt.Errorf("the estimate grew since it was confirmed ($%.4f, confirmed $%.4f); start the job again for a new estimate", usd, g.confirmed.USD)
	}
	return nil
}

// ConfirmRun is an ops.Env's ConfirmRun.
func (g *Gate) ConfirmRun(plan *runs.Plan) (bool, error) {
	if err := g.Check(fmt.Sprintf("fine-tuning run %s (%s on %s)", plan.RunID, plan.Config.BaseModel, plan.Config.Provider), plan.Estimate.USD, plan.Config.SpendCapUSD); err != nil {
		return false, err
	}
	return true, nil
}

// InDir runs fn in dir, and goes back. The operations work with paths relative to the
// project's folder, as the CLI does in a project, so one process runs one job at a time.
func InDir(dir string, fn func() error) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	back, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	defer os.Chdir(back)
	return fn()
}

// Exec runs a claimed job's operation, writing its output to out and adding what it spends
// with spent. est is the estimate an estimate pass stopped at (err is then ErrAwait).
type Exec func(ctx context.Context, out *Log, spent func(usd float64)) (result any, est curation.JobEstimate, err error)

// Runner runs claimed jobs to their end. Its caller runs one job at a time: jobs change the
// working directory.
type Runner struct {
	Store *curation.Store
	// Heartbeat is how often a running job reports and checks for cancel (10s).
	Heartbeat time.Duration
	// Interrupt marks a job interrupted as soon as it stops because its process is stopping.
	// Without it the job is left running, for the next sweep to mark interrupted.
	Interrupt bool
}

// Run runs a running job (claimed, or started by a CLI command), records how it ended and
// returns the operation's error. succeeded, if not nil, runs after a job that succeeded and
// before it is marked so (the module queues follow-up jobs there).
func (r *Runner) Run(parent context.Context, j *curation.Job, exec Exec, succeeded func(ctx context.Context, result any, out *Log)) error {
	beat := r.Heartbeat
	if beat == 0 {
		beat = 10 * time.Second
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	out := NewLog(r.Store, j.ID)
	var cancelled atomic.Bool
	var cost float64
	var costMu sync.Mutex
	stop := make(chan struct{})
	go func() { // heartbeat, and stop when a person cancels or the job was marked interrupted
		t := time.NewTicker(beat)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				costMu.Lock()
				c := cost
				costMu.Unlock()
				out.Flush(ctx, c)
				if req, err := r.Store.HeartbeatJob(parent, j.ID); err == nil && req {
					cancelled.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	result, est, err := exec(ctx, out, func(usd float64) {
		costMu.Lock()
		cost += usd
		costMu.Unlock()
	})
	close(stop)
	costMu.Lock()
	total := cost
	costMu.Unlock()
	out.Flush(parent, total)
	switch {
	case errors.Is(err, ErrAwait):
		r.Store.AwaitConfirmation(parent, j.ID, est)
	case cancelled.Load() || (err != nil && errors.Is(err, context.Canceled) && parent.Err() == nil):
		r.Store.FinishJob(parent, j.ID, curation.JobCancelled, result, "cancelled by a person", total)
	case parent.Err() != nil && r.Interrupt:
		r.Store.FinishJob(context.WithoutCancel(parent), j.ID, curation.JobInterrupted, result, "the server stopped while it ran", total)
	case parent.Err() != nil:
		// The process is stopping: leave the job running; the next sweep marks it interrupted.
	case err != nil:
		r.Store.FinishJob(parent, j.ID, curation.JobFailed, result, err.Error(), total)
	default:
		if succeeded != nil {
			succeeded(parent, result, out)
			out.Flush(parent, total)
		}
		r.Store.FinishJob(parent, j.ID, curation.JobSucceeded, result, "", total)
	}
	if cancelled.Load() && err == nil {
		err = context.Canceled
	}
	return err
}

// Log collects an operation's output and writes it to its job's log and progress.
type Log struct {
	root    *curation.Store
	id      string
	mu      sync.Mutex
	pending strings.Builder
	last    string          // the last whole line written
	partial strings.Builder // what was written after it, before the next newline
	done    int             // items done of total, when the operation reports them
	total   int
	discard *bytes.Buffer // for operations run outside a job
}

// NewLog is the log of job id.
func NewLog(root *curation.Store, id string) *Log { return &Log{root: root, id: id} }

// DiscardLog is a log that only collects into buf, for an operation run outside a job.
func DiscardLog(buf *bytes.Buffer) *Log { return &Log{discard: buf} }

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.discard != nil {
		return l.discard.Write(p)
	}
	l.pending.Write(p)
	// Output can arrive in pieces of a line: the progress is the last whole line, so a piece
	// such as ")" never stands for it.
	for _, c := range string(p) {
		if c != '\n' {
			l.partial.WriteRune(c)
			continue
		}
		if line := strings.TrimSpace(l.partial.String()); line != "" {
			l.last = line
		}
		l.partial.Reset()
	}
	return len(p), nil
}

// Last is the last whole line written.
func (l *Log) Last() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

// Progress is an ops.Env's Progress: items done of total.
func (l *Log) Progress(done, total int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.done, l.total = done, total
}

// progress is the job's one-line progress: items done of total, when known, and the last line.
func (l *Log) progress() string {
	if l.total <= 0 {
		return l.last
	}
	p := fmt.Sprintf("%d/%d", l.done, l.total)
	if l.last != "" {
		p += " · " + l.last
	}
	return p
}

// Flush writes what was written since the last flush, the progress and the cost so far.
func (l *Log) Flush(ctx context.Context, cost float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.discard != nil || l.root == nil {
		return
	}
	text := l.pending.String()
	l.pending.Reset()
	l.root.JobProgress(context.WithoutCancel(ctx), l.id, l.progress(), cost, text)
}
