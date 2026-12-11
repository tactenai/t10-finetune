package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/reviewapp"
)

// shippingFixer is a competent scripted agent for the "fix the one-word shipping draft"
// training task: it lists shipping drafts, opens the flagged one and proposes a full answer.
// It stands in for a teacher model so a round produces verified sessions offline.
type shippingFixer struct{}

func (shippingFixer) Name() string { return "scripted-teacher" }

func (shippingFixer) Step(_ context.Context, req harness.StepRequest) (harness.StepResult, error) {
	last := req.Messages[len(req.Messages)-1]
	mk := func(name string, args any) harness.StepResult {
		b, _ := json.Marshal(args)
		return harness.StepResult{CostKnown: true, Message: curation.Message{Role: "assistant",
			ToolCalls: []curation.ToolCall{{ID: fmt.Sprintf("t%d", len(req.Messages)), Name: name, Arguments: b}}}}
	}
	switch {
	case last.Role == "user":
		return mk("list_records", map[string]string{"state": "draft", "category": "shipping"}), nil
	case strings.Contains(last.Content, `"records"`):
		var out struct {
			Records []struct{ ID, Question string }
		}
		json.Unmarshal([]byte(last.Content), &out)
		for _, r := range out.Records {
			if strings.Contains(r.Question, "express") {
				return mk("get_record", map[string]string{"id": r.ID}), nil
			}
		}
	case strings.Contains(last.Content, `"record"`):
		var out struct{ Record curation.Record }
		json.Unmarshal([]byte(last.Content), &out)
		return mk("propose_edit", map[string]any{"record_id": out.Record.ID, "base_revision": out.Record.RevisionID, "explanation": "gave the price and speed",
			"messages": []curation.Message{out.Record.Messages[0], {Role: "assistant", Content: "Express shipping costs $12.95 and arrives in 1-2 business days."}}}), nil
	}
	return harness.StepResult{CostKnown: true, Message: curation.Message{Role: "assistant", Content: "I proposed a complete answer for the express shipping draft."}}, nil
}

// TestAgentPipelineEndToEnd runs the whole agent-session pipeline offline.
func TestAgentPipelineEndToEnd(t *testing.T) {
	work := scratchProject(t, "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(work, "fake-provider"))
	ctx := context.Background()

	// 1. Import harness logs and chat data; run the checks (session rules, verifiers, judge).
	ft(t, "source", "import", "data/examples/sessions/openai-sessions.jsonl", "--format", "openai-tools",
		"--tools", "data/examples/sessions/curation-tools.json", "--harness", "curation-mcp", "--harness-version", "0.1.0")
	ft(t, "source", "import", "data/examples/sessions/anthropic-sessions.jsonl", "--format", "anthropic",
		"--tools", "data/examples/sessions/curation-tools.json", "--harness", "curation-mcp", "--harness-version", "0.1.0")
	ft(t, "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")
	ft(t, "quality", "run", "--fake", "--yes")

	// 2. Review: mask a wasted step in the Anthropic session through the review app.
	s, err := curation.Open("data/curation.db")
	if err != nil {
		t.Fatal(err)
	}
	var anthropic *curation.Record
	recs, _ := s.List(ctx, curation.Filter{States: []curation.State{curation.StateNeedsReview}})
	for _, r := range recs {
		if strings.HasPrefix(r.Provenance.SourceRef, "anthropic-sessions") {
			anthropic = r
		}
	}
	if anthropic == nil {
		t.Fatal("the Anthropic session didn't reach review")
	}
	qc, _ := loadQualityConfig(defaultQualityConfig)
	srv, err := reviewapp.New(s, curation.Author{Name: "alice", Kind: curation.Human}, qc, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	req, _ := http.NewRequest("POST", ts.URL+"/records/"+anthropic.ID+"/steps/1/train", strings.NewReader(url.Values{"train": {"off"}, "reason": {"looked up a record that doesn't exist"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ts.URL)
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("mask step: %v %v", resp, err)
	}
	ts.Close()
	if got, _ := s.Get(ctx, anthropic.ID); got.Messages[2].Trained() || got.State != curation.StateNeedsReview {
		t.Fatalf("masked session: state %s, step 1 trained %v", got.State, got.Messages[2].Trained())
	}

	// 3. A self-training round with a scripted teacher; its audit is decided, the rest approved.
	tasks, _ := harness.LoadTasks("data/tasks/curation-train.jsonl")
	sandboxes, _ := harness.LoadSandboxes("configs/sandboxes.yaml")
	rep, err := harness.RunRound(ctx, s, harness.RoundOptions{Model: shippingFixer{}, Tasks: tasks[:1], TaskSetRef: "data/tasks/curation-train.jsonl@test",
		Sandboxes: sandboxes, Attempts: 3, Quality: qc, Harness: "curation-mcp", Created: curation.Author{Name: "alice", Kind: curation.Human},
		Audit: curation.NewRound{AuditShare: 0.3, AuditMin: 1}})
	if err != nil || rep.Passed != 3 || rep.Queued != 3 || rep.Audit != 1 {
		t.Fatalf("round %+v %v", rep, err)
	}
	_, audit, _ := s.RoundAudit(ctx, rep.Round.ID)
	s.Close()
	if err := ftErr(t, "round", "approve", rep.Round.ID); err == nil || !strings.Contains(err.Error(), "undecided") {
		t.Fatalf("bulk approval before the audit: %v", err)
	}
	t.Setenv("FT_REVIEWER", "bob") // a second reviewer audits the round
	ft(t, "review", "approve", audit.Pending[0])
	t.Setenv("FT_REVIEWER", "alice")
	if out := ft(t, "round", "approve", rep.Round.ID); !strings.Contains(out, "approved 2 sessions") {
		t.Fatalf("%s", out)
	}
	for _, id := range ids(t, curation.StateNeedsReview) {
		ft(t, "review", "approve", id)
	}

	// 4. Build, export with tools, submit to the fake provider.
	build := ft(t, "data", "build", "--train", "1", "--val", "0", "--test", "0")
	if !strings.Contains(build, "dataset version") {
		t.Fatalf("%s", build)
	}
	exp := ft(t, "data", "export", "latest", "--format", "openai-chat-tools", "--out", "export")
	if !strings.Contains(exp, "openai-chat-tools") {
		t.Fatalf("%s", exp)
	}
	lines, _ := os.ReadFile(filepath.Join("export", "train.openai-chat-tools.jsonl"))
	if !strings.Contains(string(lines), `"weight":0`) || !strings.Contains(string(lines), `"tools":[`) {
		t.Fatal("export lacks the masked step's weight or the tools")
	}
	submit := ft(t, "run", "submit", "configs/example-fake-agent.yaml", "--yes")
	if !strings.Contains(submit, "agent sessions:") || !strings.Contains(submit, "1 masked") {
		t.Fatalf("%s", submit)
	}
	runID := strings.Fields(ft(t, "run", "list"))[0]
	ft(t, "run", "status", runID, "--watch", "--interval", "1ms")

	// 5. Rollout evaluation on the curation sandbox, the gate, and the registry.
	ev := ft(t, "eval", "run", runID, "--fake", "--yes")
	if !strings.Contains(ev, "rollouts: 5 held-out tasks") || !strings.Contains(ev, "gate: reject") {
		t.Fatalf("%s", ev)
	}
	lineage := ft(t, "registry", "lineage", runID)
	want := fmt.Sprintf("round %s: 3 records generated by scripted-teacher from data/tasks/curation-train.jsonl@test; audited by bob", rep.Round.ID)
	if !strings.Contains(lineage, want) {
		t.Fatalf("lineage lacks %q:\n%s", want, lineage)
	}

	// 6. Preference pairs: an accepted and a rejected proposal on the same approved record.
	s, _ = curation.Open("data/curation.db")
	faq := ids(t, curation.StateApproved)
	var target *curation.Record
	for _, id := range faq {
		if r, _ := s.Get(ctx, id); r.ToolSet == "" && r.Provenance.Round == "" {
			target = r
			break
		}
	}
	bot := curation.Author{Name: "agent:mcp:helper", Kind: curation.Agent}
	mkProp := func(answer string) int64 {
		p, err := s.CreateProposal(ctx, bot, curation.ProposalInput{RecordID: target.ID, BaseRev: target.RevisionID,
			Messages: []curation.Message{target.Messages[0], {Role: "assistant", Content: answer}}, Explanation: answer})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	bad, good := mkProp("Maybe."), mkProp(target.Messages[1].Content+" Contact us if anything is unclear.")
	s.Close()
	ft(t, "review", "reject-proposal", fmt.Sprint(bad))
	ft(t, "review", "accept-proposal", fmt.Sprint(good))
	ft(t, "review", "approve", target.ID)
	out := ft(t, "data", "prefs", "export", "--out", "prefs.jsonl")
	pairs, _ := os.ReadFile("prefs.jsonl")
	if !strings.Contains(out, "1 preference pairs") || !strings.Contains(string(pairs), `"Maybe."`) || !strings.Contains(string(pairs), "Contact us") {
		t.Fatalf("%s\n%s", out, pairs)
	}
}
