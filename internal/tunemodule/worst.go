package tunemodule

import (
	"cmp"
	"context"
	"path/filepath"
	"slices"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/runs"
)

// Where a tuned model did worst, by category, from the answers its evaluation saved: each test
// answer scored as on the examples page (tuned minus base on the gate's metric, or the mean of
// every measure), grouped by its record's category.

// categoryScore is one category's mean change and its number of test answers. Category ""
// means the record has none, or no longer exists.
type categoryScore struct {
	Category string
	Mean     float64
	N        int
}

// worstCategories are the lowest 3 categories of a run's evaluation, and how many test
// answers there were in all.
func worstCategories(ctx context.Context, st *curation.Store, projectDir, run string) ([]categoryScore, int, error) {
	outs, err := eval.LoadOutputs(filepath.Join(projectDir, artifacts.Runs.Rel(), run, "eval", "outputs.jsonl"))
	if err != nil {
		return nil, 0, err
	}
	metric := ""
	if m, err := runs.Load(filepath.Join(projectDir, artifacts.Runs.Rel()), run); err == nil {
		metric = m.Config.Gate.Metric
	}
	var tests []exampleView
	var ids []string
	for _, x := range orderExamples(outs, metric) {
		if x.Set == "test" {
			tests = append(tests, x)
			ids = append(ids, x.ID)
		}
	}
	category := map[string]string{}
	if len(ids) > 0 {
		recs, err := st.List(ctx, curation.Filter{IDs: ids})
		if err != nil {
			return nil, 0, err
		}
		for _, r := range recs {
			category[r.ID] = r.Category
		}
	}
	sum, n := map[string]float64{}, map[string]int{}
	for _, x := range tests {
		c := category[x.ID]
		sum[c] += x.Diff
		n[c]++
	}
	var out []categoryScore
	for c, k := range n {
		out = append(out, categoryScore{c, sum[c] / float64(k), k})
	}
	slices.SortFunc(out, func(a, b categoryScore) int {
		return cmp.Or(cmp.Compare(a.Mean, b.Mean), cmp.Compare(a.Category, b.Category))
	})
	return out[:min(len(out), 3)], len(tests), nil
}
