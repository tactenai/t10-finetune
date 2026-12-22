package tunemodule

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

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/catalog"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/projectcfg"
	"t10-finetune/internal/providers"
	_ "t10-finetune/internal/providers/fake"  // the offline provider: no keys, no cost
	_ "t10-finetune/internal/providers/river" // River AI, through its Python worker
	"t10-finetune/internal/quality"
	"t10-finetune/internal/runs"
)

// Worker runs queued jobs, one at a time, each in its project's folder on the artifact volume
// (the operations work with paths relative to it, as the CLI does in a project). More workers
// are more replicas. Between jobs it polls unfinished fine-tuning runs.
type Worker struct {
	Root  *curation.Store
	Files artifacts.Volume
	ID    string
	// Tokens is the module's service token, for the model gateway.
	Tokens llm.TokenFunc
	// Models builds a model client; nil uses the project's settings, the dry-run model when a
	// job asks for fake, and the gateway (or a direct endpoint) otherwise. Tests replace it.
	Models func(settings projectcfg.Settings, role string, fake bool, limit float64) (*llm.Client, error)
	// Heartbeat is how often a running job reports and checks for cancel (10s); Poll how often
	// an idle worker looks for jobs (2s); Stale how old a heartbeat may be before its job is
	// marked interrupted (60s); RefreshEvery how often unfinished runs are polled (1m).
	Heartbeat, Poll, Stale, RefreshEvery time.Duration
	Logf                                 func(string, ...any)
	// NoFollowUps stops the worker queueing jobs by itself when one ends (followups.go).
	// Tests of single jobs set it, so the job they mean to run next is the one that runs.
	NoFollowUps bool

	mu sync.Mutex // one job at a time: jobs change the working directory
}

// ProbeEvery is how often the worker checks model access.
var ProbeEvery = 10 * time.Minute

// errAwait ends a job's estimate pass at its first cost.
var errAwait = errors.New("waiting for a person to confirm the estimate")

func (w *Worker) defaults() {
	if w.Heartbeat == 0 {
		w.Heartbeat = 10 * time.Second
	}
	if w.Poll == 0 {
		w.Poll = 2 * time.Second
	}
	if w.Stale == 0 {
		w.Stale = time.Minute
	}
	if w.RefreshEvery == 0 {
		w.RefreshEvery = time.Minute
	}
	if w.Logf == nil {
		w.Logf = func(string, ...any) {}
	}
}

// Run runs jobs until ctx ends. At the start and between jobs it marks jobs whose worker
// stopped as interrupted: a worker that restarts quickly finds its old job's heartbeat still
// fresh, so once at the start isn't enough.
func (w *Worker) Run(ctx context.Context) error {
	w.defaults()
	if err := writeReadiness(w.Files.Root); err != nil {
		w.Logf("worker: which providers are ready wasn't recorded: %v", err)
	}
	w.probeModels(ctx)
	if err := w.sweep(ctx); err != nil {
		return err
	}
	lastSweep, lastRefresh, lastProbe := time.Now(), time.Time{}, time.Now()
	for ctx.Err() == nil {
		if time.Since(lastSweep) >= w.Stale/2 {
			if err := w.sweep(ctx); err != nil {
				w.Logf("worker: %v", err)
			}
			lastSweep = time.Now()
		}
		ran, err := w.RunOnce(ctx)
		if err != nil {
			w.Logf("worker: %v", err)
		}
		if time.Since(lastProbe) >= ProbeEvery {
			w.probeModels(ctx)
			lastProbe = time.Now()
		}
		if time.Since(lastRefresh) >= w.RefreshEvery {
			w.RefreshRuns(ctx)
			lastRefresh = time.Now()
		}
		if !ran {
			select {
			case <-ctx.Done():
			case <-time.After(w.Poll):
			}
		}
	}
	return nil
}

func (w *Worker) sweep(ctx context.Context) error {
	n, err := w.Root.SweepJobs(ctx, w.Stale)
	if n > 0 {
		w.Logf("worker: %d jobs were running when their worker stopped; marked interrupted", n)
	}
	return err
}

// RunOnce claims and runs one queued job, and reports whether there was one.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	w.defaults()
	j, err := w.Root.ClaimJob(ctx, w.ID)
	if err != nil || j == nil {
		return false, err
	}
	w.run(ctx, j)
	return true, nil
}

// run runs a claimed job to its end and records how it ended.
func (w *Worker) run(parent context.Context, j *curation.Job) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	out := &jobLog{root: w.Root, id: j.ID}
	var cancelled atomic.Bool
	var cost float64
	var costMu sync.Mutex
	stop := make(chan struct{})
	go func() { // heartbeat, and stop when a person cancels or the job was marked interrupted
		t := time.NewTicker(w.Heartbeat)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				costMu.Lock()
				c := cost
				costMu.Unlock()
				out.flush(ctx, c)
				if req, err := w.Root.HeartbeatJob(parent, j.ID); err == nil && req {
					cancelled.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	result, est, err := w.execute(ctx, j, out, func(usd float64) {
		costMu.Lock()
		cost += usd
		costMu.Unlock()
	})
	close(stop)
	costMu.Lock()
	total := cost
	costMu.Unlock()
	out.flush(parent, total)
	switch {
	case errors.Is(err, errAwait):
		w.Root.AwaitConfirmation(parent, j.ID, est)
	case cancelled.Load() || (err != nil && errors.Is(err, context.Canceled) && parent.Err() == nil):
		w.Root.FinishJob(parent, j.ID, curation.JobCancelled, result, "cancelled by a person", total)
	case parent.Err() != nil:
		// The worker is stopping: leave the job running; the next worker marks it interrupted.
	case err != nil:
		w.Root.FinishJob(parent, j.ID, curation.JobFailed, result, err.Error(), total)
	default:
		w.followUps(parent, j, result, out)
		out.flush(parent, total)
		w.Root.FinishJob(parent, j.ID, curation.JobSucceeded, result, "", total)
	}
}

// execute runs the job's operation in its project's folder.
func (w *Worker) execute(ctx context.Context, j *curation.Job, out *jobLog, spent func(float64)) (any, curation.JobEstimate, error) {
	var est curation.JobEstimate
	kind, ok := JobKinds[j.Kind]
	if !ok {
		return nil, est, fmt.Errorf("unknown job kind %q", j.Kind)
	}
	var common JobInputs
	json.Unmarshal(j.Inputs, &common)
	row, err := w.Root.For(curation.Scope{Tenant: j.Tenant}).ProjectRow(ctx, j.Project)
	if err != nil {
		return nil, est, err
	}
	dir, err := w.Files.ProjectDir(j.Tenant, j.Project)
	if err != nil {
		return nil, est, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, est, err
	}
	back, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		return nil, est, err
	}
	defer os.Chdir(back)

	st := w.Root.For(curation.Scope{Tenant: j.Tenant, Project: j.Project})
	st.SetReviewers(row.Settings.Reviewers)
	st.SetOperators(row.Settings.Operators)
	var confirmed curation.JobEstimate
	json.Unmarshal(j.Estimate, &confirmed)
	starter := curation.Author{Name: j.StartedBy, Kind: curation.Human}
	check := func(what string, usd, limit float64) error {
		if !confirmed.Confirmed {
			est = curation.JobEstimate{What: what, USD: usd, LimitUSD: limit, At: time.Now().UTC()}
			return errAwait
		}
		if usd > confirmed.USD*1.01+0.0001 {
			return fmt.Errorf("the estimate grew since it was confirmed ($%.4f, confirmed $%.4f); start the job again for a new estimate", usd, confirmed.USD)
		}
		return nil
	}
	e := &ops.Env{
		Store: st, Project: j.Project, Out: out, RegistryDir: artifacts.Registry.Rel(),
		Quality: func(path string) (quality.Config, error) {
			if path == "" {
				path = ops.DefaultQualityConfig
			}
			return harness.LoadQualityConfig("", path)
		},
		Client: func(role string) (*llm.Client, error) {
			c, err := w.client(row.Settings, role, common.Fake, common.SpendLimit)
			if err != nil {
				return nil, err
			}
			c.Record = func(purpose string, r llm.Result) {
				st.RecordLLMCall(context.Background(), purpose, r.Model, r.PromptVersion, r.CostUSD)
				spent(r.CostUSD)
			}
			return c, nil
		},
		Confirm: check,
		ConfirmRun: func(plan *runs.Plan) (bool, error) {
			if err := check(fmt.Sprintf("fine-tuning run %s (%s on %s)", plan.RunID, plan.Config.BaseModel, plan.Config.Provider), plan.Estimate.USD, plan.Config.SpendCapUSD); err != nil {
				return false, err
			}
			return true, nil
		},
		Provider: func(name string) (providers.Provider, error) {
			return providers.NewWith(name, providers.Options{Dir: func(k artifacts.Kind) (string, error) { return w.Files.Dir(j.Tenant, j.Project, k) }})
		},
		Reviewer:   func() (curation.Author, error) { return starter, nil },
		SpendLimit: common.SpendLimit,
	}
	result, err := kind.run(ctx, jobScope{Store: st, Settings: row.Settings, Dir: dir}, e, j.Inputs)
	// The files come first; now their index entries.
	if _, ierr := (catalog.Index{Store: st, Files: w.Files}).Reindex(context.WithoutCancel(ctx)); ierr != nil && err == nil {
		fmt.Fprintf(out, "warning: artifact index not updated: %v\n", ierr)
	}
	return result, est, err
}

// client builds a project's model client for a role.
func (w *Worker) client(s projectcfg.Settings, role string, fake bool, limit float64) (*llm.Client, error) {
	if w.Models != nil {
		return w.Models(s, role, fake, limit)
	}
	lc := s.Role(role)
	if limit <= 0 {
		limit = lc.SpendLimit
	}
	var mdl llm.Model
	if fake {
		mdl = &llm.Fake{ModelName: "dry-run", Respond: llm.DryRunResponder}
		if lc.Pricing == (llm.Pricing{}) {
			lc.Pricing = llm.Pricing{InputPerM: 1, OutputPerM: 2}
		}
	} else {
		model := lc.Model
		if model == "" {
			// A project without a model uses the gateway's fast alias; a direct endpoint needs one.
			if os.Getenv("FT_LLM_BASE_URL") != "" {
				return nil, fmt.Errorf("no model configured for %s: set it in the project's settings", role)
			}
			model = "fast"
		}
		m, err := llm.ForModule(model, w.Tokens)
		if err != nil {
			return nil, err
		}
		mdl = watched{Model: m, note: w.noteAccess}
	}
	return &llm.Client{Model: mdl, Pricing: lc.Pricing, MaxTokens: lc.MaxTokens, Temperature: lc.Temperature, Budget: &llm.Budget{LimitUSD: limit}}, nil
}

// RefreshRuns polls every project's unfinished fine-tuning runs once, so a run submitted
// before the worker restarted keeps its provider job and its status keeps moving; it never
// submits anything.
func (w *Worker) RefreshRuns(ctx context.Context) {
	w.defaults()
	ps, err := w.Root.AllOpenProjects(ctx)
	if err != nil {
		w.Logf("refresh runs: %v", err)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, p := range ps {
		dir, err := w.Files.Dir(p.Tenant, p.Name, artifacts.Runs)
		if err != nil {
			continue
		}
		ms, err := runs.List(dir)
		if err != nil {
			continue
		}
		for _, m := range ms {
			if m.Job.Status.Terminal() || m.Job.ID == "" {
				continue
			}
			j := &curation.Job{Tenant: p.Tenant, Project: p.Name, Kind: "run.refresh", Inputs: json.RawMessage(fmt.Sprintf(`{"run_id":%q}`, m.RunID)),
				Estimate: json.RawMessage(`{"confirmed":true}`)}
			var buf bytes.Buffer
			log := &jobLog{discard: &buf}
			result, _, err := w.execute(ctx, j, log, func(float64) {})
			if err != nil {
				w.Logf("refresh %s/%s run %s: %v", p.Tenant, p.Name, m.RunID, err)
				continue
			}
			var notes bytes.Buffer
			w.followUps(ctx, j, result, &notes)
			if notes.Len() > 0 {
				w.Logf("refresh %s/%s run %s: %s", p.Tenant, p.Name, m.RunID, strings.TrimSpace(notes.String()))
			}
		}
	}
}

// jobLog collects an operation's output and writes it to the job's log and progress.
type jobLog struct {
	root    *curation.Store
	id      string
	mu      sync.Mutex
	pending strings.Builder
	last    string          // the last whole line written
	partial strings.Builder // what was written after it, before the next newline
	discard *bytes.Buffer   // for runs polled outside a job
}

func (l *jobLog) Write(p []byte) (int, error) {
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

func (l *jobLog) flush(ctx context.Context, cost float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.discard != nil || l.root == nil {
		return
	}
	text := l.pending.String()
	l.pending.Reset()
	l.root.JobProgress(context.WithoutCancel(ctx), l.id, l.last, cost, text)
}
