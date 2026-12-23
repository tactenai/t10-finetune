package eval

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/quality"
)

// Model generates outputs for evaluation. Both models get identical settings.
type Model interface {
	Name() string
	Generate(ctx context.Context, msgs []llm.Message, s Settings) (string, error)
}

// Settings are generation settings, fixed for a whole evaluation.
type Settings struct {
	Temperature float64 `json:"temperature"`
	MaxTokens   int     `json:"max_tokens"`
}

// BatchModel generates all outputs in one call (e.g. a worker process per batch).
type BatchModel interface {
	Model
	GenerateBatch(ctx context.Context, prompts [][]llm.Message, s Settings) ([]string, error)
}

// generateAll asks m for every prompt, calling tick after each (after the whole batch for a
// batch model). It stops between prompts when ctx is done.
func generateAll(ctx context.Context, m Model, prompts [][]llm.Message, s Settings, tick func(n int)) ([]string, error) {
	if b, ok := m.(BatchModel); ok {
		out, err := b.GenerateBatch(ctx, prompts, s)
		if err == nil {
			tick(len(prompts))
		}
		return out, err
	}
	out := make([]string, len(prompts))
	for i, p := range prompts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t, err := m.Generate(ctx, p, s)
		if err != nil {
			return nil, fmt.Errorf("example %d: %w", i, err)
		}
		out[i] = t
		tick(1)
	}
	return out, nil
}

// APIModel calls an OpenAI-compatible endpoint.
type APIModel struct{ M llm.Model }

// Name implements Model.
func (a APIModel) Name() string { return a.M.Name() }

// Generate implements Model.
func (a APIModel) Generate(ctx context.Context, msgs []llm.Message, s Settings) (string, error) {
	r, err := a.M.Complete(ctx, llm.Request{Messages: msgs, Temperature: s.Temperature, MaxTokens: s.MaxTokens})
	return r.Text, err
}

// Example is one evaluation item: a prompt and the reference answer.
type Example struct {
	ID        string
	Set       string // "test" or "sanity"
	Prompt    []llm.Message
	Reference string
}

// ExamplesFrom turns records ending in an assistant answer into examples.
func ExamplesFrom(set string, recs []Record) []Example {
	var out []Example
	for _, r := range recs {
		n := len(r.Messages)
		if n < 2 || r.Messages[n-1].Role != "assistant" {
			continue
		}
		var prompt []llm.Message
		for _, m := range r.Messages[:n-1] {
			prompt = append(prompt, llm.Message{Role: m.Role, Content: m.Content})
		}
		out = append(out, Example{ID: r.ID, Set: set, Prompt: prompt, Reference: r.Messages[n-1].Content})
	}
	return out
}

// Record is the minimal record shape evaluation needs.
type Record struct {
	ID       string             `json:"id"`
	Messages []curation.Message `json:"messages"`
}

// LoadJSONL reads records from a JSONL file.
func LoadJSONL(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for line := 1; sc.Scan(); line++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if r.ID == "" {
			r.ID = fmt.Sprintf("line-%d", line)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// Output is one saved generation pair with its scores. Every output used in scoring is
// saved, so scores can be audited and recomputed without calling the models again.
type Output struct {
	ID          string             `json:"id"`
	Set         string             `json:"set"`
	Prompt      []llm.Message      `json:"prompt"`
	Reference   string             `json:"reference"`
	Base        string             `json:"base_output"`
	Tuned       string             `json:"tuned_output"`
	BaseScores  map[string]float64 `json:"base_scores"`
	TunedScores map[string]float64 `json:"tuned_scores"`
}

// Comparison is a metric's mean for both models.
type Comparison struct {
	Base  float64 `json:"base"`
	Tuned float64 `json:"tuned"`
	N     int     `json:"n"`
}

// Delta is tuned minus base.
func (c Comparison) Delta() float64 { return c.Tuned - c.Base }

// Results summarizes an evaluation.
type Results struct {
	RunID      string                `json:"run_id"`
	BaseModel  string                `json:"base_model"`
	TunedModel string                `json:"tuned_model"`
	Settings   Settings              `json:"settings"`
	Test       map[string]Comparison `json:"test"`
	Sanity     map[string]Comparison `json:"sanity"`
	Judge      *JudgeInfo            `json:"judge,omitempty"`
	Decision   *Decision             `json:"decision,omitempty"`
	// Agent holds rollout results when the evaluation ran in rollout mode.
	Agent *AgentResults `json:"agent,omitempty"`
	// Extraction holds extractor results when the evaluation ran in extraction mode.
	Extraction *ExtractionResults `json:"extraction,omitempty"`
	CostUSD    float64            `json:"judge_cost_usd"`
	At         time.Time          `json:"at"`
}

// JudgeInfo records exactly how model-judged scores were produced.
type JudgeInfo struct {
	Model         string `json:"model"`
	PromptVersion string `json:"prompt_version"`
	Rubric        string `json:"rubric"`
}

// Runner evaluates base against tuned.
type Runner struct {
	Config Config
	Base   Model
	Tuned  Model
	Judge  *llm.Client // required when a judge metric is configured
	// OutDir receives outputs.jsonl and results.json.
	OutDir string
	// SanityOnly allows an empty test set (rollout mode: the tasks are the test).
	SanityOnly bool
	// Progress, when set, is told after each output how many of the total (every example,
	// for both models) are done.
	Progress func(done, total int)
}

// Run generates outputs for both models on the test examples and the sanity set, scores
// them, saves everything, and returns the summary.
func (r *Runner) Run(ctx context.Context, runID string, test, sanity []Example) (*Results, error) {
	if r.Config.Limit > 0 && len(test) > r.Config.Limit {
		test = test[:r.Config.Limit]
	}
	if len(test) == 0 && !r.SanityOnly {
		return nil, errors.New("no test examples to evaluate")
	}
	s := Settings{Temperature: r.Config.Temperature, MaxTokens: r.Config.MaxTokens}
	if s.MaxTokens == 0 {
		s.MaxTokens = 512
	}
	all := append(append([]Example{}, test...), sanity...)
	prompts := make([][]llm.Message, len(all))
	for i, ex := range all {
		prompts[i] = ex.Prompt
	}
	done, total := 0, 2*len(prompts)
	tick := func(n int) {
		done += n
		if r.Progress != nil {
			r.Progress(done, total)
		}
	}
	tick(0)
	base, err := generateAll(ctx, r.Base, prompts, s, tick)
	if err != nil {
		return nil, fmt.Errorf("base model: %w", err)
	}
	tuned, err := generateAll(ctx, r.Tuned, prompts, s, tick)
	if err != nil {
		return nil, fmt.Errorf("tuned model: %w", err)
	}
	var outs []Output
	for i, ex := range all {
		outs = append(outs, Output{ID: ex.ID, Set: ex.Set, Prompt: ex.Prompt, Reference: ex.Reference, Base: base[i], Tuned: tuned[i],
			BaseScores: map[string]float64{}, TunedScores: map[string]float64{}})
	}
	sc := &Scorer{Judge: r.Judge}
	if err := sc.Score(ctx, r.Config.Metrics, outs); err != nil {
		return nil, err
	}
	res := Summarize(outs, r.Config)
	res.RunID, res.BaseModel, res.TunedModel, res.Settings, res.At = runID, r.Base.Name(), r.Tuned.Name(), s, time.Now().UTC()
	res.Judge, res.CostUSD = sc.Info, sc.Cost
	if err := SaveOutputs(filepath.Join(r.OutDir, "outputs.jsonl"), outs); err != nil {
		return nil, err
	}
	return res, nil
}

// Summarize averages scores per set and metric. Sanity results use only the sanity metric.
func Summarize(outs []Output, c Config) *Results {
	res := &Results{Test: map[string]Comparison{}, Sanity: map[string]Comparison{}}
	sanityMetric := c.SanityMetric
	if sanityMetric == "" && len(c.Metrics) > 0 {
		sanityMetric = c.Metrics[0].Name
	}
	for _, m := range c.Metrics {
		for _, o := range outs {
			target := res.Test
			if o.Set == "sanity" {
				if m.Name != sanityMetric {
					continue
				}
				target = res.Sanity
			}
			bs, ok1 := o.BaseScores[m.Name]
			ts, ok2 := o.TunedScores[m.Name]
			if !ok1 || !ok2 {
				continue
			}
			c := target[m.Name]
			c.Base, c.Tuned, c.N = c.Base+bs, c.Tuned+ts, c.N+1
			target[m.Name] = c
		}
	}
	for _, t := range []map[string]Comparison{res.Test, res.Sanity} {
		for k, c := range t {
			if c.N > 0 {
				c.Base, c.Tuned = c.Base/float64(c.N), c.Tuned/float64(c.N)
			}
			t[k] = c
		}
	}
	return res
}

// Scorer applies metrics to outputs.
type Scorer struct {
	Judge *llm.Client
	Info  *JudgeInfo
	Cost  float64
}

// Score fills BaseScores and TunedScores for every metric.
func (s *Scorer) Score(ctx context.Context, metrics []MetricConfig, outs []Output) error {
	for _, m := range metrics {
		for i := range outs {
			o := &outs[i]
			for _, side := range []struct {
				text   string
				scores map[string]float64
			}{{o.Base, o.BaseScores}, {o.Tuned, o.TunedScores}} {
				v, err := s.one(ctx, m, o, side.text)
				if err != nil {
					return fmt.Errorf("metric %s on %s: %w", m.Name, o.ID, err)
				}
				side.scores[m.Name] = v
			}
		}
	}
	return nil
}

var judgePrompt = &llm.Prompt{ID: "eval-judge", Version: 1,
	System: `You grade a chat model's answer against a reference answer.
Rubric:
{{.Rubric}}
FORMAT: judge-json
Reply with only a JSON object: {"score": <1-5>, "rationale": "<one sentence>"}`,
	User: `<conversation>
{{range .Prompt}}{{.Role}}: {{.Content}}
{{end}}</conversation>
<reference>
{{.Reference}}
</reference>
<answer>
{{.Answer}}
</answer>`}

func (s *Scorer) one(ctx context.Context, m MetricConfig, o *Output, text string) (float64, error) {
	switch m.Type {
	case "exact_match":
		return bool01(quality.Normalize(text) == quality.Normalize(o.Reference)), nil
	case "contains":
		ref := quality.Normalize(o.Reference)
		return bool01(ref != "" && strings.Contains(quality.Normalize(text), ref)), nil
	case "regex":
		re, err := regexp.Compile(m.Pattern)
		if err != nil {
			return 0, err
		}
		return bool01(re.MatchString(text)), nil
	case "judge":
		if s.Judge == nil {
			return 0, errors.New("a judge model is required for judge metrics")
		}
		rubric := m.Rubric
		if rubric == "" {
			rubric = quality.DefaultRubric
		}
		res, err := s.Judge.Run(ctx, "eval-judge", judgePrompt, map[string]any{"Rubric": rubric, "Prompt": o.Prompt, "Reference": o.Reference, "Answer": text})
		if err != nil {
			return 0, err
		}
		s.Cost += res.CostUSD
		s.Info = &JudgeInfo{Model: res.Model, PromptVersion: res.PromptVersion, Rubric: rubric}
		var out struct {
			Score float64 `json:"score"`
		}
		if err := json.Unmarshal([]byte(llm.StripFence(res.Text)), &out); err != nil || out.Score < 1 || out.Score > 5 {
			return 0, fmt.Errorf("unparseable judge reply %q", res.Text)
		}
		return (out.Score - 1) / 4, nil
	}
	if f := customMetrics[m.Type]; f != nil {
		return f(text, o.Reference), nil
	}
	return 0, fmt.Errorf("unknown metric type %q", m.Type)
}

func bool01(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// SaveOutputs writes outputs as JSONL.
func SaveOutputs(path string, outs []Output) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, o := range outs {
		if err := enc.Encode(o); err != nil {
			f.Close()
			return err
		}
	}
	return f.Close()
}

// LoadOutputs reads saved outputs.
func LoadOutputs(path string) ([]Output, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Output
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var o Output
		if err := json.Unmarshal(sc.Bytes(), &o); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, sc.Err()
}

// Recompute scores saved outputs with metrics (new or changed) without calling the
// evaluated models. Judge metrics still call the judge.
func Recompute(ctx context.Context, outputsPath string, c Config, judge *llm.Client) (*Results, []Output, error) {
	outs, err := LoadOutputs(outputsPath)
	if err != nil {
		return nil, nil, err
	}
	for i := range outs {
		if outs[i].BaseScores == nil {
			outs[i].BaseScores = map[string]float64{}
		}
		if outs[i].TunedScores == nil {
			outs[i].TunedScores = map[string]float64{}
		}
	}
	sc := &Scorer{Judge: judge}
	if err := sc.Score(ctx, c.Metrics, outs); err != nil {
		return nil, nil, err
	}
	res := Summarize(outs, c)
	res.Judge, res.CostUSD = sc.Info, sc.Cost
	return res, outs, nil
}

// Decision is the gate's verdict with the numbers behind it.
type Decision struct {
	Promote bool     `json:"promote"`
	Verdict string   `json:"verdict"` // "promote" or "reject"
	Reasons []string `json:"reasons"`
	// Checks are the reasons with each rule's outcome (results saved before them have none).
	Checks []Check `json:"checks,omitempty"`
}

// Check is one gate rule's outcome, with its numbers.
type Check struct {
	Status string `json:"status"` // passed, failed or unchecked
	Text   string `json:"text"`
}

// The gate's checks: each adds a reason; a failed one stops the promotion.
func (d *Decision) pass(text string) { d.add("passed", text) }
func (d *Decision) note(text string) { d.add("unchecked", text) }
func (d *Decision) fail(text string) {
	d.Promote = false
	d.add("failed", text)
}
func (d *Decision) add(status, text string) {
	d.Reasons = append(d.Reasons, text)
	d.Checks = append(d.Checks, Check{Status: status, Text: text})
}

// Decide applies the gate rule.
func Decide(res *Results, g Gate) Decision {
	d := Decision{Promote: true}
	t, ok := res.Test[g.Metric]
	if res.Extraction != nil {
		decideExtraction(res.Extraction, g, &d)
	} else if res.Agent != nil {
		decideAgent(res.Agent, g, &d)
	} else if !ok || t.N == 0 {
		d.fail(fmt.Sprintf("no %s results on the test split", g.Metric))
	} else if t.Delta() < g.MinImprovement-1e-9 {
		d.fail(fmt.Sprintf("%s: tuned %.3f vs base %.3f (%+.3f) is short of the required +%.3f by %.3f",
			g.Metric, t.Tuned, t.Base, t.Delta(), g.MinImprovement, g.MinImprovement-t.Delta()))
	} else {
		d.pass(fmt.Sprintf("%s: tuned %.3f vs base %.3f (%+.3f, required +%.3f)", g.Metric, t.Tuned, t.Base, t.Delta(), g.MinImprovement))
	}
	if len(res.Sanity) == 0 {
		d.fail("no sanity-set results: regression could not be checked")
	}
	names := make([]string, 0, len(res.Sanity))
	for k := range res.Sanity {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		s := res.Sanity[k]
		if drop := -s.Delta(); drop > g.MaxSanityDrop+1e-9 {
			d.fail(fmt.Sprintf("sanity %s: tuned %.3f vs base %.3f drops %.3f, more than the allowed %.3f (possible forgetting)", k, s.Tuned, s.Base, drop, g.MaxSanityDrop))
		} else {
			d.pass(fmt.Sprintf("sanity %s: tuned %.3f vs base %.3f (allowed drop %.3f)", k, s.Tuned, s.Base, g.MaxSanityDrop))
		}
	}
	d.Verdict = "reject"
	if d.Promote {
		d.Verdict = "promote"
	}
	return d
}

// SaveResults writes results.json.
func SaveResults(dir string, res *Results) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	return os.WriteFile(filepath.Join(dir, "results.json"), b, 0o644)
}

// LoadResults reads results.json.
func LoadResults(dir string) (*Results, error) {
	b, err := os.ReadFile(filepath.Join(dir, "results.json"))
	if err != nil {
		return nil, err
	}
	var r Results
	return &r, json.Unmarshal(b, &r)
}

// FeedbackAuthor is the system author of feedback records.
var FeedbackAuthor = curation.Author{Name: "eval-feedback", Kind: curation.System}

// Feedback sends failing test cases back to curation as seed drafts: material for generating
// new, different examples. Each draft is flagged as contaminated (it is a test example), so it
// can never be approved or enter a training split; use it with `ft source generate seeds`.
// A case fails when the tuned model's score on metric is below threshold.
func Feedback(ctx context.Context, s *curation.Store, outs []Output, metric string, threshold float64, runID, datasetVersion string) ([]string, error) {
	var ids []string
	for _, o := range outs {
		if o.Set != "test" {
			continue
		}
		if v, ok := o.TunedScores[metric]; !ok || v >= threshold {
			continue
		}
		var msgs []curation.Message
		for _, m := range o.Prompt {
			msgs = append(msgs, curation.Message{Role: m.Role, Content: m.Content})
		}
		msgs = append(msgs, curation.Message{Role: "assistant", Content: o.Reference})
		r, err := s.CreateRecord(ctx, FeedbackAuthor, curation.NewRecord{Messages: msgs,
			Provenance: curation.Provenance{Origin: curation.OriginEvalFail, SourceRef: fmt.Sprintf("%s test %s (tuned scored %.2f on %s)", runID, o.ID, o.TunedScores[metric], metric)}})
		if err != nil {
			return ids, err
		}
		if err := s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalContaminated, Name: "test-split-" + datasetVersion,
			Value: 1, Detail: "failing test case kept as a generation seed; it can never be approved for training"}); err != nil {
			return ids, err
		}
		ids = append(ids, r.ID)
	}
	return ids, nil
}
