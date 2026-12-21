package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"t10-finetune/internal/providers"
	"t10-finetune/internal/registry"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/workspace"
)

// LoadRun reads a run by ID, or a manifest path (*.json), refusing a run from another project.
func LoadRun(e *Env, ref string) (*runs.Manifest, error) {
	var m *runs.Manifest
	var err error
	if strings.HasSuffix(ref, ".json") {
		m, err = runs.LoadFile(ref)
	} else {
		m, err = runs.Load(e.runOptions().RunsDir, ref)
	}
	if err != nil {
		return nil, err
	}
	if err := workspace.CheckProject("run", m.RunID, m.Project, e.Project); err != nil {
		return nil, err
	}
	return m, nil
}

// SubmitInput starts a fine-tuning run (ft run submit), or runs again a finished one with
// exactly the same config, dataset version and seed (ft run resubmit, From set).
type SubmitInput struct {
	Config string `json:"config,omitempty"` // a run config file
	// ConfigText is a run config itself, in place of a file.
	ConfigText []byte `json:"-"`
	From       string `json:"from,omitempty"` // a run ID or manifest to run again
	// Dataset is the dataset version to train on, in place of the config's; a run submitted
	// again (From) always uses its own.
	Dataset string `json:"dataset,omitempty"`
}

// SubmitRun checks, estimates, confirms (ConfirmRun), uploads and starts a billed job. A run
// with the same inputs that hasn't failed is reported, not started again.
func SubmitRun(ctx context.Context, e *Env, in SubmitInput) (*runs.Manifest, error) {
	var cfg *runs.Config
	replica, from := 0, ""
	switch {
	case in.From != "" && in.Dataset != "":
		return nil, errors.New("a run submitted again uses its own dataset version; give a run config to choose another")
	case in.From != "":
		m, err := LoadRun(e, in.From)
		if err != nil {
			return nil, err
		}
		if replica, err = runs.NextReplica(e.runOptions().RunsDir, m); err != nil {
			return nil, err
		}
		c := m.Config
		cfg, from = &c, m.RunID
	case in.Config != "" || in.ConfigText != nil:
		var err error
		if in.ConfigText != nil {
			cfg, err = runs.ParseConfig(in.ConfigText)
		} else {
			cfg, err = runs.LoadConfig(in.Config)
		}
		if err != nil {
			return nil, err
		}
		if in.Dataset != "" {
			cfg.Dataset = in.Dataset
		}
	default:
		return nil, errors.New("a run config or a run to run again is required")
	}
	o := e.runOptions()
	out := e.Out
	p, err := e.Provider(cfg.Provider)
	if err != nil {
		return nil, err
	}
	plan, err := runs.Prepare(ctx, cfg, p, replica, o)
	if err != nil {
		return nil, err
	}
	for _, f := range plan.Findings {
		for _, m := range f.Matches {
			fmt.Fprintf(out, "sensitive (allowed): %s %s: %s %s\n", f.Split, f.RecordID, m.Name, m.Match)
		}
	}
	if ex := plan.Existing; ex != nil && ex.Job.Status != providers.StatusFailed && ex.Job.Status != providers.StatusCancelled {
		fmt.Fprintf(out, "a run with these exact inputs already exists; not starting another job\n")
		PrintStatus(out, ex)
		return ex, nil
	}
	fmt.Fprintf(out, "run %s: %s on %s (%s), dataset %s\n", plan.RunID, cfg.BaseModel, p.Name(), cfg.Method, plan.Version.Manifest.Version)
	fmt.Fprintf(out, "  %d training examples, ~%d tokens; estimated cost $%.2f (cap $%.2f) — %s\n",
		plan.Stats.TrainExamples, plan.Stats.TrainTokens, plan.Estimate.USD, cfg.SpendCapUSD, plan.Estimate.Basis)
	if st := plan.Stats; st.Sessions > 0 {
		fmt.Fprintf(out, "  %d agent sessions: %d assistant turns trained on, %d masked; loss on ~%d of ~%d tokens (cost covers all tokens processed)\n",
			st.Sessions, st.TrainedTurns, st.MaskedTurns, st.TrainedTokens, st.TrainTokens)
	}
	confirmed, err := e.ConfirmRun(plan)
	if err != nil {
		return nil, err
	}
	m, _, err := runs.Submit(ctx, plan, confirmed)
	if errors.Is(err, runs.ErrNotConfirmed) {
		return nil, err
	}
	if m != nil {
		if from != "" {
			m.ReproducedFrom = from
			runs.Save(o.RunsDir, m)
		}
		PrintStatus(out, m)
	}
	return m, err
}

// RefreshRun polls the provider once and updates the run's manifest; a finished run is
// registered. It never submits anything.
func RefreshRun(ctx context.Context, e *Env, runID string) (*runs.Manifest, error) {
	m, err := LoadRun(e, runID)
	if err != nil {
		return nil, err
	}
	p, err := e.Provider(m.Provider)
	if err != nil {
		return nil, err
	}
	if err := runs.Refresh(ctx, p, e.runOptions().RunsDir, m); err != nil {
		return nil, err
	}
	PrintStatus(e.Out, m)
	if m.Job.Status.Terminal() {
		return m, Register(e, m.RunID)
	}
	return m, nil
}

// CancelRun cancels the run's provider job.
func CancelRun(ctx context.Context, e *Env, runID string) (*runs.Manifest, error) {
	m, err := LoadRun(e, runID)
	if err != nil {
		return nil, err
	}
	p, err := e.Provider(m.Provider)
	if err != nil {
		return nil, err
	}
	if err := runs.Cancel(ctx, p, e.runOptions().RunsDir, m); err != nil {
		return nil, err
	}
	PrintStatus(e.Out, m)
	return m, Register(e, m.RunID)
}

// Register writes (or refreshes) the registry record for a run.
func Register(e *Env, runID string) error {
	r, err := registry.FromRun(e.runOptions().RunsDir, runID)
	if err != nil {
		return err
	}
	if err := workspace.CheckProject("run", r.RunID, r.Project, e.Project); err != nil {
		return err
	}
	dir := e.registryDir()
	if err := registry.Save(dir, r); err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "registered %s in %s/\n", runID, dir)
	return nil
}

// PrintStatus prints a run's job status and result.
func PrintStatus(w io.Writer, m *runs.Manifest) {
	fmt.Fprintf(w, "%s: %s (provider: %s", m.RunID, m.Job.Status, m.Job.ProviderStatus)
	if m.Job.ID != "" {
		fmt.Fprintf(w, ", job %s", m.Job.ID)
	}
	fmt.Fprintln(w, ")")
	if m.Job.Message != "" {
		fmt.Fprintf(w, "  provider says: %s\n", m.Job.Message)
	}
	if m.Result != nil {
		loc := m.Result.ModelID
		if m.Result.URL != "" && m.Result.URL != loc {
			loc = strings.TrimSpace(loc + " " + m.Result.URL)
		}
		fmt.Fprintf(w, "  result: %s %s\n", m.Result.Type, loc)
	}
}
