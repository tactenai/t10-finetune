// Package catalog keeps a project's artifact index (dataset versions, runs, evaluations and
// registered models) in step with the files. The files are written first, as they always
// were; then the index entry. Reindex rebuilds the index from the files after a crash or a
// manual change, and Check lists where they disagree.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/registry"
	"t10-finetune/internal/runs"
)

// Index is one project's index: its store handle and where its files are.
type Index struct {
	Store *curation.Store // scoped to the project
	Files artifacts.Store
}

func (x Index) dir(k artifacts.Kind) (string, error) {
	sc := x.Store.Scope()
	return x.Files.Dir(sc.Tenant, sc.Project, k)
}

func summary(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// DatasetEntry is a dataset version's index entry.
func DatasetEntry(v *datasets.Version) curation.ArtifactEntry {
	m := v.Manifest
	return curation.ArtifactEntry{Kind: curation.ArtifactDataset, Key: m.Version, CreatedAt: m.CreatedAt,
		Summary: summary(map[string]any{"counts": m.Counts, "excluded": m.Excluded, "seed": m.Seed, "leaks": len(m.Leaks)})}
}

// RunEntry is a run's index entry.
func RunEntry(m *runs.Manifest) curation.ArtifactEntry {
	return curation.ArtifactEntry{Kind: curation.ArtifactRun, Key: m.RunID, CreatedAt: m.SubmittedAt,
		Summary: summary(map[string]any{"dataset_version": m.DatasetVersion, "provider": m.Provider, "status": m.Job.Status,
			"base_model": m.Config.BaseModel, "job_id": m.Job.ID, "estimate_usd": m.Estimate.USD, "finished_at": finishedAt(m)})}
}

// finishedAt is when a run finished, as its index shows it, or "" while it hasn't.
func finishedAt(m *runs.Manifest) string {
	if m.FinishedAt.IsZero() {
		return ""
	}
	return m.FinishedAt.UTC().Format(time.RFC3339)
}

// EvaluationEntry is an evaluation's index entry, keyed by its run.
func EvaluationEntry(r *eval.Results) curation.ArtifactEntry {
	s := map[string]any{"base_model": r.BaseModel, "tuned_model": r.TunedModel, "judge_cost_usd": r.CostUSD}
	if r.Decision != nil {
		s["verdict"], s["reasons"] = r.Decision.Verdict, r.Decision.Reasons
	}
	return curation.ArtifactEntry{Kind: curation.ArtifactEvaluation, Key: r.RunID, CreatedAt: r.At, Summary: summary(s)}
}

// ModelEntry is a registered model's index entry, keyed by its run.
func ModelEntry(r *registry.Record) curation.ArtifactEntry {
	return curation.ArtifactEntry{Kind: curation.ArtifactModel, Key: r.RunID, CreatedAt: r.SubmittedAt,
		Summary: summary(map[string]any{"name": r.Name, "model_id": r.ModelID, "status": r.Status, "dataset_version": r.DatasetVersion,
			"base_model": r.BaseModel, "provider": r.Provider})}
}

// Scan reads every entry the project's files describe.
func (x Index) Scan() ([]curation.ArtifactEntry, error) {
	var out []curation.ArtifactEntry
	dsDir, err := x.dir(artifacts.Datasets)
	if err != nil {
		return nil, err
	}
	vs, err := datasets.List(dsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("datasets: %w", err)
	}
	for _, v := range vs {
		out = append(out, DatasetEntry(v))
	}
	runsDir, err := x.dir(artifacts.Runs)
	if err != nil {
		return nil, err
	}
	ms, err := runs.List(runsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("runs: %w", err)
	}
	for _, m := range ms {
		out = append(out, RunEntry(m))
		if r, err := eval.LoadResults(filepath.Join(runsDir, m.RunID, "eval")); err == nil {
			out = append(out, EvaluationEntry(r))
		}
	}
	regDir, err := x.dir(artifacts.Registry)
	if err != nil {
		return nil, err
	}
	rs, err := registry.All(regDir)
	if err != nil {
		return nil, fmt.Errorf("registry: %w", err)
	}
	for _, r := range rs {
		out = append(out, ModelEntry(r))
	}
	return out, nil
}

// Mismatch is a place where the index and the files disagree.
type Mismatch struct {
	Kind, Key string
	Problem   string // "no index entry", "no files", "stale entry"
}

func (m Mismatch) String() string { return fmt.Sprintf("%s %s: %s", m.Kind, m.Key, m.Problem) }

// Check compares the index with the files and changes nothing.
func (x Index) Check(ctx context.Context) ([]Mismatch, error) {
	files, err := x.Scan()
	if err != nil {
		return nil, err
	}
	rows, err := x.Store.Artifacts(ctx, "")
	if err != nil {
		return nil, err
	}
	have := map[[2]string]curation.ArtifactEntry{}
	for _, r := range rows {
		have[[2]string{r.Kind, r.Key}] = r
	}
	var out []Mismatch
	for _, f := range files {
		k := [2]string{f.Kind, f.Key}
		r, ok := have[k]
		switch {
		case !ok:
			out = append(out, Mismatch{f.Kind, f.Key, "no index entry"})
		case !sameJSON(r.Summary, f.Summary) || !r.CreatedAt.Equal(f.CreatedAt.UTC()):
			out = append(out, Mismatch{f.Kind, f.Key, "stale entry"})
		}
		delete(have, k)
	}
	for k := range have {
		out = append(out, Mismatch{k[0], k[1], "no files"})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return string(xb) == string(yb)
}

// Reindex makes the index match the files and returns what it fixed.
func (x Index) Reindex(ctx context.Context) ([]Mismatch, error) {
	files, err := x.Scan()
	if err != nil {
		return nil, err
	}
	fixed, err := x.Check(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if err := x.Store.PutArtifact(ctx, f); err != nil {
			return nil, err
		}
	}
	for _, m := range fixed {
		if m.Problem == "no files" {
			if err := x.Store.DeleteArtifact(ctx, m.Kind, m.Key); err != nil {
				return nil, err
			}
		}
	}
	return fixed, nil
}
