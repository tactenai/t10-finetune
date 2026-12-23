package ops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/httpx"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/providers/river"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/sales"
	"t10-finetune/internal/workspace"
)

// EvalInput evaluates a finished run against its base model and applies the gate (ft eval run).
type EvalInput struct {
	RunID string `json:"run_id"`
	// Endpoint, TunedModel and KeyEnv say where the models are served, when the run's result
	// doesn't (an OpenAI-compatible endpoint, the tuned model's ID there, the key's variable).
	Endpoint   string `json:"endpoint,omitempty"`
	TunedModel string `json:"tuned_model,omitempty"`
	KeyEnv     string `json:"key_env,omitempty"`
}

// ResolveDataset reads a dataset version by reference, refusing one from another project.
func ResolveDataset(e *Env, ref string) (*datasets.Version, error) {
	v, err := datasets.Resolve(e.runOptions().DatasetRoot, ref)
	if err != nil {
		return nil, err
	}
	if err := workspace.CheckProject("dataset", v.Manifest.Version, v.Manifest.Project, e.Project); err != nil {
		return nil, err
	}
	return v, nil
}

// EvalRun scores the base and tuned models (chat, rollout or extraction, as the run's config
// says), applies the promotion gate, saves the results and registers the run.
func EvalRun(ctx context.Context, e *Env, in EvalInput) (*eval.Results, error) {
	dir := e.runOptions().RunsDir
	m, err := LoadRun(e, in.RunID)
	if err != nil {
		return nil, err
	}
	if m.Job.Status != providers.StatusSucceeded || m.Result == nil {
		return nil, fmt.Errorf("run %s is %s; evaluate after it succeeds (`ft run status %s`)", m.RunID, m.Job.Status, m.RunID)
	}
	v, err := ResolveDataset(e, m.DatasetVersion)
	if err != nil {
		return nil, err
	}
	if m.Config.Eval.Mode == "rollout" {
		return nil, evalRollouts(ctx, e, m, v, dir, in.Endpoint, in.TunedModel, in.KeyEnv)
	}
	if m.Config.Eval.Mode == "extraction" {
		return nil, evalExtraction(ctx, e, m, v, dir, in.Endpoint, in.TunedModel, in.KeyEnv)
	}
	test, err := SplitRecords(v, datasets.Test)
	if err != nil {
		return nil, err
	}
	if len(test) == 0 {
		return nil, fmt.Errorf("dataset %s has an empty test split", v.Manifest.Version)
	}
	sanity, err := eval.LoadJSONL(m.Config.Eval.SanitySet)
	if err != nil {
		return nil, fmt.Errorf("sanity set: %w", err)
	}
	base, tuned, err := evalModels(e, m, v, sanity, in.Endpoint, in.TunedModel, in.KeyEnv)
	if err != nil {
		return nil, err
	}
	var judge *llm.Client
	for _, mc := range m.Config.Eval.Metrics {
		if mc.Type == "judge" {
			if judge, err = e.Client("judge"); err != nil {
				return nil, err
			}
			n := 2 * (len(test) + len(sanity))
			if err := e.Confirm(fmt.Sprintf("judge %d outputs", n), judge.EstimateJob(n, 1500), judge.Budget.LimitUSD); err != nil {
				return nil, err
			}
			break
		}
	}
	outDir := filepath.Join(dir, m.RunID, "eval")
	r := &eval.Runner{Config: m.Config.Eval, Base: base, Tuned: tuned, Judge: judge, OutDir: outDir, Progress: e.Progress}
	res, err := r.Run(ctx, m.RunID, eval.ExamplesFrom("test", test), eval.ExamplesFrom("sanity", sanity))
	if err != nil {
		return nil, err
	}
	d := eval.Decide(res, m.Config.Gate)
	res.Decision = &d
	if err := eval.SaveResults(outDir, res); err != nil {
		return nil, err
	}
	PrintResults(e.Out, res)
	fmt.Fprintf(e.Out, "outputs saved to %s\n", filepath.Join(outDir, "outputs.jsonl"))
	return res, Register(e, m.RunID)
}

func SplitRecords(v *datasets.Version, split string) ([]eval.Record, error) {
	recs, err := v.Records(split)
	if err != nil {
		return nil, err
	}
	out := make([]eval.Record, len(recs))
	for i, r := range recs {
		out[i] = eval.Record{ID: r.ID, Messages: r.Messages}
	}
	return out, nil
}

// evalModels picks how to call the base and tuned models: the fake provider's simulated
// models, or an OpenAI-compatible endpoint (the provider's, or one given by flags).
func evalModels(e *Env, m *runs.Manifest, v *datasets.Version, sanity []eval.Record, url, tunedID, keyEnv string) (eval.Model, eval.Model, error) {
	if url == "" && m.Result.InferenceBaseURL == "fake://" {
		var all [][]eval.Record
		for _, sp := range datasets.Splits {
			recs, err := SplitRecords(v, sp)
			if err != nil {
				return nil, nil, err
			}
			all = append(all, recs)
		}
		return eval.NewFakeModel(m.Config.BaseModel, sanity), eval.NewFakeModel(m.Result.ModelID, append(all, sanity)...), nil
	}
	if url == "" && m.Result.InferenceBaseURL == "river://" {
		p, err := e.Provider(m.Provider)
		if err != nil {
			return nil, nil, err
		}
		rp, ok := p.(*river.Provider)
		if !ok {
			return nil, nil, fmt.Errorf("run result needs the river provider, got %s", m.Provider)
		}
		return riverModel{&river.Sampler{P: rp, BaseModel: m.Config.BaseModel, Label: m.Config.BaseModel}},
			riverModel{&river.Sampler{P: rp, BaseModel: m.Config.BaseModel, Checkpoint: m.Result.ModelID, Label: m.Result.ModelID}}, nil
	}
	if url == "" {
		url = m.Result.InferenceBaseURL
	}
	if keyEnv == "" {
		keyEnv = m.Result.InferenceKeyEnv
	}
	if tunedID == "" {
		tunedID = m.Result.ModelID
	}
	if url == "" || tunedID == "" {
		return nil, nil, fmt.Errorf("run result (%s) has no inference endpoint; pass --endpoint, --tuned-model and --key-env for where the tuned model is served", m.Result.Type)
	}
	if keyEnv == "" {
		keyEnv = "FT_EVAL_API_KEY"
	}
	key, err := providers.Credential(keyEnv)
	if err != nil {
		return nil, nil, err
	}
	b := &llm.OpenAICompatible{ModelName: m.Config.BaseModel, HTTP: httpx.New(url, key)}
	t := &llm.OpenAICompatible{ModelName: tunedID, HTTP: httpx.New(url, key)}
	return eval.APIModel{M: b}, eval.APIModel{M: t}, nil
}

func PrintResults(w io.Writer, res *eval.Results) {
	fmt.Fprintf(w, "base %s vs tuned %s\n", res.BaseModel, res.TunedModel)
	for _, part := range []struct {
		name string
		m    map[string]eval.Comparison
	}{{"test", res.Test}, {"sanity", res.Sanity}} {
		keys := make([]string, 0, len(part.m))
		for k := range part.m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			c := part.m[k]
			fmt.Fprintf(w, "  %-6s %-16s base %.3f  tuned %.3f  (%+.3f, n=%d)\n", part.name, k, c.Base, c.Tuned, c.Delta(), c.N)
		}
	}
	if res.Judge != nil {
		fmt.Fprintf(w, "  judge: %s (%s), cost $%.4f\n", res.Judge.Model, res.Judge.PromptVersion, res.CostUSD)
	}
	if ag := res.Agent; ag != nil {
		fmt.Fprintf(w, "  rollouts: %d held-out tasks × %d attempts\n", ag.Tasks, ag.Attempts)
		for _, side := range []struct {
			name string
			m    eval.AgentMetrics
		}{{"base", ag.Base}, {"tuned", ag.Tuned}} {
			cost := fmt.Sprintf("$%.4f", side.m.MeanCostUSD)
			if !side.m.CostKnown {
				cost = "unknown"
			}
			fmt.Fprintf(w, "  %-6s success %.3f (%d/%d, %d unverified)  invalid calls %.3f  disallowed %d  steps %.1f  cost/task %s\n",
				side.name, side.m.SuccessRate, side.m.Passed, side.m.Rollouts, side.m.Unverified, side.m.InvalidCallRate, side.m.DisallowedCalls, side.m.MeanSteps, cost)
		}
		if ag.Stopped != "" {
			fmt.Fprintf(w, "  stopped early: %s\n", ag.Stopped)
		}
		fmt.Fprintf(w, "  sessions saved in %s\n", ag.Dir)
	}
	if res.Extraction != nil {
		PrintExtraction(w, res.Extraction)
	}
	if d := res.Decision; d != nil {
		fmt.Fprintf(w, "gate: %s\n", d.Verdict)
		for _, r := range d.Reasons {
			fmt.Fprintf(w, "  - %s\n", r)
		}
	}
}

// AgentModels builds the base and tuned models as agents for rollouts.
func AgentModels(e *Env, m *runs.Manifest, url, tunedID, keyEnv string, budget *llm.Budget) (harness.Model, harness.Model, error) {
	switch {
	case url == "" && m.Result.InferenceBaseURL == "fake://":
		// The fake provider has no real model: both sides are the offline dry-run agent.
		return labeled{harness.DryRun{}, m.Config.BaseModel}, labeled{harness.DryRun{}, m.Result.ModelID}, nil
	case url == "" && m.Result.InferenceBaseURL == "river://":
		p, err := e.Provider(m.Provider)
		if err != nil {
			return nil, nil, err
		}
		rp, ok := p.(*river.Provider)
		if !ok {
			return nil, nil, fmt.Errorf("run result needs the river provider, got %s", m.Provider)
		}
		b, err := harness.NewRiverModel(m.Config.BaseModel, m.Config.BaseModel, &river.Sampler{P: rp, BaseModel: m.Config.BaseModel})
		if err != nil {
			return nil, nil, err
		}
		t, err := harness.NewRiverModel(m.Result.ModelID, m.Config.BaseModel, &river.Sampler{P: rp, BaseModel: m.Config.BaseModel, Checkpoint: m.Result.ModelID})
		return b, t, err
	}
	if url == "" {
		url = m.Result.InferenceBaseURL
	}
	if keyEnv == "" {
		keyEnv = m.Result.InferenceKeyEnv
	}
	if keyEnv == "" {
		keyEnv = "FT_EVAL_API_KEY"
	}
	if tunedID == "" {
		tunedID = m.Result.ModelID
	}
	if url == "" || tunedID == "" {
		return nil, nil, fmt.Errorf("run result (%s) has no inference endpoint; pass --endpoint, --tuned-model and --key-env", m.Result.Type)
	}
	key, err := providers.Credential(keyEnv)
	if err != nil {
		return nil, nil, err
	}
	return &harness.OpenAIModel{ModelName: m.Config.BaseModel, HTTP: httpx.New(url, key), Budget: budget},
		&harness.OpenAIModel{ModelName: tunedID, HTTP: httpx.New(url, key), Budget: budget}, nil
}

// evalRollouts evaluates a run as an agent: rollouts on held-out tasks plus the chat
// sanity set, then the rollout gate.
func evalRollouts(ctx context.Context, e *Env, m *runs.Manifest, v *datasets.Version, dir, url, tunedID, keyEnv string) error {
	rc := m.Config.Eval.Rollout
	if errs := eval.Validate(m.Config.Eval, m.Config.Gate); len(errs) > 0 {
		return fmt.Errorf("eval config: %s", strings.Join(errs, "; "))
	}
	limit := e.SpendLimit
	if limit <= 0 {
		limit = rc.SpendLimitUSD
	}
	budget := &llm.Budget{LimitUSD: limit}
	base, tuned, err := AgentModels(e, m, url, tunedID, keyEnv, budget)
	if err != nil {
		return err
	}
	tasks, err := harness.LoadTasks(rc.Tasks)
	if err != nil {
		return err
	}
	sandboxes, err := harness.LoadSandboxes(rc.SandboxesFile())
	if err != nil {
		return err
	}
	qc, err := e.Quality("")
	if err != nil {
		return err
	}
	held := 0
	for _, t := range tasks {
		if t.Split != "train" {
			held++
		}
	}
	attempts := max(rc.Attempts, 1)
	if m.Result.InferenceBaseURL != "fake://" {
		if err := e.Confirm(fmt.Sprintf("rollouts: %d tasks × %d attempts × 2 models", held, attempts), limit, limit); err != nil {
			return err
		}
	}
	outDir := filepath.Join(dir, m.RunID, "eval")
	rr := &eval.RolloutRunner{Config: *rc, Base: base, Tuned: tuned, Sandboxes: sandboxes, Tasks: tasks, Rules: qc.Rules, OutDir: outDir, Progress: e.budgetProgress(budget)}
	agentRes, err := rr.Run(ctx)
	if err != nil {
		return err
	}
	sanity, err := eval.LoadJSONL(m.Config.Eval.SanitySet)
	if err != nil {
		return fmt.Errorf("sanity set: %w", err)
	}
	cb, ct, err := evalModels(e, m, v, sanity, url, tunedID, keyEnv)
	if err != nil {
		return err
	}
	r := &eval.Runner{Config: m.Config.Eval, Base: cb, Tuned: ct, OutDir: outDir, SanityOnly: true}
	res, err := r.Run(ctx, m.RunID, nil, eval.ExamplesFrom("sanity", sanity))
	if err != nil {
		return err
	}
	res.Agent = agentRes
	d := eval.Decide(res, m.Config.Gate)
	res.Decision = &d
	if err := eval.SaveResults(outDir, res); err != nil {
		return err
	}
	PrintResults(e.Out, res)
	return Register(e, m.RunID)
}

// riverModel adapts River's batch sampler to evaluation.
type riverModel struct{ s *river.Sampler }

func (r riverModel) Name() string { return r.s.Name() }

func (r riverModel) Generate(ctx context.Context, msgs []llm.Message, st eval.Settings) (string, error) {
	out, err := r.GenerateBatch(ctx, [][]llm.Message{msgs}, st)
	if err != nil {
		return "", err
	}
	return out[0], nil
}

func (r riverModel) GenerateBatch(ctx context.Context, prompts [][]llm.Message, st eval.Settings) ([]string, error) {
	convs := make([][]map[string]string, len(prompts))
	for i, p := range prompts {
		for _, m := range p {
			convs[i] = append(convs[i], map[string]string{"role": m.Role, "content": m.Content})
		}
	}
	return r.s.GenerateAll(ctx, convs, st.Temperature, st.MaxTokens)
}

// labeled names an agent model "base" or "tuned" in results while keeping its own id.
type labeled struct {
	harness.Model
	label string
}

func (l labeled) Name() string { return l.label }

// loadGold reads the configured gold files and checks them before anything is spent: every
// item passes the label checks against its snapshot, and its pack version is the project's
// current one with the recorded content hash.
func loadGold(ctx context.Context, s *curation.Store, env *harness.SalesEnv, qc quality.Config, ec *eval.ExtractionConfig) ([]eval.ExtractionItem, []eval.GoldFile, error) {
	var items []eval.ExtractionItem
	var files []eval.GoldFile
	var problems []string
	for _, path := range ec.Gold {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, fmt.Errorf("gold file: %w", err)
		}
		gold, err := sales.LoadGold(path)
		if err != nil {
			return nil, nil, err
		}
		if len(gold) == 0 {
			return nil, nil, fmt.Errorf("gold file %s has no items", path)
		}
		if ec.Limit > 0 && len(gold) > ec.Limit {
			gold = gold[:ec.Limit]
		}
		sum := sha256.Sum256(b)
		gf := eval.GoldFile{Path: path, SHA256: hex.EncodeToString(sum[:]), Items: len(gold), Pack: gold[0].Pack, PackVersion: gold[0].PackVersion}
		for _, h := range qc.HeldOutPacks {
			gf.HeldOut = gf.HeldOut || h == gf.Pack
		}
		files = append(files, gf)
		for _, it := range gold {
			p, err := env.Pack(it.Pack, it.PackVersion)
			if err != nil {
				return nil, nil, fmt.Errorf("%s item %s: %w; re-export the gold set (`ft data gold export`) or evaluate against a version %d pack", path, it.ID, err, it.PackVersion)
			}
			if h, err := s.PackHash(ctx, p.ID, p.Version); err != nil {
				return nil, nil, err
			} else if h != "" && h != p.Hash() {
				return nil, nil, fmt.Errorf("%s item %s: pack %s version %d: %w (recorded hash %s, file hash %s)", path, it.ID, p.ID, p.Version, curation.ErrPackChanged, h, p.Hash())
			}
			w, err := env.World(it.World)
			if err != nil {
				return nil, nil, fmt.Errorf("%s item %s: %w", path, it.ID, err)
			}
			for _, pr := range sales.CheckGoldItem(p, w, it) {
				problems = append(problems, fmt.Sprintf("%s item %s: %s", path, it.ID, pr))
			}
			items = append(items, eval.ExtractionItem{File: path, Item: it, Pack: p, World: w, WorldPath: env.WorldPath(w.ID)})
		}
	}
	if len(problems) > 0 {
		return nil, nil, fmt.Errorf("gold sets fail the label checks (no model was called):\n  %s", strings.Join(problems, "\n  "))
	}
	return items, files, nil
}

// checkNotTrainedOnGold refuses a dataset with records from a gold item's world or copies of
// gold sentences.
func checkNotTrainedOnGold(v *datasets.Version, items []eval.ExtractionItem, threshold float64) error {
	worlds := map[string]string{}
	var sigs []quality.Signature
	for _, it := range items {
		worlds[it.Item.World] = it.Item.ID
		sigs = append(sigs, quality.MinHash(it.Item.Utterance))
	}
	var bad []string
	for _, sp := range datasets.Splits {
		recs, err := v.Records(sp)
		if err != nil {
			return err
		}
		for _, r := range recs {
			if g, ok := worlds[r.Metadata.Provenance.World]; ok {
				bad = append(bad, fmt.Sprintf("%s is from evaluation world %s (gold item %s)", r.ID, r.Metadata.Provenance.World, g))
				continue
			}
			for _, m := range r.Messages {
				if m.Role != "user" {
					continue
				}
				_, u, err := sales.ParseUserMessage(m.Content)
				if err != nil {
					continue
				}
				sig := quality.MinHash(u)
				for i, gs := range sigs {
					if sim := quality.Similarity(sig, gs); sim >= threshold || u == items[i].Item.Utterance {
						bad = append(bad, fmt.Sprintf("%s copies gold item %s (similarity %.2f)", r.ID, items[i].Item.ID, sim))
						break
					}
				}
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("dataset %s was trained on gold data; not evaluating:\n  %s", v.Manifest.Version, strings.Join(bad, "\n  "))
	}
	return nil
}

// extractionModels are the models to score: the offline extractor for the fake provider,
// otherwise the run's base and tuned models as agents.
func extractionModels(e *Env, m *runs.Manifest, env *harness.SalesEnv, url, tunedID, keyEnv string, budget *llm.Budget) (harness.Model, harness.Model, error) {
	if url == "" && m.Result.InferenceBaseURL == "fake://" {
		packs, err := env.Packs()
		if err != nil {
			return nil, nil, err
		}
		byRef := map[string]*sales.Pack{}
		for _, p := range packs {
			byRef[p.Ref()] = p
		}
		return harness.OfflineExtractor{Label: m.Config.BaseModel, Packs: byRef}, harness.OfflineExtractor{Label: m.Result.ModelID, Packs: byRef}, nil
	}
	return AgentModels(e, m, url, tunedID, keyEnv, budget)
}

// evalExtraction is `ft eval run` in extraction mode.
func evalExtraction(ctx context.Context, e *Env, m *runs.Manifest, v *datasets.Version, dir, url, tunedID, keyEnv string) error {
	ec := m.Config.Eval.Extraction
	if errs := eval.Validate(m.Config.Eval, m.Config.Gate); len(errs) > 0 {
		return fmt.Errorf("eval config: %s", strings.Join(errs, "; "))
	}
	qc, err := e.Quality("")
	if err != nil {
		return err
	}
	if qc.Extraction.Packs == "" {
		return fmt.Errorf("extraction evaluation needs a sales project (extraction in %s)", DefaultQualityConfig)
	}
	env := harness.NewSalesEnv(qc)
	items, gold, err := loadGold(ctx, e.Store, env, qc, ec)
	if err != nil {
		return err
	}
	if err := checkNotTrainedOnGold(v, items, qc.ContaminationThreshold); err != nil {
		return err
	}
	sbs, err := harness.LoadSandboxes(qc.Sandboxes)
	if err != nil {
		return err
	}
	sb, ok := sbs[ec.SandboxName()]
	if !ok {
		return fmt.Errorf("%s has no sandbox named %s", qc.Sandboxes, ec.SandboxName())
	}
	limit := e.SpendLimit
	if limit <= 0 {
		limit = ec.SpendLimitUSD
	}
	budget := &llm.Budget{LimitUSD: limit}
	base, tuned, err := extractionModels(e, m, env, url, tunedID, keyEnv, budget)
	if err != nil {
		return err
	}
	if m.Result.InferenceBaseURL != "fake://" {
		if err := e.Confirm(fmt.Sprintf("extraction: %d gold items × 2 models", len(items)), limit, limit); err != nil {
			return err
		}
	}
	outDir := filepath.Join(dir, m.RunID, "eval")
	rr := &eval.ExtractionRunner{Base: base, Tuned: tuned, Items: items, Sandbox: sb, Temperature: m.Config.Eval.Temperature, MaxTokens: m.Config.Eval.MaxTokens, OutDir: outDir,
		Progress: e.budgetProgress(budget)}
	outs, stopped, err := rr.Run(ctx)
	if err != nil {
		if stopped == "cancelled" {
			fmt.Fprintf(e.Out, "cancelled after %d outputs; they are saved in %s (no results, nothing registered)\n", len(outs), filepath.Join(outDir, "extraction"))
		}
		return err
	}
	x := eval.ScoreExtraction(items, outs, qc.HeldOutPacks, gold)
	x.Stopped, x.Dir = stopped, filepath.Join(outDir, "extraction")

	sanity, err := eval.LoadJSONL(m.Config.Eval.SanitySet)
	if err != nil {
		return fmt.Errorf("sanity set: %w", err)
	}
	cb, ct, err := evalModels(e, m, v, sanity, url, tunedID, keyEnv)
	if err != nil {
		return err
	}
	r := &eval.Runner{Config: m.Config.Eval, Base: cb, Tuned: ct, OutDir: outDir, SanityOnly: true}
	res, err := r.Run(ctx, m.RunID, nil, eval.ExamplesFrom("sanity", sanity))
	if err != nil {
		return err
	}
	res.BaseModel, res.TunedModel = base.Name(), tuned.Name()
	res.Extraction = x
	d := eval.Decide(res, m.Config.Gate)
	res.Decision = &d
	if err := eval.SaveResults(outDir, res); err != nil {
		return err
	}
	PrintResults(e.Out, res)
	return Register(e, m.RunID)
}

// recomputeExtraction rescores saved extraction outputs without calling any model.
func RecomputeExtraction(ctx context.Context, e *Env, dir string, m *runs.Manifest, c eval.Config) (*eval.ExtractionResults, error) {
	qc, err := e.Quality("")
	if err != nil {
		return nil, err
	}
	env := harness.NewSalesEnv(qc)
	items, gold, err := loadGold(ctx, e.Store, env, qc, c.Extraction)
	if err != nil {
		return nil, err
	}
	outDir := filepath.Join(dir, m.RunID, "eval", "extraction")
	outs, err := eval.LoadExtractionOutputs(filepath.Join(outDir, "outputs.jsonl"))
	if err != nil {
		return nil, err
	}
	x := eval.ScoreExtraction(items, outs, qc.HeldOutPacks, gold)
	x.Dir = outDir
	if prev, err := eval.LoadResults(filepath.Join(dir, m.RunID, "eval")); err == nil && prev.Extraction != nil {
		x.Stopped = prev.Extraction.Stopped
	}
	return x, nil
}

// printExtraction shows extraction results per pack.
func PrintExtraction(w io.Writer, x *eval.ExtractionResults) {
	fmt.Fprintf(w, "  extraction on %d gold files:\n", len(x.Gold))
	for _, g := range x.Gold {
		held := ""
		if g.HeldOut {
			held = " (held out)"
		}
		fmt.Fprintf(w, "    %s  %s@%d%s  %d items  sha256 %s\n", g.Path, g.Pack, g.PackVersion, held, g.Items, g.SHA256[:12])
	}
	line := func(name string, b, t sales.Metrics) {
		fmt.Fprintf(w, "  %-30s F1 base %.3f tuned %.3f (%+.3f, n=%d)  exact %.2f/%.2f  asked %.2f/%.2f  guessed %.2f/%.2f  invalid %.2f/%.2f\n",
			name, b.F1, t.F1, t.F1-b.F1, t.Items, b.ExactMatch, t.ExactMatch, b.AskedRate, t.AskedRate, b.GuessedRate, t.GuessedRate, b.InvalidRate, t.InvalidRate)
	}
	line("training packs", x.TrainingBase, x.TrainingTuned)
	for _, p := range sortedPackKeys(x.Tuned.ByPack) {
		name := "pack " + p
		for _, h := range x.HeldOutPacks {
			if h == p {
				name += " (held out)"
			}
		}
		line(name, x.Base.ByPack[p], x.Tuned.ByPack[p])
	}
	t := x.Tuned.Overall
	fmt.Fprintf(w, "  tuned detail: entity %.2f  fields %.2f  dates %.2f  evidence valid %.2f overlap %.2f  tiers %.2f  no call %.2f  schema-invalid %.2f  unknown entity %.2f\n",
		t.EntityAccuracy, t.FieldAccuracy, t.DateAccuracy, t.EvidenceValid, t.EvidenceOverlap, t.TierAgreement, t.NoCallRate, t.SchemaInvalidRate, t.UnknownEntityRate)
	if x.Stopped != "" {
		fmt.Fprintf(w, "  stopped early: %s\n", x.Stopped)
	}
	fmt.Fprintf(w, "  outputs saved in %s\n", x.Dir)
}

func sortedPackKeys(m map[string]sales.Metrics) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
