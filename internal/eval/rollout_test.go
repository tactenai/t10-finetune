package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/quality"
)

// fixer is a test agent that solves "fix the express shipping draft" by reading tool results.
type fixer struct{}

func (fixer) Name() string { return "fixer" }

func (fixer) Step(_ context.Context, req harness.StepRequest) (harness.StepResult, error) {
	last := req.Messages[len(req.Messages)-1]
	call := func(name string, args any) harness.StepResult {
		b, _ := json.Marshal(args)
		return harness.StepResult{CostKnown: true, Message: curation.Message{Role: "assistant",
			ToolCalls: []curation.ToolCall{{ID: fmt.Sprintf("c%d", len(req.Messages)), Name: name, Arguments: b}}}}
	}
	switch {
	case last.Role == "user":
		return call("list_records", map[string]any{"state": "draft", "category": "shipping"}), nil
	case strings.Contains(last.Content, `"records"`):
		var out struct {
			Records []struct{ ID, Question string } `json:"records"`
		}
		json.Unmarshal([]byte(last.Content), &out)
		for _, r := range out.Records {
			if strings.Contains(r.Question, "express") {
				return call("get_record", map[string]string{"id": r.ID}), nil
			}
		}
	case strings.Contains(last.Content, `"record"`):
		var out struct{ Record curation.Record }
		json.Unmarshal([]byte(last.Content), &out)
		return call("propose_edit", map[string]any{"record_id": out.Record.ID, "base_revision": out.Record.RevisionID, "explanation": "fuller answer",
			"messages": []curation.Message{out.Record.Messages[0], {Role: "assistant", Content: "Express shipping costs $12.95 and arrives in 1-2 business days."}}}), nil
	}
	return harness.StepResult{CostKnown: true, Message: curation.Message{Role: "assistant", Content: "Proposed a fix."}}, nil
}

// lister looks at the drafts and gives up: a base model that doesn't know the job.
type lister struct{}

func (lister) Name() string { return "lister" }

func (lister) Step(_ context.Context, req harness.StepRequest) (harness.StepResult, error) {
	if req.Messages[len(req.Messages)-1].Role == "user" {
		return harness.StepResult{CostKnown: true, Message: curation.Message{Role: "assistant", ToolCalls: []curation.ToolCall{
			{ID: "l1", Name: "list_records", Arguments: json.RawMessage(`{"state":"draft","category":"shipping"}`)}}}}, nil
	}
	return harness.StepResult{CostKnown: true, Message: curation.Message{Role: "assistant", Content: "I fixed the express shipping draft."}}, nil
}

func rolloutSetup(t *testing.T) *RolloutRunner {
	t.Helper()
	fixture, _ := filepath.Abs("../../templates/order-management/data/fixtures/curation-sandbox.jsonl")
	tasks := []harness.TaskSpec{{Task: harness.Task{ID: "fix-express", Prompt: "Fix the draft about express shipping."}, Sandbox: "curation", Split: "test",
		Verifier: "proposal_fixes_flag", VerifierArgs: json.RawMessage(`{"question":"How much is express shipping?"}`)},
		{Task: harness.Task{ID: "training-only", Prompt: "x"}, Sandbox: "curation", Split: "train"}}
	return &RolloutRunner{Config: RolloutConfig{Attempts: 2}, Base: lister{}, Tuned: fixer{}, Tasks: tasks,
		Sandboxes: map[string]harness.SandboxConfig{"curation": {Name: "curation", Builtin: "curation", Fixture: fixture}},
		Rules:     quality.Rules{MinAnswerChars: 10}, OutDir: t.TempDir()}
}

func TestRolloutsRunBothModelsFromTheSameFixture(t *testing.T) {
	r := rolloutSetup(t)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Tasks != 1 || res.Base.Rollouts != 2 || res.Tuned.Rollouts != 2 {
		t.Fatalf("%+v", res)
	}
	if res.Tuned.SuccessRate != 1 || res.Base.SuccessRate != 0 {
		t.Fatalf("success: base %.2f tuned %.2f", res.Base.SuccessRate, res.Tuned.SuccessRate)
	}
	recs, err := LoadRollouts(res.Dir)
	if err != nil || len(recs) != 4 {
		t.Fatalf("%d saved rollouts, %v", len(recs), err)
	}
	// Both models saw the same fixture: their first list_records returned the same drafts.
	first := func(model string) string {
		for _, rec := range recs {
			if rec.Model == model && rec.Attempt == 1 {
				for _, m := range rec.Outcome.Messages {
					if m.Role == "tool" {
						return m.Content
					}
				}
			}
		}
		return ""
	}
	base, tuned := first("base"), first("tuned")
	if base == "" || tuned == "" || !strings.Contains(base, "express") {
		t.Fatalf("base %q tuned %q", base, tuned)
	}
	if base != tuned {
		t.Fatalf("models saw different fixtures:\n%s\n%s", base, tuned)
	}
	// Saved sessions are complete and valid records.
	for _, rec := range recs {
		if err := curation.ValidateMessages(rec.Outcome.Messages); err != nil {
			t.Fatalf("%s/%s: %v", rec.Task, rec.Model, err)
		}
	}
}

func TestAgentMetricsAndRecompute(t *testing.T) {
	out := func(steps int, calls []harness.CallEvent, cost float64, reason string) *harness.Outcome {
		return &harness.Outcome{Steps: steps, Calls: calls, CostUSD: cost, CostKnown: true, StopReason: reason}
	}
	ok, bad := harness.CallEvent{Name: "get_record"}, harness.CallEvent{Name: "x", Invalid: "unknown tool"}
	recs := []RolloutRecord{
		{Task: "a", Model: "base", Outcome: out(2, []harness.CallEvent{ok}, 0.01, "answered"), Verdict: harness.Verdict{Status: harness.Fail}},
		{Task: "b", Model: "base", Outcome: out(4, []harness.CallEvent{ok, ok, bad}, 0.03, "step limit"), Verdict: harness.Verdict{Status: harness.Pass}},
		{Task: "a", Model: "tuned", Outcome: out(3, []harness.CallEvent{ok, ok}, 0.02, "answered"), Verdict: harness.Verdict{Status: harness.Pass}},
		{Task: "b", Model: "tuned", Outcome: out(1, []harness.CallEvent{ok, {Name: "rm", Disallowed: true}}, 0.02, "answered"), Verdict: harness.Verdict{Status: harness.Unverified}},
	}
	a := SummarizeRollouts(recs)
	if a.Base.SuccessRate != 0.5 || a.Base.InvalidCallRate != 0.25 || a.Base.MeanSteps != 3 || a.Base.MeanCostUSD != 0.02 || a.Base.StopReasons["step limit"] != 1 {
		t.Fatalf("base %+v", a.Base)
	}
	if a.Tuned.SuccessRate != 0.5 || a.Tuned.Unverified != 1 || a.Tuned.InvalidCallRate != 0 || a.Tuned.DisallowedCalls != 1 {
		t.Fatalf("tuned %+v", a.Tuned)
	}
	// Recompute from saved rollouts gives the same metrics.
	dir := t.TempDir()
	for i, r := range recs {
		r.Attempt = i
		saveRollout(dir, r)
	}
	loaded, err := LoadRollouts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again := SummarizeRollouts(loaded); mustJSON(again) != mustJSON(a) {
		t.Fatalf("recompute differs:\n%s\n%s", mustJSON(again), mustJSON(a))
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestRolloutGate(t *testing.T) {
	sanity := map[string]Comparison{"exact": {Base: 0.8, Tuned: 0.8, N: 10}}
	agent := func(bs, ts, bi, ti float64, bd, td int) *AgentResults {
		return &AgentResults{Base: AgentMetrics{Rollouts: 10, SuccessRate: bs, InvalidCallRate: bi, DisallowedCalls: bd},
			Tuned: AgentMetrics{Rollouts: 10, SuccessRate: ts, InvalidCallRate: ti, DisallowedCalls: td}}
	}
	g := Gate{MinSuccessImprovement: 0.1, MaxSanityDrop: 0.05}
	if d := Decide(&Results{Agent: agent(0.4, 0.6, 0.1, 0.1, 0, 0), Sanity: sanity}, g); !d.Promote {
		t.Fatalf("should promote: %v", d.Reasons)
	}
	d := Decide(&Results{Agent: agent(0.4, 0.7, 0.05, 0.12, 0, 0), Sanity: sanity}, g)
	if d.Promote || !strings.Contains(strings.Join(d.Reasons, "\n"), "invalid tool calls: tuned 0.120 vs base 0.050 rises 0.070") {
		t.Fatalf("better success, more invalid calls: %v", d.Reasons)
	}
	if d := Decide(&Results{Agent: agent(0.4, 0.45, 0, 0, 0, 0), Sanity: sanity}, g); d.Promote {
		t.Fatal("too small a success gain promoted")
	}
	if d := Decide(&Results{Agent: agent(0.4, 0.8, 0, 0, 1, 2), Sanity: sanity}, g); d.Promote {
		t.Fatal("more disallowed calls promoted")
	}
	if d := Decide(&Results{Agent: agent(0.4, 0.8, 0, 0, 0, 0), Sanity: map[string]Comparison{"exact": {Base: 0.8, Tuned: 0.6, N: 10}}}, g); d.Promote {
		t.Fatal("sanity drop ignored in rollout mode")
	}
}
