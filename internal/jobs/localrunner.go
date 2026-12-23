package jobs

import (
	"context"
	"fmt"
	"sync"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/runs"
)

// LocalProject is a project `review serve` runs jobs for.
type LocalProject struct {
	Name  string
	Dir   string          // the project's folder
	Store *curation.Store // its store
	// Env builds the operation's environment for a job: the project's settings, its model
	// clients (the dry-run model when fake) adding what they spend with spent, and the provider
	// files. The runner sets the output, progress, confirmation and reviewer.
	Env func(j *curation.Job, fake bool, spent func(usd float64)) (*ops.Env, error)
}

// LocalRunner runs the queued jobs of every project `review serve` serves, one at a time in
// the process: operations work in their project's folder. It sweeps jobs whose process is
// gone (a stopped server or CLI command) at its start and periodically.
type LocalRunner struct {
	Projects []LocalProject
	ID       string // the worker id jobs record, e.g. serve:<host>:<pid>
	// Fake runs every job with the dry-run model (review serve --fake).
	Fake bool
	// Heartbeat is how often a running job reports and checks for cancel (10s); Poll how often
	// an idle runner looks for jobs (1s); Stale how old a heartbeat may be before its job is
	// marked interrupted (60s).
	Heartbeat, Poll, Stale time.Duration
	Logf                   func(string, ...any)

	mu      sync.Mutex // one job at a time
	curMu   sync.Mutex
	current *curation.Job
}

func (r *LocalRunner) defaults() {
	if r.Heartbeat == 0 {
		r.Heartbeat = 10 * time.Second
	}
	if r.Poll == 0 {
		r.Poll = time.Second
	}
	if r.Stale == 0 {
		r.Stale = time.Minute
	}
	if r.Logf == nil {
		r.Logf = func(string, ...any) {}
	}
}

// Run runs jobs until ctx ends. A job running then is asked to stop at its next item and,
// once it has, marked interrupted: it isn't resumed.
func (r *LocalRunner) Run(ctx context.Context) error {
	r.defaults()
	r.Sweep(ctx)
	lastSweep := time.Now()
	for ctx.Err() == nil {
		if time.Since(lastSweep) >= r.Stale/2 {
			r.Sweep(ctx)
			lastSweep = time.Now()
		}
		ran, err := r.RunOnce(ctx)
		if err != nil && ctx.Err() == nil {
			r.Logf("jobs: %v", err)
		}
		if !ran {
			select {
			case <-ctx.Done():
			case <-time.After(r.Poll):
			}
		}
	}
	return nil
}

// Sweep marks every project's jobs whose heartbeat stopped as interrupted.
func (r *LocalRunner) Sweep(ctx context.Context) {
	r.defaults()
	for _, p := range r.Projects {
		if n, err := p.Store.SweepJobs(ctx, r.Stale); err != nil {
			if ctx.Err() != nil {
				return // stopping
			}
			r.Logf("jobs: %s: %v", p.Name, err)
		} else if n > 0 {
			r.Logf("jobs: %s: %d jobs were running when their process stopped; marked interrupted", p.Name, n)
		}
	}
}

// RunOnce claims and runs one queued job, from any project, and reports whether there was one.
func (r *LocalRunner) RunOnce(ctx context.Context) (bool, error) {
	r.defaults()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.Projects {
		j, err := p.Store.ClaimJob(ctx, r.ID)
		if err != nil {
			return false, err
		}
		if j == nil {
			continue
		}
		r.setCurrent(j)
		defer r.setCurrent(nil)
		run := Runner{Store: p.Store, Heartbeat: r.Heartbeat, Interrupt: true}
		run.Run(ctx, j, func(ctx context.Context, out *Log, spent func(float64)) (any, curation.JobEstimate, error) {
			return r.execute(ctx, j, out, spent)
		}, nil)
		return true, nil
	}
	return false, nil
}

func (r *LocalRunner) setCurrent(j *curation.Job) {
	r.curMu.Lock()
	defer r.curMu.Unlock()
	r.current = j
}

// Running is the job running now, if any.
func (r *LocalRunner) Running() *curation.Job {
	r.curMu.Lock()
	defer r.curMu.Unlock()
	return r.current
}

func (r *LocalRunner) project(name string) (LocalProject, bool) {
	for _, p := range r.Projects {
		if p.Name == name {
			return p, true
		}
	}
	return LocalProject{}, false
}

// execute runs a job's operation in its project's folder.
func (r *LocalRunner) execute(ctx context.Context, j *curation.Job, out *Log, spent func(float64)) (any, curation.JobEstimate, error) {
	var none curation.JobEstimate
	kind, ok := LocalKinds[j.Kind]
	if !ok {
		return nil, none, fmt.Errorf("unknown job kind %q", j.Kind)
	}
	p, ok := r.project(j.Project)
	if !ok {
		return nil, none, fmt.Errorf("project %q isn't served here", j.Project)
	}
	inputs := j.Inputs
	c := CommonOf(inputs)
	if r.Fake && !c.Fake {
		var err error
		if inputs, err = WithKey(inputs, "fake", true); err != nil {
			return nil, none, err
		}
		c.Fake = true
	}
	e, err := p.Env(j, c.Fake, spent)
	if err != nil {
		return nil, none, err
	}
	gate := NewGate(j)
	e.Out, e.Progress = out, out.Progress
	if e.Spent == nil {
		e.Spent = spent
	}
	e.Confirm, e.ConfirmRun = gate.Check, gate.ConfirmRun
	if c.Fake {
		// Nothing the dry-run model does costs money: no estimate pass. A fine-tuning run is
		// the provider's, so only the fake provider's runs skip it.
		e.Confirm = func(string, float64, float64) error { return nil }
		e.ConfirmRun = func(plan *runs.Plan) (bool, error) {
			if plan.Config.Provider == "fake" {
				return true, nil
			}
			return gate.ConfirmRun(plan)
		}
	}
	starter := curation.Author{Name: j.StartedBy, Kind: curation.Human}
	e.Reviewer = func() (curation.Author, error) { return starter, nil }
	if c.SpendLimit > 0 {
		e.SpendLimit = c.SpendLimit
	}
	var result any
	err = InDir(p.Dir, func() error {
		var err error
		result, err = kind.Run(ctx, Local{Store: p.Store, Dir: p.Dir}, e, inputs)
		return err
	})
	return result, gate.Estimate, err
}

// Stop waits up to wait for the runner, whose context has ended, to finish its job, and
// returns the job still running after that, if any: the next start's sweep marks it
// interrupted.
func (r *LocalRunner) Stop(done <-chan struct{}, wait time.Duration) *curation.Job {
	select {
	case <-done:
		return nil
	case <-time.After(wait):
		return r.Running()
	}
}
