package reviewapp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
)

var (
	ctx      = context.Background()
	alice    = curation.Author{Name: "alice", Kind: curation.Human}
	importer = curation.Author{Name: "importer", Kind: curation.System}
)

type fixture struct {
	s   *curation.Store
	srv *Server
	ts  *httptest.Server
	c   *http.Client
}

func setup(t *testing.T, agent Agent) *fixture {
	t.Helper()
	s, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	qc := quality.Config{}
	qc.Defaults()
	srv, err := New(s, alice, qc, agent)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &fixture{s: s, srv: srv, ts: ts, c: c}
}

// queued adds a record already in needs_review, optionally with a judge score.
func (f *fixture) queued(t *testing.T, q, a string, score float64) *curation.Record {
	t.Helper()
	r, err := f.s.CreateRecord(ctx, importer, curation.NewRecord{
		Messages:   []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: a}},
		Category:   "returns",
		Provenance: curation.Provenance{Origin: curation.OriginDocument, SourceRef: "policy.md#passage-1", Passage: "Refunds within 14 days."},
	})
	if err != nil {
		t.Fatal(err)
	}
	if score > 0 {
		f.s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalScore, Name: "judge", Value: score, Detail: `{"rationale":"because"}`})
	}
	if err := f.s.SetState(ctx, importer, r.ID, curation.StateNeedsReview, "test"); err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *fixture) get(t *testing.T, path string) (int, string) {
	t.Helper()
	resp, err := f.c.Get(f.ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (f *fixture) post(t *testing.T, path string, form url.Values) *http.Response {
	t.Helper()
	resp, err := f.c.PostForm(f.ts.URL+path, form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestQueuePageLoads(t *testing.T) {
	f := setup(t, nil)
	f.queued(t, "How long do refunds take?", "14 days.", 4)
	code, body := f.get(t, "/queue")
	if code != 200 || !strings.Contains(body, "How long do refunds take?") || !strings.Contains(body, "<b>alice</b>") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := f.get(t, "/static/htmx.min.js"); code != 200 {
		t.Fatal("htmx not served")
	}
}

func TestNeedsHumanReviewer(t *testing.T) {
	s, _ := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	defer s.Close()
	if _, err := New(s, curation.Author{Name: "bot", Kind: curation.Agent}, quality.Config{}, nil); err == nil {
		t.Fatal("app started with a non-human reviewer")
	}
}

func TestQueueOrderingAndFilters(t *testing.T) {
	f := setup(t, nil)
	f.queued(t, "high", "great answer", 5)
	f.queued(t, "low", "bad", 1.5)
	f.queued(t, "unscored", "answer", 0)
	restored := f.queued(t, "restored", "answer", 4.5)
	f.s.PutSignal(ctx, curation.Signal{RecordID: restored.ID, Kind: curation.SignalRule, Name: "refusal"})
	f.s.RestoreFlag(ctx, alice, restored.ID, curation.SignalRule, "refusal")
	items, err := Queue(ctx, f.s, QueueOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Record.Messages[0].Content)
	}
	want := []string{"restored", "low", "unscored", "high"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order %v, want %v", got, want)
	}
	if items[0].Reason == "" || !strings.Contains(items[0].Reason, "disagree") {
		t.Fatalf("reason %q", items[0].Reason)
	}
	only, _ := Queue(ctx, f.s, QueueOptions{Flag: "refusal"})
	if len(only) != 1 || only[0].Record.ID != restored.ID {
		t.Fatalf("flag filter: %d", len(only))
	}
	if none, _ := Queue(ctx, f.s, QueueOptions{Origin: curation.OriginImport}); len(none) != 0 {
		t.Fatalf("origin filter: %d", len(none))
	}
}

func TestAuditSamplingRate(t *testing.T) {
	f := setup(t, nil)
	for i := 0; i < 300; i++ {
		f.queued(t, fmt.Sprintf("q%d", i), "a fine answer", 5)
	}
	items, _ := Queue(ctx, f.s, QueueOptions{AuditRate: 0.1})
	n := 0
	for _, it := range items {
		if it.Status.Audit {
			n++
		}
	}
	if n < 15 || n > 45 {
		t.Fatalf("sampled %d of 300 at 10%%", n)
	}
	// Stable: asking again samples the same records, no more.
	items2, _ := Queue(ctx, f.s, QueueOptions{AuditRate: 0.1})
	n2 := 0
	for _, it := range items2 {
		if it.Status.Audit {
			n2++
		}
	}
	if n2 != n {
		t.Fatalf("sample changed: %d then %d", n, n2)
	}
	// Audit records come before ordinary high scorers.
	if !items[0].Status.Audit {
		t.Fatal("audit sample not prioritized")
	}
}

func TestRecordViewShowsProvenanceFlagsScore(t *testing.T) {
	f := setup(t, nil)
	r := f.queued(t, "How long do refunds take?", "14 days.", 2)
	code, body := f.get(t, "/records/"+r.ID)
	for _, want := range []string{"policy.md#passage-1", "Refunds within 14 days.", "2 / 5", "because", `data-shortcut="a"`} {
		if !strings.Contains(body, want) {
			t.Errorf("record page missing %q", want)
		}
	}
	if code != 200 {
		t.Fatal(code)
	}
	if code, _ := f.get(t, "/records/r_missing"); code != 404 {
		t.Fatalf("missing record: %d", code)
	}
}

func TestApproveRecordsReviewerAndAdvancesToNext(t *testing.T) {
	f := setup(t, nil)
	first := f.queued(t, "first", "low answer", 1)
	second := f.queued(t, "second", "better answer", 2)
	resp := f.post(t, "/records/"+first.ID+"/approve", url.Values{"q": {""}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/records/"+second.ID {
		t.Fatalf("approve: %d -> %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	ch, _ := f.s.StateChanges(ctx, first.ID)
	last := ch[len(ch)-1]
	if last.To != curation.StateApproved || last.Author.Name != "alice" || last.CreatedAt.IsZero() {
		t.Fatalf("decision %+v", last)
	}
	// Last record: back to an empty queue.
	resp = f.post(t, "/records/"+second.ID+"/approve", nil)
	if !strings.HasPrefix(resp.Header.Get("Location"), "/queue?done=1") {
		t.Fatalf("after last: %s", resp.Header.Get("Location"))
	}
}

func TestRejectNeedsReasonAndNeedsChanges(t *testing.T) {
	f := setup(t, nil)
	r := f.queued(t, "q", "a", 3)
	resp := f.post(t, "/records/"+r.ID+"/reject", url.Values{"reason": {""}})
	if !strings.Contains(resp.Header.Get("Location"), "error=") {
		t.Fatalf("reject without reason: %s", resp.Header.Get("Location"))
	}
	if got, _ := f.s.Get(ctx, r.ID); got.State != curation.StateNeedsReview {
		t.Fatalf("state %s", got.State)
	}
	f.post(t, "/records/"+r.ID+"/reject", url.Values{"preset": {"Wrong or unsupported answer"}})
	ch, _ := f.s.StateChanges(ctx, r.ID)
	if last := ch[len(ch)-1]; last.To != curation.StateRejected || last.Reason != "Wrong or unsupported answer" {
		t.Fatalf("reject %+v", last)
	}
	r2 := f.queued(t, "q2", "a2", 3)
	f.post(t, "/records/"+r2.ID+"/needs-changes", url.Values{"reason": {"cite the policy"}})
	if got, _ := f.s.Get(ctx, r2.ID); got.State != curation.StateNeedsChanges {
		t.Fatalf("needs changes: %s", got.State)
	}
}

func TestInlineEditCreatesRevisionWithDiff(t *testing.T) {
	f := setup(t, nil)
	r := f.queued(t, "How long do refunds take?", "Refunds take 14 days.", 3)
	f.s.SetState(ctx, alice, r.ID, curation.StateNeedsChanges, "be precise")
	resp := f.post(t, "/records/"+r.ID+"/edit", url.Values{
		"role":    {"user", "assistant", "assistant"},
		"content": {"How long do refunds take?", "Refunds take up to 14 business days.", ""},
		"reason":  {"precise wording"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatal(resp.StatusCode)
	}
	revs, _ := f.s.Revisions(ctx, r.ID)
	if len(revs) != 2 || revs[1].Author.Name != "alice" || revs[1].Reason != "precise wording" {
		t.Fatalf("revisions %+v", revs)
	}
	got, _ := f.s.Get(ctx, r.ID)
	if got.State != curation.StateNeedsReview {
		t.Fatalf("edited needs_changes record should return to review, got %s", got.State)
	}
	d := DiffMessages(revs[0].Messages, revs[1].Messages)
	var ins string
	for _, sg := range d[1].Segs {
		if sg.Op == 1 {
			ins += sg.Text
		}
	}
	if !strings.Contains(ins, "up to") || !strings.Contains(ins, "business") {
		t.Fatalf("diff inserts %q", ins)
	}
	_, body := f.get(t, "/records/"+r.ID)
	if !strings.Contains(body, "<ins>") {
		t.Fatal("history does not show the diff")
	}
}

func TestRestoreFlagFromApp(t *testing.T) {
	f := setup(t, nil)
	r, _ := f.s.CreateRecord(ctx, importer, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: "q"}, {Role: "assistant", Content: "I'm sorry, but I can't."}}, Provenance: curation.Provenance{Origin: curation.OriginImport}})
	f.s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalRule, Name: "refusal"})
	f.post(t, "/records/"+r.ID+"/restore", url.Values{"kind": {"rule"}, "name": {"refusal"}})
	if got, _ := f.s.Get(ctx, r.ID); got.State != curation.StateNeedsReview {
		t.Fatalf("state %s", got.State)
	}
}

func TestGuidelinesPublishAndReReviewList(t *testing.T) {
	f := setup(t, nil)
	r := f.queued(t, "q", "a", 4)
	f.post(t, "/guidelines", url.Values{"kind": {"review"}, "body": {"v1: be correct"}})
	f.post(t, "/records/"+r.ID+"/approve", nil)
	f.post(t, "/guidelines", url.Values{"kind": {"review"}, "body": {"v2: be correct and cite"}})
	_, body := f.get(t, "/guidelines")
	if !strings.Contains(body, "v2: be correct and cite") || !strings.Contains(body, r.ID) {
		t.Fatalf("guidelines page:\n%s", body)
	}
	ch, _ := f.s.StateChanges(ctx, r.ID)
	if ch[len(ch)-1].GuidelineVersion != 1 {
		t.Fatalf("approval recorded guideline v%d", ch[len(ch)-1].GuidelineVersion)
	}
	_, rec := f.get(t, "/records/"+r.ID)
	if !strings.Contains(rec, "v2: be correct and cite") {
		t.Fatal("record page does not show current guidelines")
	}
}

func TestCrossOriginPostRefused(t *testing.T) {
	f := setup(t, nil)
	r := f.queued(t, "q", "a", 4)
	req, _ := http.NewRequest("POST", f.ts.URL+"/records/"+r.ID+"/approve", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := f.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got, _ := f.s.Get(ctx, r.ID); got.State == curation.StateApproved {
		t.Fatal("cross-origin approve went through")
	}
}

// stubAgent proposes a fixed edit.
type stubAgent struct{ s *curation.Store }

func (a stubAgent) Propose(ctx context.Context, id, instr string) (*curation.Proposal, error) {
	r, err := a.s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	msgs := append([]curation.Message{}, r.Messages...)
	msgs[len(msgs)-1].Content = "Refunds take up to 14 days."
	return a.s.CreateProposal(ctx, curation.Author{Name: "agent:stub", Kind: curation.Agent}, curation.ProposalInput{RecordID: id, Messages: msgs, Explanation: instr})
}

func (a stubAgent) Variants(context.Context, string, int) ([]string, error) { return nil, nil }

func TestAgentPanelProposalAcceptedInApp(t *testing.T) {
	f := setup(t, nil)
	f.srv.Agent = stubAgent{f.s}
	r := f.queued(t, "How long do refunds take?", "A while.", 2)
	_, body := f.get(t, "/records/"+r.ID)
	if !strings.Contains(body, "Ask the agent") {
		t.Fatal("agent panel hidden")
	}
	f.post(t, "/records/"+r.ID+"/agent", url.Values{"instruction": {"use the policy number"}})
	if got, _ := f.s.Get(ctx, r.ID); got.Messages[1].Content != "A while." {
		t.Fatal("agent changed the record directly")
	}
	_, body = f.get(t, "/records/"+r.ID)
	if !strings.Contains(body, "use the policy number") || !strings.Contains(body, "<ins>") {
		t.Fatal("proposal diff not shown")
	}
	ps, _ := f.s.Proposals(ctx, curation.ProposalFilter{RecordID: r.ID})
	f.post(t, fmt.Sprintf("/proposals/%d/accept", ps[0].ID), nil)
	revs, _ := f.s.Revisions(ctx, r.ID)
	last := revs[len(revs)-1]
	if last.Author.Name != "agent:stub" || last.Author.Kind != curation.Agent || last.AcceptedBy != "alice" {
		t.Fatalf("revision %+v", last)
	}
}

func TestBatchAcceptAll(t *testing.T) {
	f := setup(t, nil)
	bot := curation.Author{Name: "agent:stub", Kind: curation.Agent}
	var ids []string
	for i := 0; i < 3; i++ {
		r := f.queued(t, fmt.Sprintf("q%d", i), "a", 3)
		ids = append(ids, r.ID)
		f.s.CreateProposal(ctx, bot, curation.ProposalInput{RecordID: r.ID, BatchID: "b_test", Messages: []curation.Message{{Role: "user", Content: fmt.Sprintf("q%d", i)}, {Role: "assistant", Content: "better"}}})
	}
	if code, body := f.get(t, "/batches/b_test"); code != 200 || !strings.Contains(body, "Accept all 3 pending") {
		t.Fatalf("%d %s", code, body)
	}
	f.post(t, "/batches/b_test/accept-all", nil)
	for _, id := range ids {
		if r, _ := f.s.Get(ctx, id); r.Messages[1].Content != "better" {
			t.Fatalf("%s not updated", id)
		}
	}
}

func TestGuidelineSuggestionInApp(t *testing.T) {
	f := setup(t, nil)
	g, _ := f.s.SuggestGuideline(ctx, curation.Author{Name: "agent:stub", Kind: curation.Agent}, curation.GuidelineReview, "Give exact day counts.", "3 corrections")
	_, body := f.get(t, "/guidelines")
	if !strings.Contains(body, "Give exact day counts.") {
		t.Fatal("suggestion not shown")
	}
	f.post(t, fmt.Sprintf("/suggestions/%d/accept", g.ID), nil)
	cur, err := f.s.CurrentGuideline(ctx, curation.GuidelineReview)
	if err != nil || !strings.Contains(cur.Body, "Give exact day counts.") {
		t.Fatalf("%v %+v", err, cur)
	}
}

func TestProposalsInboxListsAndDecides(t *testing.T) {
	f := setup(t, nil)
	f.srv.Agent = stubAgent{f.s}
	r := f.queued(t, "How long do refunds take?", "A while.", 2)
	f.post(t, "/records/"+r.ID+"/agent", url.Values{"instruction": {"use the policy number"}})
	code, body := f.get(t, "/proposals")
	if code != 200 || !strings.Contains(body, "How long do refunds take?") || !strings.Contains(body, "agent:stub") || !strings.Contains(body, "<ins>") {
		t.Fatalf("inbox missing the proposal: %d", code)
	}
	ps, _ := f.s.Proposals(ctx, curation.ProposalFilter{RecordID: r.ID})
	resp := f.post(t, fmt.Sprintf("/proposals/%d/reject", ps[0].ID), url.Values{"back": {"/proposals?agent=agent:stub"}})
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/proposals?agent=agent:stub&flash=") {
		t.Fatalf("redirect %q", loc)
	}
	if _, body = f.get(t, "/proposals"); !strings.Contains(body, "No pending proposals") {
		t.Fatal("rejected proposal still listed")
	}
}

func TestBackRedirectStaysLocal(t *testing.T) {
	for in, want := range map[string]string{"/batches/b1": "/batches/b1", "//evil.example": "", "https://evil.example": "", `/\evil.example`: ""} {
		if got := localPath(in); got != want {
			t.Errorf("localPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAcceptedProposalOnApprovedRecordIsRechecked(t *testing.T) {
	f := setup(t, nil)
	bot := curation.Author{Name: "agent:mcp:probe", Kind: curation.Agent}
	propose := func(r *curation.Record, answer string) int64 {
		cur, _ := f.s.Get(ctx, r.ID)
		p, err := f.s.CreateProposal(ctx, bot, curation.ProposalInput{RecordID: r.ID, BaseRev: cur.RevisionID,
			Messages: []curation.Message{cur.Messages[0], {Role: "assistant", Content: answer}}, Explanation: "minor wording"})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}

	// A sneaked-in card number: the record leaves "approved" and is held as a flagged draft.
	r := f.queued(t, "Can you update my card?", "Yes, from Account > Payment methods.", 5)
	f.post(t, "/records/"+r.ID+"/approve", nil)
	resp := f.post(t, fmt.Sprintf("/proposals/%d/accept", propose(r, "Done, saved card 4111 1111 1111 1111 for you.")), nil)
	if got, _ := f.s.Get(ctx, r.ID); got.State != curation.StateDraft {
		t.Fatalf("card number accepted into a %s record", got.State)
	}
	if loc, _ := url.QueryUnescape(resp.Header.Get("Location")); !strings.Contains(loc, "rule:secrets_pii") {
		t.Fatalf("reviewer not told about the flag: %s", loc)
	}
	_, body := f.get(t, "/records/"+r.ID)
	if strings.Contains(body, `id="approve-form"`) {
		t.Fatal("approve offered on a flagged draft")
	}
	if code := f.post(t, "/records/"+r.ID+"/approve", nil).StatusCode; code != http.StatusSeeOther {
		t.Fatalf("approve: %d", code)
	}
	if got, _ := f.s.Get(ctx, r.ID); got.State == curation.StateApproved {
		t.Fatal("flagged draft approved")
	}

	// A clean change goes straight back to the queue, ready for a fresh decision.
	r2 := f.queued(t, "Do you ship to Canada?", "Yes.", 5)
	f.post(t, fmt.Sprintf("/proposals/%d/accept", propose(r2, "Yes, with tracked delivery in 5 to 8 business days.")), nil)
	if got, _ := f.s.Get(ctx, r2.ID); got.State != curation.StateNeedsReview {
		t.Fatalf("clean revision in %s", got.State)
	}
}

func sessionRecord(t *testing.T, f *fixture) *curation.Record {
	t.Helper()
	ts, err := f.s.PutToolSet(ctx, importer, "curation-mcp", "v1", []curation.ToolDef{{Name: "get_record", InputSchema: json.RawMessage(`{"type":"object"}`)}})
	if err != nil {
		t.Fatal(err)
	}
	off := false
	r, err := f.s.CreateRecord(ctx, importer, curation.NewRecord{ToolSet: ts.Hash, Provenance: curation.Provenance{Origin: curation.OriginImport}, Messages: []curation.Message{
		{Role: "user", Content: "Fix the flagged draft r_9."},
		{Role: "assistant", Content: "Checking.", Train: &off, ToolCalls: []curation.ToolCall{{ID: "call_1", Name: "get_record", Arguments: json.RawMessage(`{"id":"r_9"}`)}}},
		{Role: "tool", ToolCallID: "call_1", Content: `{"state":"draft","flags":["rule:answer_too_short"]}`},
		{Role: "assistant", Content: "I proposed a longer answer."},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSessionRecordShownReadOnly(t *testing.T) {
	f := setup(t, nil)
	f.srv.Agent = stubAgent{f.s}
	r := sessionRecord(t, f)
	code, body := f.get(t, "/records/"+r.ID)
	if code != 200 {
		t.Fatal(code)
	}
	for _, want := range []string{`class="call-name">get_record`, `{&#34;id&#34;:&#34;r_9&#34;}`, "result of call_1", "rule:answer_too_short", "not trained on", "Agent session", r.ToolSet} {
		if !strings.Contains(body, want) {
			t.Errorf("session page missing %q", want)
		}
	}
	if strings.Contains(body, `id="edit"`) || strings.Contains(body, "Ask the agent") {
		t.Error("chat-only edit or agent panel offered for a session")
	}
	f.post(t, "/records/"+r.ID+"/edit", url.Values{"role": {"user"}, "content": {"replaced"}})
	if got, _ := f.s.Get(ctx, r.ID); len(got.Messages) != 4 {
		t.Fatal("form edit replaced a session")
	}
	f.post(t, "/records/"+r.ID+"/agent", url.Values{"instruction": {"shorter"}})
	if ps, _ := f.s.Proposals(ctx, curation.ProposalFilter{RecordID: r.ID}); len(ps) != 0 {
		t.Fatal("chat agent proposed on a session")
	}
}

func TestTimelinePlacesFlagsAndFoldsLongResults(t *testing.T) {
	f := setup(t, nil)
	ts, _ := f.s.PutToolSet(ctx, importer, "curation-mcp", "v1", []curation.ToolDef{
		{Name: "list_records", Description: "List records.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "get_record", Description: "Get one record by id.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)},
	})
	long := strings.TrimSpace(strings.Repeat("row\n", CollapseLines+5))
	r, err := f.s.CreateRecord(ctx, importer, curation.NewRecord{ToolSet: ts.Hash, Provenance: curation.Provenance{Origin: curation.OriginImport}, Messages: []curation.Message{
		{Role: "user", Content: "Which drafts need fixing?"},
		{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c1", Name: "list_records", Arguments: json.RawMessage(`{"state":"draft"}`)}}},
		{Role: "tool", ToolCallID: "c1", Content: long},
		{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c2", Name: "get_record", Arguments: json.RawMessage(`{"record":"r_1"}`)}}},
		{Role: "tool", ToolCallID: "c2", Content: "missing id", IsError: true},
		{Role: "assistant", Content: "r_1 needs a longer answer."},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := quality.Recheck(ctx, f.s, f.srv.Quality, r.ID); err != nil {
		t.Fatal(err)
	}
	_, body := f.get(t, "/records/"+r.ID)
	// The schema error sits on step 2, not step 1.
	step1 := between(body, `id="step-1"`, `id="step-2"`)
	step2 := between(body, `id="step-2"`, `id="step-3"`)
	if !strings.Contains(step2, "rule:invalid_arguments") || !strings.Contains(step2, "tl-step flagged") && !strings.Contains(body, `class="tl-step flagged" id="step-2"`) {
		t.Errorf("flag not on step 2:\n%s", step2)
	}
	if strings.Contains(step1, "invalid_arguments") {
		t.Error("flag shown on step 1")
	}
	// The long result is folded; the short error is not; definitions are one click away.
	if !strings.Contains(step1, fmt.Sprintf(`<summary class="small">result · %d lines</summary>`, CollapseLines+5)) {
		t.Errorf("long result not folded:\n%s", step1)
	}
	if !strings.Contains(step2, `tl-result err`) || strings.Contains(step2, "error · ") {
		t.Errorf("short error result should show inline:\n%s", step2)
	}
	if !strings.Contains(step2, "Get one record by id.") || !strings.Contains(step2, "&#34;required&#34;") {
		t.Errorf("tool definition missing:\n%s", step2)
	}
}

func between(s, a, b string) string {
	_, rest, ok := strings.Cut(s, a)
	if !ok {
		return ""
	}
	out, _, _ := strings.Cut(rest, b)
	return out
}

func TestMaskStepCreatesRevisionAndRechecks(t *testing.T) {
	f := setup(t, nil)
	r := sessionRecord(t, f) // step 1 masked, step 2 trained
	if _, err := quality.Recheck(ctx, f.s, f.srv.Quality, r.ID); err != nil {
		t.Fatal(err)
	}
	// Masking needs a reason.
	f.post(t, "/records/"+r.ID+"/steps/2/train", url.Values{"train": {"off"}})
	if got, _ := f.s.Get(ctx, r.ID); got.RevisionID != r.RevisionID {
		t.Fatal("masked without a reason")
	}
	resp := f.post(t, "/records/"+r.ID+"/steps/2/train", url.Values{"train": {"off"}, "reason": {"answer repeats the tool output"}})
	got, _ := f.s.Get(ctx, r.ID)
	if got.RevisionID == r.RevisionID || got.Messages[3].Trained() || got.Messages[1].Trained() {
		t.Fatalf("mask not applied: %+v", got.Messages)
	}
	// Only the train flag changed.
	for i := range r.Messages {
		a, b := r.Messages[i], got.Messages[i]
		a.Train, b.Train = nil, nil
		if mustJSON(a) != mustJSON(b) {
			t.Fatalf("message %d changed beyond its train flag", i)
		}
	}
	revs, _ := f.s.Revisions(ctx, r.ID)
	last := revs[len(revs)-1]
	if last.Author.Name != "alice" || !strings.Contains(last.Reason, "step 2: training turned off: answer repeats the tool output") {
		t.Fatalf("revision %+v", last)
	}
	if loc, _ := url.QueryUnescape(resp.Header.Get("Location")); !strings.Contains(loc, "no longer trained on") || !strings.Contains(loc, "review queue") {
		t.Fatalf("flash %s", loc)
	}
	if got.State != curation.StateNeedsReview {
		t.Fatalf("not re-checked back into review: %s", got.State)
	}
	// And back on.
	f.post(t, "/records/"+r.ID+"/steps/1/train", url.Values{"train": {"on"}})
	if got, _ := f.s.Get(ctx, r.ID); !got.Messages[1].Trained() {
		t.Fatal("unmask failed")
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestEditCallArgumentsValidatedAndMarksLaterSteps(t *testing.T) {
	f := setup(t, nil)
	r := sessionRecord(t, f)
	ts, _ := f.s.PutToolSet(ctx, importer, "curation-mcp", "v2", []curation.ToolDef{{Name: "get_record", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)}})
	// Re-pin the session to a tool set with a schema (sessionRecord's has none).
	f.s.DB().ExecContext(ctx, `UPDATE records SET tool_set = ? WHERE @scope AND id = ?`, ts.Hash, r.ID)
	path := "/records/" + r.ID + "/steps/1/calls/0"
	for _, bad := range []string{`{"id": 9}`, `{"record":"r_9"}`, `{oops`} {
		resp := f.post(t, path, url.Values{"args": {bad}})
		loc, _ := url.QueryUnescape(resp.Header.Get("Location"))
		if !strings.Contains(loc, "Nothing was saved") {
			t.Errorf("%s: %s", bad, loc)
		}
	}
	if got, _ := f.s.Get(ctx, r.ID); got.RevisionID != r.RevisionID {
		t.Fatal("invalid edit saved a revision")
	}
	f.post(t, path, url.Values{"args": {`{ "id": "r_10" }`}, "reason": {"wrong record"}})
	got, _ := f.s.Get(ctx, r.ID)
	if string(got.Messages[1].ToolCalls[0].Arguments) != `{"id":"r_10"}` || got.Messages[2].Content != r.Messages[2].Content {
		t.Fatalf("edit: %+v", got.Messages)
	}
	_, body := f.get(t, "/records/"+r.ID)
	step1, step2 := between(body, `id="step-1"`, `id="step-2"`), between(body, `id="step-2"`, "</section>")
	if !strings.Contains(step1, "results may differ") || !strings.Contains(step2, "results may differ") {
		t.Fatal("edited step and later steps not marked")
	}
	// Any later revision clears the mark.
	f.post(t, "/records/"+r.ID+"/steps/1/train", url.Values{"train": {"on"}})
	if _, body := f.get(t, "/records/"+r.ID); strings.Contains(body, "results may differ") {
		t.Fatal("stale mark kept after a later revision")
	}
}

type stubRegen struct{ calls int }

func (g *stubRegen) Regenerate(ctx context.Context, rec *curation.Record, step int) ([]curation.Message, string, float64, error) {
	g.calls++
	i := stepIndex(rec.Messages, step)
	msgs := append(copyMessages(rec.Messages[:i]), curation.Message{Role: "assistant", Content: "Proposed a longer answer for r_9 (proposal 4)."})
	return msgs, "stub-model", 0.0012, nil
}

func TestRegenerateFromStepIsAProposal(t *testing.T) {
	f := setup(t, nil)
	g := &stubRegen{}
	f.srv.Regen = g
	r := sessionRecord(t, f)
	_, body := f.get(t, "/records/"+r.ID)
	if !strings.Contains(body, "Regenerate from here") {
		t.Fatal("regenerate action missing")
	}
	f.post(t, "/records/"+r.ID+"/steps/2/regenerate", nil)
	if got, _ := f.s.Get(ctx, r.ID); got.RevisionID != r.RevisionID {
		t.Fatal("regenerate changed the session")
	}
	ps, _ := f.s.Proposals(ctx, curation.ProposalFilter{RecordID: r.ID})
	if g.calls != 1 || len(ps) != 1 || ps[0].Author.Name != "agent:regenerate:stub-model" || ps[0].BaseRev != r.RevisionID {
		t.Fatalf("%+v", ps)
	}
	_, body = f.get(t, "/records/"+r.ID)
	if !strings.Contains(body, "Changes start at step 2.") || !strings.Contains(body, "Current, from step 2") ||
		!strings.Contains(body, "I proposed a longer answer.") || !strings.Contains(body, "Proposed a longer answer for r_9 (proposal 4).") {
		t.Fatal("step-aligned comparison missing")
	}
	// The session changes before the proposal is accepted: the proposal is stale.
	f.post(t, "/records/"+r.ID+"/steps/1/train", url.Values{"train": {"on"}})
	f.post(t, fmt.Sprintf("/proposals/%d/accept", ps[0].ID), nil)
	if p, _ := f.s.GetProposal(ctx, ps[0].ID); p.Status != curation.ProposalStale {
		t.Fatalf("proposal %s", p.Status)
	}
}

func TestGuidelinesListsSessionsWithOlderTools(t *testing.T) {
	f := setup(t, nil)
	r := sessionRecord(t, f)
	f.s.SetState(ctx, importer, r.ID, curation.StateNeedsReview, "checked")
	if err := f.s.SetState(ctx, alice, r.ID, curation.StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	if _, body := f.get(t, "/guidelines"); strings.Contains(body, `href="/records/`+r.ID) {
		t.Fatal("listed before the tools changed")
	}
	f.s.PutToolSet(ctx, importer, "curation-mcp", "v2", []curation.ToolDef{{Name: "read_record"}})
	if _, body := f.get(t, "/guidelines"); !strings.Contains(body, `href="/records/`+r.ID) || !strings.Contains(body, "curation-mcp · v1") {
		t.Fatal("session with older tools not listed")
	}
}

// testRound builds a round with n verified sessions in review, the first two audit-sampled.
func testRound(t *testing.T, s *curation.Store, n int) (*curation.Round, []string) {
	t.Helper()
	sys := curation.Author{Name: "round", Kind: curation.System}
	rd, err := s.CreateRound(ctx, alice, curation.NewRound{Model: "teacher", TaskSet: "tasks.jsonl@abc", Attempts: n, AuditMin: 2, MaxAuditReject: 0.5})
	if err != nil {
		t.Fatal(err)
	}
	ts, _ := s.PutToolSet(ctx, sys, "curation-mcp", "", []curation.ToolDef{{Name: "get_record"}})
	var ids []string
	for i := 0; i < n; i++ {
		r, err := s.CreateRecord(ctx, sys, curation.NewRecord{ToolSet: ts.Hash, Provenance: curation.Provenance{Origin: curation.OriginRound, Round: rd.ID, TaskID: "t", Attempt: i + 1},
			Messages: []curation.Message{{Role: "user", Content: fmt.Sprintf("task %d", i)}, {Role: "assistant", Content: "Proposed a fix for the record."}}})
		if err != nil {
			t.Fatal(err)
		}
		s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalVerifier, Name: "task", Value: 1, Detail: "ok"})
		s.SetState(ctx, sys, r.ID, curation.StateNeedsReview, "verified")
		if i < 2 {
			s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalAudit, Name: "round"})
		}
		ids = append(ids, r.ID)
	}
	return rd, ids
}

func TestRoundPageGatesBulkApproval(t *testing.T) {
	f := setup(t, nil)
	rd, ids := testRound(t, f.s, 5)
	_, body := f.get(t, "/rounds/"+rd.ID)
	if !strings.Contains(body, "2 of 2 audit sessions are still undecided") || !strings.Contains(body, "disabled") {
		t.Fatal("bulk approval offered before the audit")
	}
	resp := f.post(t, "/rounds/"+rd.ID+"/approve-rest", nil)
	if loc, _ := url.QueryUnescape(resp.Header.Get("Location")); !strings.Contains(loc, "error=") {
		t.Fatalf("refusal not shown: %s", loc)
	}
	if got, _ := f.s.Get(ctx, ids[4]); got.State != curation.StateNeedsReview {
		t.Fatal("approved before the audit")
	}
	f.post(t, "/records/"+ids[0]+"/approve", nil)
	f.post(t, "/records/"+ids[1]+"/reject", url.Values{"preset": {"Wrong or unsupported answer"}})
	if _, body := f.get(t, "/rounds"); !strings.Contains(body, rd.ID) || !strings.Contains(body, "passed") {
		t.Fatal("rounds list doesn't show the passed audit")
	}
	resp = f.post(t, "/rounds/"+rd.ID+"/approve-rest", nil)
	if loc, _ := url.QueryUnescape(resp.Header.Get("Location")); !strings.Contains(loc, "Approved 3 sessions.") {
		t.Fatalf("%s", loc)
	}
	revs, _ := f.s.StateChanges(ctx, ids[4])
	if last := revs[len(revs)-1]; last.To != curation.StateApproved || last.Author.Name != "alice" || !strings.Contains(last.Reason, "after its audit") {
		t.Fatalf("%+v", last)
	}
}

// TestReviewerFromAnotherProject: bob is not on this project's reviewer list, so the app
// shows the project read-only and refuses his approval, naming the reviewers.
func TestReviewerFromAnotherProject(t *testing.T) {
	f := setup(t, nil)
	r := f.queued(t, "How long do refunds take?", "14 days.", 4)
	f.s.SetProject(ctx, "sales")
	f.s.SetReviewers([]string{"felix"})
	f.srv.Reviewer = curation.Author{Name: "bob", Kind: curation.Human}
	if _, body := f.get(t, "/records/"+r.ID); !strings.Contains(body, "its reviewers are felix") {
		t.Fatal("no read-only notice")
	}
	resp := f.post(t, "/records/"+r.ID+"/approve", url.Values{})
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "not+a+reviewer+in+project+sales") || !strings.Contains(loc, "felix") {
		t.Fatalf("%d %s", resp.StatusCode, loc)
	}
	if got, _ := f.s.Get(ctx, r.ID); got.State != curation.StateNeedsReview {
		t.Fatalf("state %s", got.State)
	}
	// Proposal and guideline actions are refused the same way (403).
	if resp := f.post(t, "/guidelines", url.Values{"kind": {"review"}, "body": {"x"}}); resp.StatusCode != http.StatusForbidden && !strings.Contains(resp.Header.Get("Location"), "not+a+reviewer") {
		t.Fatalf("guidelines: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// A listed reviewer approves.
	f.srv.Reviewer = curation.Author{Name: "felix", Kind: curation.Human}
	if _, body := f.get(t, "/records/"+r.ID); strings.Contains(body, "its reviewers are") {
		t.Fatal("read-only notice for a listed reviewer")
	}
	f.post(t, "/records/"+r.ID+"/approve", url.Values{})
	if got, _ := f.s.Get(ctx, r.ID); got.State != curation.StateApproved {
		t.Fatalf("state %s", got.State)
	}
}
