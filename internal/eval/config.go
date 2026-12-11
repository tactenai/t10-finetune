package eval

import (
	"fmt"
	"regexp"
	"t10-finetune/internal/harness"
)

// MetricConfig selects one metric.
type MetricConfig struct {
	// Name is the metric's key in results, e.g. "exact", "policy_terms", "judge".
	Name string `yaml:"name" json:"name"`
	// Type is exact_match, contains, regex, judge or a registered custom metric.
	Type string `yaml:"type" json:"type"`
	// Pattern is the regexp for type regex (matched against the model output).
	Pattern string `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	// Rubric is the judge rubric for type judge (default: the quality rubric).
	Rubric string `yaml:"rubric,omitempty" json:"rubric,omitempty"`
}

// Config is the evaluation section of a run config.
type Config struct {
	Metrics []MetricConfig `yaml:"metrics" json:"metrics"`
	// SanityMetric is used on the sanity set (default: the first metric).
	SanityMetric string `yaml:"sanity_metric,omitempty" json:"sanity_metric,omitempty"`
	// SanitySet is a JSONL file of general-ability checks, separate from the task data.
	SanitySet string `yaml:"sanity_set" json:"sanity_set"`
	// Limit caps test examples evaluated (0 = all).
	Limit int `yaml:"limit,omitempty" json:"limit,omitempty"`
	// Generation settings are identical for both models.
	Temperature float64 `yaml:"temperature" json:"temperature"`
	MaxTokens   int     `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
	// Mode "rollout" evaluates the models as agents: run in the harness on held-out tasks
	// against a sandbox (Rollout), gated on task success. The sanity set still runs.
	Mode    string         `yaml:"mode,omitempty" json:"mode,omitempty"`
	Rollout *RolloutConfig `yaml:"rollout,omitempty" json:"rollout,omitempty"`
	// Mode "extraction" scores sales capture extractors on per-pack gold sets
	// (docs/evaluation.md#extraction-evaluation-sales-capture-extractor). The sanity set still runs.
	Extraction *ExtractionConfig `yaml:"extraction,omitempty" json:"extraction,omitempty"`
}

// ExtractionConfig configures extraction evaluation.
type ExtractionConfig struct {
	// Gold lists gold files (data/gold/<pack>-<version>.jsonl).
	Gold []string `yaml:"gold" json:"gold"`
	// Sandbox names the sales sandbox in configs/sandboxes.yaml (default sales).
	Sandbox string `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
	// Limit caps items per gold file (0 = all).
	Limit int `yaml:"limit,omitempty" json:"limit,omitempty"`
	// SpendLimitUSD stops the evaluation when reached (0 = the command's limit).
	SpendLimitUSD float64 `yaml:"spend_limit_usd,omitempty" json:"spend_limit_usd,omitempty"`
}

// SandboxName returns the sandbox to use.
func (e *ExtractionConfig) SandboxName() string {
	if e.Sandbox == "" {
		return "sales"
	}
	return e.Sandbox
}

// RolloutConfig configures rollout evaluation.
type RolloutConfig struct {
	// Tasks is a held-out task set (JSONL, see docs/sessions.md); tasks with split "train"
	// are skipped.
	Tasks string `yaml:"tasks" json:"tasks"`
	// Sandboxes is the sandbox config the tasks name (default configs/sandboxes.yaml).
	Sandboxes string `yaml:"sandboxes,omitempty" json:"sandboxes,omitempty"`
	// Attempts per task and model (default 1).
	Attempts int `yaml:"attempts,omitempty" json:"attempts,omitempty"`
	// Limits bound each rollout: steps, tokens, seconds, disallowed_tools...
	Limits harness.Limits `yaml:"limits,omitempty" json:"limits"`
	// SpendLimitUSD stops the whole evaluation when reached (0 = the command's limit).
	SpendLimitUSD float64 `yaml:"spend_limit_usd,omitempty" json:"spend_limit_usd,omitempty"`
}

// SandboxesFile returns the sandbox config path.
func (r *RolloutConfig) SandboxesFile() string {
	if r.Sandboxes == "" {
		return "configs/sandboxes.yaml"
	}
	return r.Sandboxes
}

// Gate decides promotion from evaluation results.
type Gate struct {
	// Metric is the task metric that must improve.
	Metric string `yaml:"metric" json:"metric"`
	// MinImprovement: tuned must score at least base + this on Metric (absolute, 0–1 scale).
	MinImprovement float64 `yaml:"min_improvement" json:"min_improvement"`
	// MaxSanityDrop: tuned may score at most this much below base on the sanity set.
	MaxSanityDrop float64 `yaml:"max_sanity_drop" json:"max_sanity_drop"`
	// Rollout mode: tuned task success rate must beat base by at least this (0–1), and its
	// invalid tool-call rate may rise by at most MaxInvalidCallIncrease (default 0: not at all).
	MinSuccessImprovement  float64 `yaml:"min_success_improvement,omitempty" json:"min_success_improvement,omitempty"`
	MaxInvalidCallIncrease float64 `yaml:"max_invalid_call_increase,omitempty" json:"max_invalid_call_increase,omitempty"`
	// Extraction mode: tuned mutation F1 on the training packs must beat base by
	// MinF1Improvement; the guessed-when-should-ask and invalid-call rates may rise by at most
	// MaxGuessIncrease and MaxInvalidIncrease (default 0); on each held-out pack tuned F1 must
	// be at least HeldOutFloor and at most MaxHeldOutDrop below base.
	MinF1Improvement   float64 `yaml:"min_f1_improvement,omitempty" json:"min_f1_improvement,omitempty"`
	MaxGuessIncrease   float64 `yaml:"max_guess_increase,omitempty" json:"max_guess_increase,omitempty"`
	MaxInvalidIncrease float64 `yaml:"max_invalid_increase,omitempty" json:"max_invalid_increase,omitempty"`
	HeldOutFloor       float64 `yaml:"held_out_floor,omitempty" json:"held_out_floor,omitempty"`
	MaxHeldOutDrop     float64 `yaml:"max_held_out_drop,omitempty" json:"max_held_out_drop,omitempty"`
}

var builtinTypes = map[string]bool{"exact_match": true, "contains": true, "regex": true, "judge": true}

// Validate reports every problem in the eval and gate settings.
func Validate(c Config, g Gate) []string {
	var errs []string
	if len(c.Metrics) == 0 {
		errs = append(errs, "eval.metrics: at least one metric is required")
	}
	names := map[string]bool{}
	for i, m := range c.Metrics {
		field := fmt.Sprintf("eval.metrics[%d]", i)
		if m.Name == "" {
			errs = append(errs, field+".name: required")
		}
		if names[m.Name] {
			errs = append(errs, field+".name: duplicate "+m.Name)
		}
		names[m.Name] = true
		if !builtinTypes[m.Type] && customMetrics[m.Type] == nil {
			errs = append(errs, fmt.Sprintf("%s.type: unknown metric type %q", field, m.Type))
		}
		if m.Type == "regex" {
			if _, err := regexp.Compile(m.Pattern); err != nil || m.Pattern == "" {
				errs = append(errs, field+".pattern: a valid regexp is required for type regex")
			}
		}
	}
	if c.SanitySet == "" {
		errs = append(errs, "eval.sanity_set: required (general-ability checks catch forgetting)")
	}
	if c.SanityMetric != "" && !names[c.SanityMetric] {
		errs = append(errs, fmt.Sprintf("eval.sanity_metric: %q is not one of the metrics", c.SanityMetric))
	}
	if c.Temperature < 0 || c.Temperature > 2 {
		errs = append(errs, "eval.temperature: must be between 0 and 2")
	}
	switch c.Mode {
	case "", "chat":
		if g.Metric == "" {
			errs = append(errs, "gate.metric: required")
		} else if !names[g.Metric] {
			errs = append(errs, fmt.Sprintf("gate.metric: %q is not one of the eval metrics", g.Metric))
		}
	case "rollout":
		errs = append(errs, validateRollout(c.Rollout)...)
		if g.Metric != "" && !names[g.Metric] {
			errs = append(errs, fmt.Sprintf("gate.metric: %q is not one of the eval metrics", g.Metric))
		}
		if g.MinSuccessImprovement < 0 || g.MinSuccessImprovement > 1 {
			errs = append(errs, "gate.min_success_improvement: must be between 0 and 1")
		}
		if g.MaxInvalidCallIncrease < 0 || g.MaxInvalidCallIncrease > 1 {
			errs = append(errs, "gate.max_invalid_call_increase: must be between 0 and 1")
		}
	case "extraction":
		if c.Extraction == nil || len(c.Extraction.Gold) == 0 {
			errs = append(errs, "eval.extraction.gold: at least one gold file is required when eval.mode is extraction")
		} else if c.Extraction.Limit < 0 || c.Extraction.SpendLimitUSD < 0 {
			errs = append(errs, "eval.extraction: limit and spend_limit_usd must be 0 or more")
		}
		for _, f := range []struct {
			name string
			v    float64
		}{{"min_f1_improvement", g.MinF1Improvement}, {"max_guess_increase", g.MaxGuessIncrease}, {"max_invalid_increase", g.MaxInvalidIncrease},
			{"held_out_floor", g.HeldOutFloor}, {"max_held_out_drop", g.MaxHeldOutDrop}} {
			if f.v < 0 || f.v > 1 {
				errs = append(errs, "gate."+f.name+": must be between 0 and 1")
			}
		}
	default:
		errs = append(errs, fmt.Sprintf("eval.mode: %q is not chat, rollout or extraction", c.Mode))
	}
	if g.MinImprovement < 0 || g.MinImprovement > 1 {
		errs = append(errs, "gate.min_improvement: must be between 0 and 1")
	}
	if g.MaxSanityDrop < 0 || g.MaxSanityDrop > 1 {
		errs = append(errs, "gate.max_sanity_drop: must be between 0 and 1")
	}
	return errs
}

// customMetrics are registered task-specific metric functions.
var customMetrics = map[string]MetricFunc{}

// MetricFunc scores one output against the reference answer, from 0 to 1.
type MetricFunc func(output, reference string) float64

// RegisterMetric adds a custom metric type usable in run configs.
func RegisterMetric(typ string, f MetricFunc) { customMetrics[typ] = f }

// validateRollout checks the rollout section, including that its task set loads and every
// task's sandbox is defined, so a bad config fails before any model is called.
func validateRollout(r *RolloutConfig) []string {
	if r == nil {
		return []string{"eval.rollout: required when eval.mode is rollout"}
	}
	var errs []string
	if r.Attempts < 0 {
		errs = append(errs, "eval.rollout.attempts: must be 0 or more")
	}
	if r.SpendLimitUSD < 0 {
		errs = append(errs, "eval.rollout.spend_limit_usd: must be 0 or more")
	}
	if r.Limits.Steps < 0 || r.Limits.Tokens < 0 || r.Limits.Seconds < 0 {
		errs = append(errs, "eval.rollout.limits: must be 0 (default) or more")
	}
	sandboxes, err := harness.LoadSandboxes(r.SandboxesFile())
	if err != nil {
		errs = append(errs, "eval.rollout.sandboxes: "+err.Error())
	}
	if r.Tasks == "" {
		return append(errs, "eval.rollout.tasks: required")
	}
	tasks, err := harness.LoadTasks(r.Tasks)
	if err != nil {
		return append(errs, "eval.rollout.tasks: "+err.Error())
	}
	held := 0
	for _, t := range tasks {
		if t.Split == "train" {
			continue
		}
		held++
		if sandboxes != nil {
			if _, ok := sandboxes[t.Sandbox]; !ok {
				errs = append(errs, fmt.Sprintf("eval.rollout.tasks: task %s names sandbox %q, which %s does not define", t.ID, t.Sandbox, r.SandboxesFile()))
			}
		}
	}
	if held == 0 {
		errs = append(errs, "eval.rollout.tasks: no held-out tasks (all have split train)")
	}
	return errs
}
