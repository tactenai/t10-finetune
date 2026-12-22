package tunemodule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/sourcing"
)

// Follow-ups: jobs the module queues by itself when one ends, so a project moves to its next
// stage without a person starting each job. They are ordinary jobs: checked as the API checks
// them, under the same locks, started on behalf of whoever started the job that led to them,
// and cancellable. None spends money unconfirmed: checks skip the judge, and an evaluation
// waits for its estimate to be confirmed.

// followUps queues what comes after j, which succeeded with result, writing what it did or
// why it didn't to log.
func (w *Worker) followUps(ctx context.Context, j *curation.Job, result any, log io.Writer) {
	if w.NoFollowUps {
		return
	}
	switch {
	case addsDrafts(j.Kind) && draftsAdded(result) > 0:
		if f, err := w.queueAfter(ctx, j, j.StartedBy, "quality.run", map[string]any{"no_judge": true}); err != nil {
			fmt.Fprintf(log, "the free quality checks weren't queued: %v\n", err)
		} else if f != nil {
			fmt.Fprintf(log, "queued the free quality checks: job %s\n", f.ID)
		}
	case j.Kind == "run.refresh" || j.Kind == "run.submit":
		var r struct {
			RunID  string `json:"run_id"`
			Status string `json:"status"`
		}
		b, _ := json.Marshal(result)
		json.Unmarshal(b, &r)
		if r.Status == string(providers.StatusSucceeded) {
			w.evaluateAfter(ctx, j, r.RunID, log)
		}
	}
}

// draftsAdded is how many records a job's result says it added.
func draftsAdded(result any) int {
	switch r := result.(type) {
	case *sourcing.GenReport:
		return len(r.Created)
	case map[string]any:
		if n, ok := r["added"].(int); ok {
			return n
		}
	}
	return 0
}

// evaluateAfter queues the evaluation of a run that succeeded, for whoever started the run,
// unless it has one or had one, or its dataset has no test examples.
func (w *Worker) evaluateAfter(ctx context.Context, after *curation.Job, run string, log io.Writer) {
	st := w.Root.For(curation.Scope{Tenant: after.Tenant, Project: after.Project})
	if es, _ := st.Artifacts(ctx, curation.ArtifactEvaluation); hasKey(es, run) {
		return
	}
	jobs, err := st.Jobs(ctx, 1000)
	if err != nil {
		fmt.Fprintf(log, "the evaluation wasn't queued: %v\n", err)
		return
	}
	starter, fake, submit := "", false, ""
	for _, j := range jobs {
		var in, res struct {
			RunID string `json:"run_id"`
			Fake  bool   `json:"fake"`
		}
		json.Unmarshal(j.Inputs, &in)
		json.Unmarshal(j.Result, &res)
		if j.Kind == "evaluation.run" && in.RunID == run {
			return // one was queued before, by a person or by the module: don't ask again
		}
		if j.Kind == "run.submit" && res.RunID == run && starter == "" {
			// A dry run is evaluated with the dry-run model too.
			starter, fake, submit = j.StartedBy, in.Fake, j.ID
		}
	}
	if starter == "" {
		starter = after.StartedBy
	}
	if starter == "" {
		fmt.Fprintf(log, "the evaluation of run %s wasn't queued: no one is known to have started it\n", run)
		return
	}
	if empty, err := w.emptyTestSplit(after, run); err != nil {
		fmt.Fprintf(log, "the evaluation of run %s wasn't queued: %v\n", run, err)
		return
	} else if empty {
		fmt.Fprintf(log, "the evaluation of run %s wasn't queued: its dataset version has no test examples to evaluate on\n", run)
		return
	}
	inputs := map[string]any{"run_id": run}
	if fake {
		inputs["fake"] = true
	}
	if after.ID == "" && submit != "" {
		// Seen by the worker's polling, which isn't a job: it follows the run's submission.
		after = &curation.Job{ID: submit, Tenant: after.Tenant, Project: after.Project}
	}
	if f, err := w.queueAfter(ctx, after, starter, "evaluation.run", inputs); err != nil {
		fmt.Fprintf(log, "the evaluation of run %s wasn't queued: %v\n", run, err)
	} else if f != nil {
		fmt.Fprintf(log, "queued the evaluation of run %s: job %s, waiting for %s to confirm its estimate\n", run, f.ID, starter)
	}
}

func hasKey(es []curation.ArtifactEntry, key string) bool {
	for _, e := range es {
		if e.Key == key {
			return true
		}
	}
	return false
}

// emptyTestSplit reports whether the dataset version a run trained on has no test examples.
func (w *Worker) emptyTestSplit(j *curation.Job, run string) (bool, error) {
	dir, err := w.Files.ProjectDir(j.Tenant, j.Project)
	if err != nil {
		return false, err
	}
	m, err := runs.Load(filepath.Join(dir, artifacts.Runs.Rel()), run)
	if err != nil {
		return false, err
	}
	return testCount(dir, m.DatasetVersion) == 0, nil
}

// testCount is how many test examples a dataset version holds, or -1 when it can't be read.
func testCount(projectDir, version string) int {
	v, err := datasets.Resolve(filepath.Join(projectDir, artifacts.Datasets.Rel()), version)
	if err != nil {
		return -1
	}
	return v.Manifest.Counts[datasets.Test]
}

// queueAfter queues kind after job j, for starter, checking its inputs as the API would. It
// queues nothing, without an error, when a job of that kind is already queued or running.
func (w *Worker) queueAfter(ctx context.Context, j *curation.Job, starter, kind string, inputs map[string]any) (*curation.Job, error) {
	row, err := w.Root.For(curation.Scope{Tenant: j.Tenant}).ProjectRow(ctx, j.Project)
	if err != nil {
		return nil, err
	}
	dir, err := w.Files.ProjectDir(j.Tenant, j.Project)
	if err != nil {
		return nil, err
	}
	st := w.Root.For(curation.Scope{Tenant: j.Tenant, Project: j.Project})
	st.SetReviewers(row.Settings.Reviewers)
	st.SetOperators(row.Settings.Operators)
	b, err := json.Marshal(inputs)
	if err != nil {
		return nil, err
	}
	raw := json.RawMessage(b)
	k := JobKinds[kind]
	sc := jobScope{Store: st, Settings: row.Settings, Dir: dir}
	// The checks read paths relative to the project's folder, as the worker runs in it.
	back, _ := os.Getwd()
	if err := os.Chdir(dir); err == nil {
		defer os.Chdir(back)
	}
	if err := k.check(ctx, sc, raw); err != nil {
		return nil, err
	}
	if k.fix != nil {
		if raw, err = k.fix(sc, raw); err != nil {
			return nil, err
		}
	}
	f, err := st.CreateJobAfter(ctx, kind, lockFor(kind, raw), raw, map[string]any{}, curation.Author{Name: starter, Kind: curation.Human}, j.ID)
	if errors.Is(err, curation.ErrJobConflict) {
		return nil, nil // one is queued or running already
	}
	return f, err
}
