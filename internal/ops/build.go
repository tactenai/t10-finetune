package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/sales"
)

// BuildInput freezes approved records into a dataset version (ft data build).
type BuildInput struct {
	Root  string  `json:"root,omitempty"` // default data/canonical
	Seed  int64   `json:"seed"`
	Train float64 `json:"train"`
	Val   float64 `json:"val"`
	Test  float64 `json:"test"`
}

// BuildDataset builds a content-hashed dataset version and reports what it left out.
func BuildDataset(ctx context.Context, e *Env, in BuildInput, rel func(string) string) (*datasets.Version, error) {
	qc, err := e.Quality("")
	if err != nil {
		return nil, err
	}
	root := in.Root
	if root == "" {
		root = e.runOptions().DatasetRoot
	}
	v, err := datasets.Build(ctx, e.Store, datasets.BuildOptions{OutDir: root, Project: e.Project, Seed: in.Seed, Ratios: datasets.Ratios{Train: in.Train, Val: in.Val, Test: in.Test},
		Check: TrainingCheck(qc), Strict: qc.StrictBuilds})
	if err != nil {
		return nil, err
	}
	m := v.Manifest
	if rel == nil {
		rel = func(p string) string { return p }
	}
	fmt.Fprintf(e.Out, "dataset version %s at %s\n  train %d · val %d · test %d\n", m.Version, rel(v.Dir), m.Counts[datasets.Train], m.Counts[datasets.Val], m.Counts[datasets.Test])
	if len(m.Excluded) > 0 {
		keys := make([]string, 0, len(m.Excluded))
		for k := range m.Excluded {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprint(e.Out, "  left out:")
		for _, k := range keys {
			fmt.Fprintf(e.Out, " %s %d;", k, m.Excluded[k])
		}
		fmt.Fprintln(e.Out)
	}
	if len(m.Leaks) > 0 {
		fmt.Fprintf(e.Out, "  warning: %d cross-split leaks; `ft data validate %s` lists them\n", len(m.Leaks), m.Version)
	}
	if out, err := e.Store.ApprovedWithOlderToolSets(ctx); err != nil {
		return nil, err
	} else if len(out) > 0 {
		fmt.Fprintf(e.Out, "  warning: %d approved sessions use an outdated tool set (re-review them on the Guidelines page)\n", len(out))
	}
	return v, nil
}

// TrainingCheck keeps evaluation data out of training. Records from evaluation worlds and
// held-out packs are left out (they are approved for gold sets and evaluation, so this is
// expected); a label that uses a criterion or field held out of training refuses the build.
func TrainingCheck(qc quality.Config) func(r *curation.Record) (string, error) {
	env := harness.NewSalesEnv(qc)
	return func(r *curation.Record) (string, error) {
		pv := r.Provenance
		if pv.World != "" && sales.SplitOfWorld(pv.World) != sales.SplitTrain {
			return "eval_world", nil
		}
		if pv.Pack == "" {
			return "", nil
		}
		for _, h := range qc.HeldOutPacks {
			if h == pv.Pack {
				return "held_out_pack", nil
			}
		}
		if qc.Extraction.Packs == "" {
			return "", nil
		}
		p, err := env.Pack(pv.Pack, pv.PackVersion)
		if err != nil {
			return "", err
		}
		for _, m := range r.Messages {
			for _, c := range m.ToolCalls {
				var l sales.Label
				json.Unmarshal(c.Arguments, &l)
				for _, mu := range l.Mutations {
					if cr, ok := p.Criterion(mu.Fields["criterion"]); ok && cr.ExcludeFromTraining {
						return "", fmt.Errorf("its label uses criterion %s %s, which is held out of training (%s)", cr.ID, cr.Label, sales.FlagExcluded)
					}
					if f, ok := p.PersonField(mu.Fields["person_field"]); ok && f.ExcludeFromTraining {
						return "", fmt.Errorf("its label uses person field %s %s, which is held out of training (%s)", f.ID, f.Label, sales.FlagExcluded)
					}
				}
			}
		}
		return "", nil
	}
}
