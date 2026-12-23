package ops

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/sales"
	"t10-finetune/internal/sourcing"
)

// ExtractionInput generates sales extraction records from a world (ft source generate
// extraction).
type ExtractionInput struct {
	World string `json:"world"`
	N     int    `json:"n"`
	Mode  string `json:"mode"`  // scenario (default) or teacher-labelled
	Batch int    `json:"batch"` // scenarios per teacher call
	// Fake writes template sentences instead of calling the teacher: no cost.
	Fake bool `json:"fake,omitempty"`
}

// GenerateExtraction makes N extraction records from a world: scenario-first (code builds the
// label, the teacher writes the sentence) or teacher-labelled. It stops at the spend limit, or
// between batches when cancelled, keeping what it made. rel shows a path as the person knows it.
func GenerateExtraction(ctx context.Context, e *Env, in ExtractionInput, rel func(string) string) (*sourcing.ExtractionReport, error) {
	if in.Mode == "" {
		in.Mode = "scenario"
	}
	if in.Mode != "scenario" && in.Mode != "teacher-labelled" {
		return nil, fmt.Errorf("--mode is scenario or teacher-labelled")
	}
	qc, err := e.Quality("")
	if err != nil {
		return nil, err
	}
	env := harness.NewSalesEnv(qc)
	if qc.Extraction.Worlds == "" {
		return nil, fmt.Errorf("this project has no sales settings (extraction in %s)", DefaultQualityConfig)
	}
	w, err := env.World(in.World)
	if err != nil {
		return nil, err
	}
	p, err := env.Pack(w.Pack, w.PackVersion)
	if err != nil {
		return nil, err
	}
	sbs, err := harness.LoadSandboxes(qc.Sandboxes)
	if err != nil {
		return nil, err
	}
	sb, ok := sbs["sales"]
	if !ok {
		return nil, fmt.Errorf("%s has no sandbox named sales", qc.Sandboxes)
	}
	g := &sourcing.ExtractionGenerator{Store: e.Store, Pack: p, World: w, WorldPath: env.WorldPath(w.ID), Sandbox: sb,
		TasksPath: filepath.Join(artifacts.Tasks.Rel(), w.ID+".jsonl"), Batch: in.Batch, Progress: e.Progress}
	if g.Weights, err = coverageWeights(ctx, e.Store, qc, p.ID); err != nil {
		return nil, err
	}
	if !in.Fake {
		c, err := e.Client("llm")
		if err != nil {
			return nil, err
		}
		calls := (in.N + max(g.Batch, 1) - 1) / max(g.Batch, 1)
		if in.Mode == "teacher-labelled" {
			calls = 2 * in.N
		}
		est := c.EstimateJob(calls, g.EstimatePromptChars())
		if err := e.Confirm(fmt.Sprintf("generate %d extraction records from %s", in.N, w.ID), est, c.Budget.LimitUSD); err != nil {
			return nil, err
		}
		g.Client = c
	}
	var rep *sourcing.ExtractionReport
	if in.Mode == "scenario" {
		rep, err = g.Scenarios(ctx, in.N)
	} else {
		rep, err = g.TeacherLabelled(ctx, in.N)
	}
	if rep != nil {
		if rel == nil {
			rel = func(p string) string { return p }
		}
		fmt.Fprintf(e.Out, "%s: %d scenarios, created %d draft records, skipped %d unusable replies, spent $%.4f\n", w.ID, rep.Scenarios, len(rep.Created), rep.Skipped, rep.CostUSD)
		for _, why := range sortedReasons(rep.SkipReason) {
			fmt.Fprintf(e.Out, "  skipped %d: %s\n", rep.SkipReason[why], why)
		}
		if rep.Stopped != "" {
			fmt.Fprintf(e.Out, "stopped early: %s (records made so far are kept)\n", rep.Stopped)
		}
		if in.Mode == "scenario" {
			fmt.Fprintf(e.Out, "  scenarios appended to %s\n", rel(g.TasksPath))
		}
	}
	return rep, err
}

func sortedReasons(m map[string]int) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return m[out[i]] > m[out[j]] || m[out[i]] == m[out[j]] && out[i] < out[j] })
	return out
}

// coverageWeights raises intents whose coverage cells for this pack are short of target.
func coverageWeights(ctx context.Context, s *curation.Store, qc quality.Config, pack string) (map[string]float64, error) {
	if len(qc.Coverage) == 0 {
		return nil, nil
	}
	recs, err := s.List(ctx, curation.Filter{})
	if err != nil {
		return nil, err
	}
	have := map[string]int{}
	for _, r := range recs {
		if r.State != curation.StateRejected {
			have[r.Category]++
		}
	}
	w := map[string]float64{}
	for cell, target := range qc.Coverage {
		parts := strings.Split(cell, "/")
		if len(parts) != 3 || parts[1] != pack {
			continue
		}
		if gap := target - have[cell]; gap > 0 {
			w[parts[0]] += float64(gap)
		}
	}
	for _, in := range sales.Intents {
		if _, ok := w[in.Name]; !ok {
			w[in.Name] = 1
		}
	}
	return w, nil
}
