package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rolloutFiles(t *testing.T) (tasks, sandboxes string) {
	t.Helper()
	dir := t.TempDir()
	tasks = filepath.Join(dir, "tasks.jsonl")
	os.WriteFile(tasks, []byte(`{"id":"a","task":"fix it","sandbox":"curation","verifier":"no_state_change","split":"test"}
{"id":"b","task":"other","sandbox":"mine","verifier":"no_state_change"}
{"id":"c","task":"train only","sandbox":"nowhere","split":"train"}
`), 0o644)
	sandboxes = filepath.Join(dir, "sandboxes.yaml")
	os.WriteFile(sandboxes, []byte("sandboxes:\n  - name: curation\n    builtin: curation\n    fixture: f.jsonl\n"), 0o644)
	return
}

func rolloutCfg(tasks, sandboxes string) Config {
	return Config{Mode: "rollout", Metrics: []MetricConfig{{Name: "exact", Type: "exact_match"}}, SanitySet: "sanity.jsonl",
		Rollout: &RolloutConfig{Tasks: tasks, Sandboxes: sandboxes}}
}

func TestRolloutConfigRefusesMissingSandbox(t *testing.T) {
	tasks, sb := rolloutFiles(t)
	errs := strings.Join(Validate(rolloutCfg(tasks, sb), Gate{MinSuccessImprovement: 0.1}), "\n")
	if !strings.Contains(errs, `task b names sandbox "mine"`) {
		t.Fatalf("missing sandbox not reported:\n%s", errs)
	}
	if strings.Contains(errs, "nowhere") {
		t.Fatalf("train-only task checked:\n%s", errs)
	}
}

func TestRolloutConfigListsEveryProblem(t *testing.T) {
	c := rolloutCfg("", "/no/such/sandboxes.yaml")
	c.Rollout.Attempts, c.Rollout.SpendLimitUSD = -1, -2
	errs := strings.Join(Validate(c, Gate{MinSuccessImprovement: 2, MaxInvalidCallIncrease: -1}), "\n")
	for _, want := range []string{"attempts", "spend_limit_usd", "sandboxes:", "tasks: required", "min_success_improvement", "max_invalid_call_increase"} {
		if !strings.Contains(errs, want) {
			t.Errorf("missing %q in:\n%s", want, errs)
		}
	}
	if errs := Validate(Config{Mode: "rollout", Metrics: []MetricConfig{{Name: "e", Type: "exact_match"}}, SanitySet: "s"}, Gate{}); !strings.Contains(strings.Join(errs, ""), "eval.rollout: required") {
		t.Fatalf("%v", errs)
	}
	if errs := Validate(Config{Mode: "agentic", Metrics: []MetricConfig{{Name: "e", Type: "exact_match"}}, SanitySet: "s"}, Gate{Metric: "e"}); !strings.Contains(strings.Join(errs, ""), `"agentic" is not chat, rollout or extraction`) {
		t.Fatalf("%v", errs)
	}
}

func TestRolloutConfigValid(t *testing.T) {
	tasks, sb := rolloutFiles(t)
	os.WriteFile(tasks, []byte(`{"id":"a","task":"fix it","sandbox":"curation","verifier":"no_state_change","split":"test"}`+"\n"), 0o644)
	if errs := Validate(rolloutCfg(tasks, sb), Gate{MinSuccessImprovement: 0.1}); len(errs) != 0 {
		t.Fatal(errs)
	}
}
