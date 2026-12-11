package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

func openTestSandbox(t *testing.T) (Sandbox, string) {
	t.Helper()
	fixture, id := testFixture(t)
	sb, err := Open(ctx, SandboxConfig{Name: "curation", Builtin: "curation", Fixture: fixture})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	return sb, id
}

func call(name, args string) curation.Message {
	return curation.Message{ToolCalls: []curation.ToolCall{{Name: name, Arguments: json.RawMessage(args)}}}
}

func TestRunRecordsCompleteSession(t *testing.T) {
	sb, id := openTestSandbox(t)
	m := &Scripted{Label: "teacher", Turns: []curation.Message{
		call("get_record", fmt.Sprintf(`{"id":%q}`, id)),
		{Content: "The record is a draft with a one-word answer."},
	}}
	o, err := Run(ctx, m, sb, Task{ID: "t1", Prompt: "What's wrong with " + id + "?", System: "You curate data."}, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if !o.Answered() || o.Steps != 2 || len(o.Messages) != 5 || o.Model != "teacher" || o.InvalidCalls() != 0 {
		t.Fatalf("%+v", o)
	}
	if tm := o.Messages[3]; tm.Role != "tool" || tm.ToolCallID != o.Messages[2].ToolCalls[0].ID || !strings.Contains(tm.Content, "express shipping") {
		t.Fatalf("tool result %+v", tm)
	}
	// The session is a valid record pinned to the sandbox's tool set.
	s, _ := curation.Open(t.TempDir() + "/c.db")
	defer s.Close()
	ts, err := s.PutToolSet(ctx, curation.Author{Name: "harness", Kind: curation.System}, "curation", "", o.Tools)
	if err != nil || ts.Hash != o.ToolSetHash {
		t.Fatalf("tool set %v %v", ts, err)
	}
	r, err := s.CreateRecord(ctx, curation.Author{Name: "harness", Kind: curation.System}, o.NewRecord("shipping", curation.Provenance{Origin: curation.OriginSynthetic}))
	if err != nil || r.ToolSet != ts.Hash || r.Provenance.Model != "teacher" {
		t.Fatalf("record %+v %v", r, err)
	}
}

func TestRunStopsAtStepLimitAndKeepsSession(t *testing.T) {
	sb, id := openTestSandbox(t)
	m := &Scripted{Turns: []curation.Message{call("get_record", fmt.Sprintf(`{"id":%q}`, id))}, Loop: true}
	o, err := Run(ctx, m, sb, Task{ID: "loop", Prompt: "check it"}, Limits{Steps: 4})
	if err != nil {
		t.Fatal(err)
	}
	if o.StopReason != StopSteps || o.Answered() || o.Steps != 4 || len(o.Calls) != 4 || len(o.Messages) != 1+4*2 {
		t.Fatalf("%s after %d steps, %d messages", o.StopReason, o.Steps, len(o.Messages))
	}
	if err := curation.ValidateMessages(o.Messages); err != nil {
		t.Fatalf("stopped session is not a valid record: %v", err)
	}
}

func TestRunCountsInvalidAndDisallowedCalls(t *testing.T) {
	sb, _ := openTestSandbox(t)
	m := &Scripted{Turns: []curation.Message{
		call("delete_record", `{"id":"r_1"}`),         // unknown tool
		call("get_record", `{"identifier":"r_1"}`),    // schema: id required
		call("suggest_guideline", `{"addition":"x"}`), // disallowed in this run
		{Content: "Gave up."},
	}}
	o, err := Run(ctx, m, sb, Task{Prompt: "go"}, Limits{Disallowed: []string{"suggest_guideline"}})
	if err != nil {
		t.Fatal(err)
	}
	if o.InvalidCalls() != 2 || o.DisallowedCalls() != 1 || !o.Answered() {
		t.Fatalf("%+v", o.Calls)
	}
	if !strings.Contains(o.Calls[0].Invalid, "unknown tool") || !strings.Contains(o.Calls[1].Invalid, "arguments") {
		t.Fatalf("%+v", o.Calls)
	}
	for _, i := range []int{2, 4, 6} {
		if !o.Messages[i].IsError {
			t.Errorf("message %d should be a tool error: %+v", i, o.Messages[i])
		}
	}
}

type failing struct{ err error }

func (f failing) Name() string { return "failing" }
func (f failing) Step(ctx context.Context, _ StepRequest) (StepResult, error) {
	if f.err == nil {
		<-ctx.Done()
		return StepResult{}, ctx.Err()
	}
	return StepResult{}, f.err
}

type unparsable struct{}

func (unparsable) Name() string { return "u" }
func (unparsable) Step(context.Context, StepRequest) (StepResult, error) {
	return StepResult{Message: curation.Message{Role: "assistant", Content: "<tool_call>{bad"}, ParseError: "malformed"}, nil
}

func TestRunStopReasons(t *testing.T) {
	sb, _ := openTestSandbox(t)
	for _, c := range []struct {
		m    Model
		lim  Limits
		want string
	}{
		{failing{fmt.Errorf("wrapped: %w", llm.ErrBudgetExhausted)}, Limits{}, StopSpend},
		{failing{errors.New("HTTP 500")}, Limits{}, StopModel},
		{failing{}, Limits{timeOverride: 50 * time.Millisecond}, StopTime},
		{unparsable{}, Limits{}, StopMalformed},
	} {
		o, err := Run(ctx, c.m, sb, Task{Prompt: "go"}, c.lim)
		if err != nil || o.StopReason != c.want {
			t.Errorf("%T: got %v %v, want %s", c.m, o, err, c.want)
		}
	}
	o, _ := Run(ctx, unparsable{}, sb, Task{Prompt: "go"}, Limits{})
	if o.InvalidCalls() != 1 {
		t.Fatalf("malformed call not counted: %+v", o.Calls)
	}
}

type tokenModel struct{ Scripted }

func (m *tokenModel) Step(ctx context.Context, r StepRequest) (StepResult, error) {
	res, err := m.Scripted.Step(ctx, r)
	res.InputTokens, res.OutputTokens = 300, 50
	return res, err
}

func TestRunStopsAtTokenLimit(t *testing.T) {
	sb, _ := openTestSandbox(t)
	m := &tokenModel{Scripted{Turns: []curation.Message{call("list_records", `{}`)}, Loop: true}}
	o, err := Run(ctx, m, sb, Task{Prompt: "go"}, Limits{Tokens: 1000})
	if err != nil || o.StopReason != StopTokens || o.Steps != 3 {
		t.Fatalf("%v after %d steps: %v", o.StopReason, o.Steps, err)
	}
}

func TestContinueReplaysPrefixThenRuns(t *testing.T) {
	sb, s := shipped(t)
	r := idOf(t, s, "How much is express shipping?")
	prefix := []curation.Message{{Role: "user", Content: "Fix the express draft."}}
	turn := proposeTurn(r, "Express shipping costs $12.95.")
	turn.Role, turn.ToolCalls[0].ID = "assistant", "p1"
	prefix = append(prefix, turn, curation.Message{Role: "tool", ToolCallID: "p1", Content: `{"proposal_id":1}`})
	o, err := Continue(ctx, &Scripted{Turns: []curation.Message{{Content: "Proposed a fix (proposal 1)."}}}, sb, prefix, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if o.Steps != 1 || len(o.Messages) != 4 || o.Messages[3].Content != "Proposed a fix (proposal 1)." {
		t.Fatalf("%+v", o)
	}
	// The prefix's propose_edit ran in this sandbox, so its state matches the earlier steps.
	if ps, _ := s.Proposals(ctx, curation.ProposalFilter{RecordID: r.ID}); len(ps) != 1 {
		t.Fatalf("prefix not replayed: %d proposals", len(ps))
	}
}
