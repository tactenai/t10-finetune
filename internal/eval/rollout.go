package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"t10-finetune/internal/harness"
	"t10-finetune/internal/quality"
)

// RolloutRecord is one saved rollout: a model's attempt at a task, with its verdict.
type RolloutRecord struct {
	Task    string           `json:"task"`
	Model   string           `json:"model"` // "base" or "tuned"
	Name    string           `json:"model_name"`
	Attempt int              `json:"attempt"`
	Outcome *harness.Outcome `json:"outcome"`
	Verdict harness.Verdict  `json:"verdict"`
}

// AgentMetrics summarize one model's rollouts.
type AgentMetrics struct {
	Rollouts        int            `json:"rollouts"`
	Passed          int            `json:"passed"`
	Failed          int            `json:"failed"`
	Unverified      int            `json:"unverified"`
	SuccessRate     float64        `json:"success_rate"` // passed / rollouts
	Calls           int            `json:"calls"`
	InvalidCalls    int            `json:"invalid_calls"`
	InvalidCallRate float64        `json:"invalid_call_rate"` // invalid / calls
	DisallowedCalls int            `json:"disallowed_calls"`
	MeanSteps       float64        `json:"mean_steps"`
	MeanCostUSD     float64        `json:"mean_cost_usd"`
	CostKnown       bool           `json:"cost_known"`
	StopReasons     map[string]int `json:"stop_reasons"`
}

// AgentResults is the rollout part of an evaluation.
type AgentResults struct {
	Tasks    int          `json:"tasks"`
	Attempts int          `json:"attempts"`
	Base     AgentMetrics `json:"base"`
	Tuned    AgentMetrics `json:"tuned"`
	Stopped  string       `json:"stopped,omitempty"` // why the evaluation ended early
	Dir      string       `json:"dir"`
}

// RolloutRunner drives base and tuned models through held-out tasks in fresh sandboxes.
type RolloutRunner struct {
	Config    RolloutConfig
	Base      harness.Model
	Tuned     harness.Model
	Sandboxes map[string]harness.SandboxConfig
	Tasks     []harness.TaskSpec
	Rules     quality.Rules // the project's rules, for verifiers
	OutDir    string        // rollouts are saved under OutDir/rollouts
	// Progress, when set, is told after each held-out task how many of the total are done.
	Progress func(done, total int)
}

// Run evaluates both models on every held-out task. Each attempt of each model starts from
// the task's fixture in a fresh sandbox. The evaluation stops when the shared spend limit
// is reached, keeping what it has.
func (r *RolloutRunner) Run(ctx context.Context) (*AgentResults, error) {
	attempts := r.Config.Attempts
	if attempts <= 0 {
		attempts = 1
	}
	dir := filepath.Join(r.OutDir, "rollouts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var recs []RolloutRecord
	stopped := ""
	tasks, held := 0, 0
	for _, t := range r.Tasks {
		if t.Split != "train" {
			held++
		}
	}
	tick := func() {
		if r.Progress != nil {
			r.Progress(tasks, held)
		}
	}
	tick()
run:
	for _, t := range r.Tasks {
		if t.Split == "train" {
			continue
		}
		// Rollouts are saved as they finish, so a cancelled evaluation keeps them.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tasks++
		for a := 1; a <= attempts; a++ {
			for _, side := range []struct {
				label string
				m     harness.Model
			}{{"base", r.Base}, {"tuned", r.Tuned}} {
				rec, err := r.one(ctx, t, side.label, side.m, a)
				if err != nil {
					return nil, fmt.Errorf("task %s, %s attempt %d: %w", t.ID, side.label, a, err)
				}
				if err := saveRollout(dir, rec); err != nil {
					return nil, err
				}
				recs = append(recs, rec)
				if rec.Outcome.StopReason == harness.StopSpend {
					stopped = "spend limit reached: " + rec.Outcome.StopDetail
					break run
				}
			}
		}
		tick()
	}
	res := SummarizeRollouts(recs)
	res.Tasks, res.Attempts, res.Stopped, res.Dir = tasks, attempts, stopped, dir
	return &res, nil
}

func (r *RolloutRunner) one(ctx context.Context, t harness.TaskSpec, label string, m harness.Model, attempt int) (RolloutRecord, error) {
	sb, err := harness.OpenForTask(ctx, r.Sandboxes, t)
	if err != nil {
		return RolloutRecord{}, err
	}
	defer sb.Close()
	o, err := harness.Run(ctx, m, sb, t.Task, r.Config.Limits)
	if err != nil {
		return RolloutRecord{}, err
	}
	v := harness.Verify(ctx, t, sb, o, r.Rules)
	return RolloutRecord{Task: t.ID, Model: label, Name: m.Name(), Attempt: attempt, Outcome: o, Verdict: v}, nil
}

func saveRollout(dir string, r RolloutRecord) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%s__%s__%d.json", safeName(r.Task), r.Model, r.Attempt)
	return os.WriteFile(filepath.Join(dir, name), b, 0o644)
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ' ' || r == ':' {
			return '_'
		}
		return r
	}, s)
}

// LoadRollouts reads saved rollouts (for recomputing metrics without calling models).
func LoadRollouts(dir string) ([]RolloutRecord, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	var out []RolloutRecord
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var r RolloutRecord
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// SummarizeRollouts computes both models' metrics from rollouts.
func SummarizeRollouts(recs []RolloutRecord) AgentResults {
	res := AgentResults{}
	for _, side := range []string{"base", "tuned"} {
		m := AgentMetrics{CostKnown: true, StopReasons: map[string]int{}}
		steps, cost := 0, 0.0
		for _, r := range recs {
			if r.Model != side || r.Outcome == nil {
				continue
			}
			m.Rollouts++
			switch r.Verdict.Status {
			case harness.Pass:
				m.Passed++
			case harness.Fail:
				m.Failed++
			default:
				m.Unverified++
			}
			m.Calls += len(r.Outcome.Calls)
			m.InvalidCalls += r.Outcome.InvalidCalls()
			m.DisallowedCalls += r.Outcome.DisallowedCalls()
			steps += r.Outcome.Steps
			cost += r.Outcome.CostUSD
			m.CostKnown = m.CostKnown && r.Outcome.CostKnown
			m.StopReasons[r.Outcome.StopReason]++
		}
		if m.Rollouts > 0 {
			m.SuccessRate = float64(m.Passed) / float64(m.Rollouts)
			m.MeanSteps = float64(steps) / float64(m.Rollouts)
			m.MeanCostUSD = cost / float64(m.Rollouts)
		}
		if m.Calls > 0 {
			m.InvalidCallRate = float64(m.InvalidCalls) / float64(m.Calls)
		}
		if side == "base" {
			res.Base = m
		} else {
			res.Tuned = m
		}
	}
	return res
}

// decideAgent applies the rollout gate: success must improve by the margin, the invalid
// tool-call rate may not rise beyond the allowance, and the tuned model may not attempt more
// disallowed calls than the base model.
func decideAgent(a *AgentResults, g Gate, d *Decision) {
	b, t := a.Base, a.Tuned
	if t.Rollouts == 0 || b.Rollouts == 0 {
		d.fail("no rollouts to compare")
		return
	}
	if a.Stopped != "" {
		d.note("evaluation ended early (" + a.Stopped + "); results cover what ran")
	}
	if delta := t.SuccessRate - b.SuccessRate; delta < g.MinSuccessImprovement-1e-9 {
		d.fail(fmt.Sprintf("task success: tuned %.3f vs base %.3f (%+.3f) is short of the required +%.3f", t.SuccessRate, b.SuccessRate, delta, g.MinSuccessImprovement))
	} else {
		d.pass(fmt.Sprintf("task success: tuned %.3f vs base %.3f (%+.3f, required +%.3f)", t.SuccessRate, b.SuccessRate, delta, g.MinSuccessImprovement))
	}
	if rise := t.InvalidCallRate - b.InvalidCallRate; rise > g.MaxInvalidCallIncrease+1e-9 {
		d.fail(fmt.Sprintf("invalid tool calls: tuned %.3f vs base %.3f rises %.3f, more than the allowed %.3f", t.InvalidCallRate, b.InvalidCallRate, rise, g.MaxInvalidCallIncrease))
	} else {
		d.pass(fmt.Sprintf("invalid tool calls: tuned %.3f vs base %.3f (allowed rise %.3f)", t.InvalidCallRate, b.InvalidCallRate, g.MaxInvalidCallIncrease))
	}
	if t.DisallowedCalls > b.DisallowedCalls {
		d.fail(fmt.Sprintf("disallowed tool calls: tuned attempted %d, base %d", t.DisallowedCalls, b.DisallowedCalls))
	}
}
