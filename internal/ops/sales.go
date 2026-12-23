package ops

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/sales"
)

// PrintIntents writes the 12 capture intents with their default tiers (ft sales intents).
func PrintIntents(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "INTENT\tTIER\tEXAMPLE")
	for _, in := range sales.Intents {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", in.Name, in.Tier, in.Example)
	}
	return tw.Flush()
}

// PackResult is one pack file's check.
type PackResult struct {
	Path    string   `json:"path"`
	Summary string   `json:"summary,omitempty"`
	HeldOut []string `json:"held_out,omitempty"`
	// Problem is why the pack failed ("" when it passed).
	Problem string `json:"problem,omitempty"`
}

// PackCheck validates pack files and reports what they define. With a store, it also refuses
// a pack whose content changed under a version records were already made with. It fails
// naming how many packs failed.
func PackCheck(ctx context.Context, e *Env, paths []string) ([]PackResult, error) {
	var res []PackResult
	failed := 0
	for _, path := range paths {
		p, err := sales.LoadPack(path)
		if err != nil {
			fmt.Fprintf(e.Out, "FAIL %v\n", err)
			res = append(res, PackResult{Path: path, Problem: err.Error()})
			failed++
			continue
		}
		r := PackResult{Path: path, Summary: p.Summary(), HeldOut: p.Excluded()}
		fmt.Fprintf(e.Out, "ok   %s: %s\n", path, r.Summary)
		if len(r.HeldOut) > 0 {
			fmt.Fprintf(e.Out, "     held out of training: %s\n", strings.Join(r.HeldOut, ", "))
		}
		if e.Store != nil {
			if h, _ := e.Store.PackHash(ctx, p.ID, p.Version); h != "" && h != p.Hash() {
				err := fmt.Errorf("pack %s version %d: %w: its content hash is %s, but records were made under version %d with hash %s", p.ID, p.Version, curation.ErrPackChanged, p.Hash(), p.Version, h)
				fmt.Fprintf(e.Out, "FAIL %v\n", err)
				r.Problem = err.Error()
				failed++
			}
		}
		res = append(res, r)
	}
	if failed > 0 {
		return res, fmt.Errorf("%d of %d packs failed", failed, len(paths))
	}
	return res, nil
}

// WorldInput generates a synthetic world (ft sales world).
type WorldInput struct {
	Pack       string `json:"pack"`
	Seed       int64  `json:"seed"`
	Split      string `json:"split"`
	Start      string `json:"start,omitempty"` // YYYY-MM-DD
	Days       int    `json:"days,omitempty"`
	Accounts   int    `json:"accounts,omitempty"`
	Collisions int    `json:"collisions,omitempty"`
	// Out is where to write it (default <extraction.worlds>/<id>.json); the app never sets it.
	Out string `json:"-"`
}

// WorldResult is a written world.
type WorldResult struct {
	Path  string       `json:"path"`
	World *sales.World `json:"-"`
}

// GenerateWorld generates a seeded world for a pack and writes it: the same pack, seed and
// split give the same bytes. rel shows a path as the person knows it.
func GenerateWorld(e *Env, in WorldInput, rel func(string) string) (*WorldResult, error) {
	qc, err := e.Quality("")
	if err != nil {
		return nil, err
	}
	env := harness.NewSalesEnv(qc)
	if qc.Extraction.Packs == "" {
		return nil, fmt.Errorf("this project has no sales packs (extraction.packs in %s)", DefaultQualityConfig)
	}
	p, err := env.Pack(in.Pack, 0)
	if err != nil {
		return nil, err
	}
	wo := sales.WorldOptions{Seed: in.Seed, Split: in.Split, Days: in.Days, Accounts: in.Accounts, CallNameCollisions: in.Collisions}
	if in.Start != "" {
		if wo.Start, err = time.ParseInLocation("2006-01-02", in.Start, sales.CST); err != nil {
			return nil, fmt.Errorf("--start: %w", err)
		}
	}
	w, err := sales.GenerateWorld(p, wo)
	if err != nil {
		return nil, err
	}
	path := in.Out
	if path == "" {
		path = filepath.Join(qc.Extraction.Worlds, w.ID+".json")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, w.Encode(), 0o644); err != nil {
		return nil, err
	}
	if rel == nil {
		rel = func(p string) string { return p }
	}
	fmt.Fprintf(e.Out, "wrote %s\n%s", rel(path), w.Summary())
	return &WorldResult{Path: path, World: w}, nil
}

// RecomputeInput re-scores a run's saved outputs (ft eval recompute).
type RecomputeInput struct {
	RunID string `json:"run_id"`
	// Config is a run config whose eval and gate sections replace the run's own.
	Config string `json:"config,omitempty"`
}

// Recompute re-scores saved outputs without calling the evaluated models (a judge metric
// still calls the judge), applies the gate and prints the results. It saves nothing.
func Recompute(ctx context.Context, e *Env, in RecomputeInput) (*eval.Results, error) {
	dir := e.runOptions().RunsDir
	m, err := LoadRun(e, in.RunID)
	if err != nil {
		return nil, err
	}
	c, gate := m.Config.Eval, m.Config.Gate
	if in.Config != "" {
		rc, err := runs.LoadConfig(in.Config)
		if err != nil {
			return nil, err
		}
		c, gate = rc.Eval, rc.Gate
	}
	var judge *llm.Client
	for _, mc := range c.Metrics {
		if mc.Type == "judge" {
			if judge, err = e.Client("judge"); err != nil {
				return nil, err
			}
		}
	}
	res, _, err := eval.Recompute(ctx, filepath.Join(dir, m.RunID, "eval", "outputs.jsonl"), c, judge)
	if err != nil {
		return nil, err
	}
	res.RunID = m.RunID
	if c.Mode == "rollout" {
		rollDir := filepath.Join(dir, m.RunID, "eval", "rollouts")
		recs, err := eval.LoadRollouts(rollDir)
		if err != nil {
			return nil, err
		}
		ag := eval.SummarizeRollouts(recs)
		ag.Dir = rollDir
		tasks := map[string]bool{}
		for _, r := range recs {
			tasks[r.Task] = true
			ag.Attempts = max(ag.Attempts, r.Attempt)
		}
		ag.Tasks = len(tasks)
		res.Agent = &ag
	}
	if c.Mode == "extraction" {
		x, err := RecomputeExtraction(ctx, e, dir, m, c)
		if err != nil {
			return nil, err
		}
		res.Extraction = x
		if prev, err := eval.LoadResults(filepath.Join(dir, m.RunID, "eval")); err == nil {
			res.BaseModel, res.TunedModel = prev.BaseModel, prev.TunedModel
		}
	}
	d := eval.Decide(res, gate)
	res.Decision = &d
	PrintResults(e.Out, res)
	return res, nil
}
