package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/quality"
)

// solver proposes a fix for the express draft, reading ids from the sandbox; each step
// costs $0.10 against the budget.
type solver struct{ budget *llm.Budget }

func (m solver) Name() string { return "solver" }

func (m solver) Step(ctx context.Context, req StepRequest) (StepResult, error) {
	if m.budget != nil {
		if err := m.budget.Reserve(0.10); err != nil {
			return StepResult{}, err
		}
	}
	last := req.Messages[len(req.Messages)-1]
	mk := func(name string, args any) StepResult {
		b, _ := json.Marshal(args)
		return StepResult{CostUSD: 0.10, CostKnown: true, Message: curation.Message{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: fmt.Sprintf("s%d", len(req.Messages)), Name: name, Arguments: b}}}}
	}
	switch {
	case last.Role == "user":
		return mk("list_records", map[string]string{"state": "draft", "category": "shipping"}), nil
	case strings.Contains(last.Content, `"records"`):
		var out struct{ Records []struct{ ID string } }
		json.Unmarshal([]byte(last.Content), &out)
		if len(out.Records) > 0 {
			return mk("get_record", map[string]string{"id": out.Records[0].ID}), nil
		}
	case strings.Contains(last.Content, `"record"`):
		var out struct{ Record curation.Record }
		json.Unmarshal([]byte(last.Content), &out)
		return mk("propose_edit", map[string]any{"record_id": out.Record.ID, "base_revision": out.Record.RevisionID, "explanation": "fuller",
			"messages": []curation.Message{out.Record.Messages[0], {Role: "assistant", Content: "Express shipping costs $12.95 and arrives in 1-2 business days."}}}), nil
	}
	return StepResult{CostUSD: 0.10, CostKnown: true, Message: curation.Message{Role: "assistant", Content: "Proposed a fix."}}, nil
}

func roundStore(t *testing.T) *curation.Store {
	t.Helper()
	s, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func roundOptions(m Model, attempts int) RoundOptions {
	fixture, _ := filepath.Abs(shippedFixture)
	return RoundOptions{Model: m, Attempts: attempts, Harness: "curation-mcp", TaskSetRef: "test-tasks",
		Tasks: []TaskSpec{
			{Task: Task{ID: "fix-express", Prompt: "Fix the express shipping draft."}, Sandbox: "curation", Category: "shipping", Split: "train",
				Verifier: "proposal_fixes_flag", VerifierArgs: json.RawMessage(`{"question":"How much is express shipping?"}`)},
			{Task: Task{ID: "no-verifier", Prompt: "Tidy something."}, Sandbox: "curation", Split: "train"},
			{Task: Task{ID: "held-out", Prompt: "Never run in a round."}, Sandbox: "curation", Split: "test", Verifier: "no_state_change"},
		},
		Sandboxes: map[string]SandboxConfig{"curation": {Name: "curation", Builtin: "curation", Fixture: fixture}},
		Quality:   quality.Config{Rules: quality.Rules{MinAnswerChars: 10}},
		Audit:     curation.NewRound{AuditShare: 0.2, AuditMin: 2},
		Created:   curation.Author{Name: "alice", Kind: curation.Human},
	}
}

func TestRoundStoresAttemptsWithProvenance(t *testing.T) {
	s := roundStore(t)
	rep, err := RunRound(ctx, s, roundOptions(solver{}, 3))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sessions != 6 || rep.Passed != 3 || rep.Unverified != 3 || rep.Round.Status != "done" || rep.Round.Model != "solver" {
		t.Fatalf("%+v %+v", rep, rep.Round)
	}
	recs, _ := s.RoundRecords(ctx, rep.Round.ID)
	attempts := map[string][]int{}
	for _, r := range recs {
		p := r.Provenance
		if p.Origin != curation.OriginRound || p.Model != "solver" || r.ToolSet == "" {
			t.Fatalf("provenance %+v", p)
		}
		attempts[p.TaskID] = append(attempts[p.TaskID], p.Attempt)
	}
	if len(attempts["fix-express"]) != 3 || len(attempts["no-verifier"]) != 3 || attempts["held-out"] != nil {
		t.Fatalf("attempts %v", attempts)
	}
}

func TestRoundStopsAtSpendLimitKeepingWhatItMade(t *testing.T) {
	s := roundStore(t)
	budget := &llm.Budget{LimitUSD: 0.95} // each fix-express attempt takes 4 steps at $0.10
	rep, err := RunRound(ctx, s, roundOptions(solver{budget: budget}, 5))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Round.Status != "stopped" || !strings.Contains(rep.Round.Note, "spend limit") {
		t.Fatalf("round %+v", rep.Round)
	}
	recs, _ := s.RoundRecords(ctx, rep.Round.ID)
	if rep.Sessions != len(recs) || len(recs) != 3 || rep.Passed != 2 {
		t.Fatalf("kept %d sessions (%+v)", len(recs), rep)
	}
}

func TestRoundQueuesOnlyVerifiedSessionsAndDrawsAudit(t *testing.T) {
	s := roundStore(t)
	rep, err := RunRound(ctx, s, roundOptions(solver{}, 3))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Queued != 3 || rep.Audit != 2 {
		t.Fatalf("queued %d, audit %d", rep.Queued, rep.Audit)
	}
	recs, _ := s.RoundRecords(ctx, rep.Round.ID)
	audit := 0
	for _, r := range recs {
		st, _ := quality.Status(ctx, s, r)
		if r.Provenance.TaskID == "no-verifier" && r.State != curation.StateDraft {
			t.Fatalf("unverifiable session promoted: %s", r.State)
		}
		if r.Provenance.TaskID == "fix-express" && (r.State != curation.StateNeedsReview || st.Verdict != "pass") {
			t.Fatalf("verified session %s %s", r.State, st.Verdict)
		}
		if st.Audit {
			audit++
		}
	}
	if audit != 2 {
		t.Fatalf("%d audit-sampled sessions", audit)
	}
}

func TestRoundBulkApprovalWaitsForAudit(t *testing.T) {
	s := roundStore(t)
	o := roundOptions(solver{}, 5)
	o.Audit = curation.NewRound{AuditShare: 0.2, AuditMin: 2, MaxAuditReject: 0.4}
	rep, err := RunRound(ctx, s, o)
	if err != nil || rep.Queued != 5 || rep.Audit != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
	alice := curation.Author{Name: "alice", Kind: curation.Human}
	if _, err := s.ApproveRoundRest(ctx, alice, rep.Round.ID); !errors.Is(err, curation.ErrAuditPending) || !strings.Contains(err.Error(), "2 of 2 audit sessions are still undecided") {
		t.Fatalf("bulk approval before the audit: %v", err)
	}
	_, audit, _ := s.RoundAudit(ctx, rep.Round.ID)
	// Reviewers reject both audit sessions: over the 40% limit, bulk approval stays blocked.
	for _, id := range audit.Pending {
		s.SetState(ctx, alice, id, curation.StateRejected, "proposal invents a price")
	}
	if _, err := s.ApproveRoundRest(ctx, alice, rep.Round.ID); !errors.Is(err, curation.ErrAuditFailed) {
		t.Fatalf("failed audit didn't block: %v", err)
	}
	// Another round where the audit passes: the rest is approved, each under the normal rules.
	o.Audit.MaxAuditReject = 0.5
	rep2, _ := RunRound(ctx, s, o)
	_, audit2, _ := s.RoundAudit(ctx, rep2.Round.ID)
	s.SetState(ctx, alice, audit2.Pending[0], curation.StateApproved, "")
	s.SetState(ctx, alice, audit2.Pending[1], curation.StateRejected, "too long")
	res, err := s.ApproveRoundRest(ctx, alice, rep2.Round.ID)
	if err != nil || res.Approved != 3 || res.Skipped["not in the review queue (draft)"] != 5 {
		t.Fatalf("%+v %v", res, err)
	}
	recs, _ := s.RoundRecords(ctx, rep2.Round.ID)
	for _, r := range recs {
		if r.Provenance.TaskID == "no-verifier" && r.State == curation.StateApproved {
			t.Fatal("unverified session approved in bulk")
		}
	}
}
