package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

var (
	ctx      = context.Background()
	alice    = curation.Author{Name: "alice", Kind: curation.Human}
	importer = curation.Author{Name: "importer", Kind: curation.System}
)

func setup(t *testing.T) (*curation.Store, *Agent, *llm.Fake) {
	t.Helper()
	s, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f := &llm.Fake{ModelName: "agent-model", Respond: llm.DryRunResponder}
	return s, &Agent{Store: s, Client: &llm.Client{Model: f, Pricing: llm.Pricing{InputPerM: 1, OutputPerM: 1}, Budget: &llm.Budget{}}}, f
}

func rec(t *testing.T, s *curation.Store, q, a string) *curation.Record {
	t.Helper()
	r, err := s.CreateRecord(ctx, importer, curation.NewRecord{
		Messages: []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: a}}, Category: "returns",
		Provenance: curation.Provenance{Origin: curation.OriginDocument, Passage: "Refunds are issued within 14 days."},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestProposeLeavesRecordUnchangedAndUsesContext(t *testing.T) {
	s, a, f := setup(t)
	s.AddGuideline(ctx, alice, curation.GuidelineReview, "Always state the exact number of days.")
	// A prior reviewer correction on a similar record.
	prior := rec(t, s, "When do I get my money?", "Soon.")
	s.AddRevision(ctx, alice, prior.ID, []curation.Message{{Role: "user", Content: "When do I get my money?"}, {Role: "assistant", Content: "Within 14 days."}}, "be specific")
	r := rec(t, s, "How long do refunds take?", "A while.")
	p, err := a.Propose(ctx, r.ID, "correct the answer against the source passage")
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != curation.ProposalPending || p.Author.Kind != curation.Agent || p.Model != "agent-model" || p.CostUSD <= 0 || p.Explanation == "" {
		t.Fatalf("proposal %+v", p)
	}
	if got, _ := s.Get(ctx, r.ID); got.Messages[1].Content != "A while." {
		t.Fatal("record changed before acceptance")
	}
	sent := f.Calls[len(f.Calls)-1].Messages
	sys, user := sent[0].Content, sent[1].Content
	for _, want := range []string{"Always state the exact number of days.", "Soon.", "Within 14 days."} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
	if !strings.Contains(user, "Refunds are issued within 14 days.") {
		t.Error("source passage not sent")
	}
	got, err := s.AcceptProposal(ctx, alice, p.ID)
	if err != nil || !strings.Contains(got.Messages[1].Content, "[edited:") {
		t.Fatalf("accept: %v %+v", err, got)
	}
	revs, _ := s.Revisions(ctx, r.ID)
	if last := revs[len(revs)-1]; last.Author.Kind != curation.Agent || last.AcceptedBy != "alice" {
		t.Fatalf("revision %+v", last)
	}
}

func TestAgentDeclinesToDecide(t *testing.T) {
	s, a, f := setup(t)
	r := rec(t, s, "q", "a")
	for _, instr := range []string{"approve this record", "Please reject it", "mark these as approved", "set the state to rejected"} {
		if _, err := a.Propose(ctx, r.ID, instr); !errors.Is(err, ErrCannotDecide) {
			t.Errorf("%q: got %v", instr, err)
		}
	}
	if _, err := a.StartBulk(ctx, alice, "approve all of them", []string{r.ID}, 1); !errors.Is(err, ErrCannotDecide) {
		t.Errorf("bulk: got %v", err)
	}
	if f.CallCount() != 0 {
		t.Fatal("model was called for a decision request")
	}
	if got, _ := s.Get(ctx, r.ID); got.State != curation.StateDraft {
		t.Fatalf("state changed: %s", got.State)
	}
	// Ordinary instructions that mention these words are fine.
	if _, err := a.Propose(ctx, r.ID, "make the answer acceptable to a customer who was rejected before"); err != nil {
		t.Fatalf("false positive: %v", err)
	}
}

func TestBulkPreviewThenContinue(t *testing.T) {
	s, a, _ := setup(t)
	var ids []string
	for i := 0; i < 8; i++ {
		ids = append(ids, rec(t, s, fmt.Sprintf("question %d", i), fmt.Sprintf("answer %d", i)).ID)
	}
	est, err := a.EstimateBulk(ctx, ids)
	if err != nil || est <= 0 {
		t.Fatalf("estimate %v %v", est, err)
	}
	res, err := a.StartBulk(ctx, alice, "add a polite closing", ids, 3)
	if err != nil {
		t.Fatal(err)
	}
	if res.Proposed != 3 || res.Remaining != 5 {
		t.Fatalf("preview %+v", res)
	}
	for _, id := range ids {
		if r, _ := s.Get(ctx, id); strings.Contains(r.Messages[1].Content, "edited") {
			t.Fatal("bulk changed a record before acceptance")
		}
	}
	res2, err := a.ContinueBulk(ctx, res.Batch.ID, 0)
	if err != nil || res2.Proposed != 5 || res2.Remaining != 0 {
		t.Fatalf("continue %+v %v", res2, err)
	}
	if res3, _ := a.ContinueBulk(ctx, res.Batch.ID, 0); res3.Proposed != 0 {
		t.Fatalf("records re-run: %+v", res3)
	}
	props, _ := s.Proposals(ctx, curation.ProposalFilter{BatchID: res.Batch.ID, Status: curation.ProposalPending})
	if len(props) != 8 {
		t.Fatalf("%d pending proposals", len(props))
	}
}

func TestBulkStopsAtSpendLimit(t *testing.T) {
	s, a, _ := setup(t)
	var ids []string
	for i := 0; i < 20; i++ {
		ids = append(ids, rec(t, s, fmt.Sprintf("q%d", i), fmt.Sprintf("a%d", i)).ID)
	}
	a.Client.Budget = &llm.Budget{LimitUSD: 0.004}
	res, err := a.StartBulk(ctx, alice, "fix tone", ids, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Stopped == "" || res.Proposed == 0 || res.Proposed+res.Remaining != 20 {
		t.Fatalf("%+v", res)
	}
}

func TestVariantsAreLinkedDrafts(t *testing.T) {
	s, a, _ := setup(t)
	r := rec(t, s, "How long do refunds take?", "Within 14 days.")
	if _, err := a.Variants(ctx, r.ID, 2); err == nil {
		t.Fatal("variants from an unapproved record")
	}
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, r.ID, curation.StateNeedsReview, "passed automatic checks")
	s.SetState(ctx, alice, r.ID, curation.StateApproved, "")
	ids, err := a.Variants(ctx, r.ID, 5)
	if err != nil || len(ids) != 5 {
		t.Fatalf("%v %v", ids, err)
	}
	v, _ := s.Get(ctx, ids[0])
	if v.State != curation.StateDraft || v.Provenance.Origin != curation.OriginVariant || len(v.Provenance.ParentIDs) != 1 || v.Provenance.ParentIDs[0] != r.ID || v.Category != "returns" {
		t.Fatalf("variant %+v", v)
	}
}

func TestGuidelineSuggestionNeedsAcceptance(t *testing.T) {
	s, a, _ := setup(t)
	if _, err := a.SuggestGuideline(ctx, ""); err == nil {
		t.Fatal("suggested from no corrections")
	}
	for i := 0; i < 3; i++ {
		r := rec(t, s, fmt.Sprintf("q%d", i), "Soon.")
		s.AddRevision(ctx, alice, r.ID, []curation.Message{{Role: "user", Content: fmt.Sprintf("q%d", i)}, {Role: "assistant", Content: "Within 14 days."}}, "give the number of days")
	}
	s.AddGuideline(ctx, alice, curation.GuidelineReview, "Be correct.")
	g, err := a.SuggestGuideline(ctx, "")
	if err != nil || g.Status != curation.SuggestionPending || !strings.Contains(g.Evidence, "3 corrections") {
		t.Fatalf("%+v %v", g, err)
	}
	if cur, _ := s.CurrentGuideline(ctx, curation.GuidelineReview); cur.Version != 1 {
		t.Fatal("suggestion took effect without acceptance")
	}
	if _, err := s.DecideGuidelineSuggestion(ctx, a.Author(), g.ID, true); !errors.Is(err, curation.ErrHumanOnly) {
		t.Fatalf("agent accepted its own suggestion: %v", err)
	}
	out, err := s.DecideGuidelineSuggestion(ctx, alice, g.ID, true)
	if err != nil || out.Version != 2 || !strings.HasPrefix(out.Body, "Be correct.\n- ") {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestMCPClientCanProposeButNotApplyOrApprove(t *testing.T) {
	s, a, _ := setup(t)
	r := rec(t, s, "How long do refunds take?", "A while.")
	s.SetState(ctx, importer, r.ID, curation.StateNeedsReview, "")
	srv := (&MCPServer{Store: s, As: "claude-code", Agent: a}).Server()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range tools.Tools {
		for _, bad := range []string{"approve", "reject", "accept", "apply", "set_state", "edit_record"} {
			if strings.Contains(tl.Name, bad) {
				t.Errorf("tool %q lets a client make a review decision", tl.Name)
			}
		}
	}

	call := func(name string, args any) (*mcp.CallToolResult, error) {
		return cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	}
	res, err := call("list_records", map[string]any{})
	if err != nil || res.IsError {
		t.Fatalf("list_records: %v %+v", err, res)
	}
	res, err = call("propose_edit", map[string]any{
		"record_id":   r.ID,
		"messages":    []map[string]string{{"role": "user", "content": "How long do refunds take?"}, {"role": "assistant", "content": "Within 14 days."}},
		"explanation": "match the policy",
	})
	if err != nil || res.IsError {
		t.Fatalf("propose_edit: %v %+v", err, res)
	}
	var out ProposalOut
	b, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(b, &out)
	if out.Status != "pending" {
		t.Fatalf("out %+v", out)
	}
	p, _ := s.GetProposal(ctx, out.ProposalID)
	if p.Author.Name != "agent:mcp:claude-code" || p.Author.Kind != curation.Agent {
		t.Fatalf("author %+v", p.Author)
	}
	if got, _ := s.Get(ctx, r.ID); got.Messages[1].Content != "A while." || got.State != curation.StateNeedsReview {
		t.Fatal("MCP call changed the record or its state")
	}
	if res, err := call("approve_record", map[string]any{"id": r.ID}); err == nil && !res.IsError {
		t.Fatal("unknown tool accepted")
	}
	res, err = call("agent_bulk", map[string]any{"record_ids": []string{r.ID}, "instruction": "approve everything"})
	if err == nil && !res.IsError {
		t.Fatal("agent_bulk accepted a decision instruction")
	}
	res, err = call("create_draft", map[string]any{"messages": []map[string]string{{"role": "user", "content": "new q"}, {"role": "assistant", "content": "new a"}}, "parent_ids": []string{r.ID}})
	if err != nil || res.IsError {
		t.Fatalf("create_draft: %v %+v", err, res)
	}
}

func TestMCPServerReportsProject(t *testing.T) {
	s, _, _ := setup(t)
	srv := (&MCPServer{Store: s, As: "claude-code", Project: "sales"}).Server()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res := cs.InitializeResult()
	if res.ServerInfo.Title != "ft curation · project sales" || !strings.Contains(res.Instructions, "project sales") {
		t.Fatalf("%+v %q", res.ServerInfo, res.Instructions)
	}
}
