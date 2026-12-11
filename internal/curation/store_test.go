package curation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var (
	ctx      = context.Background()
	reviewer = Author{Name: "alice", Kind: Human}
	bot      = Author{Name: "agent:test-model", Kind: Agent}
	tool     = Author{Name: "importer", Kind: System}
)

// openTemp opens an empty store on the backend this run tests: SQLite, or with
// CURATION_TEST_BACKEND=postgres a scoped handle in a fresh Postgres schema. TestMain runs
// the package a second time on Postgres when TEST_DATABASE_URL is set, so every test that
// uses openTemp runs on both.
func openTemp(t *testing.T) *Store {
	t.Helper()
	if os.Getenv("CURATION_TEST_BACKEND") == "postgres" {
		root, _ := OpenTestPostgres(t)
		h := root.For(Scope{Tenant: "ten_test", Project: "test"})
		h.SetReviewers([]string{reviewer.Name}) // in the module, an empty list allows no one
		return h
	}
	s, err := Open(filepath.Join(t.TempDir(), "curation.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// sqliteOnly skips a test of the SQLite file itself (reopening, backups) on the Postgres run.
func sqliteOnly(t *testing.T) {
	t.Helper()
	if os.Getenv("CURATION_TEST_BACKEND") == "postgres" {
		t.Skip("tests the SQLite file")
	}
}

func TestMain(m *testing.M) {
	code := m.Run()
	if os.Getenv("TEST_DATABASE_URL") == "" || os.Getenv("CURATION_TEST_BACKEND") != "" {
		os.Exit(code)
	}
	// The same tests again on Postgres, in a child process of this test binary.
	cmd := exec.Command(os.Args[0], os.Args[1:]...)
	cmd.Env = append(os.Environ(), "CURATION_TEST_BACKEND=postgres")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	fmt.Println("=== curation tests on postgres")
	if err := cmd.Run(); err != nil {
		fmt.Println("--- FAIL: curation tests on postgres:", err)
		code = 1
	}
	os.Exit(code)
}

func qa(q, a string) []Message {
	return []Message{{Role: "user", Content: q}, {Role: "assistant", Content: a}}
}

func newRec(t *testing.T, s *Store) *Record {
	t.Helper()
	r, err := s.CreateRecord(ctx, tool, NewRecord{Messages: qa("What is 2+2?", "4"), Provenance: Provenance{Origin: OriginImport, SourceRef: "x.jsonl:1"}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRoundTripTwoRevisions(t *testing.T) {
	s := openTemp(t)
	r := newRec(t, s)
	if r.State != StateDraft || r.Provenance.SourceRef != "x.jsonl:1" {
		t.Fatalf("unexpected record %+v", r)
	}
	r2, err := s.AddRevision(ctx, reviewer, r.ID, qa("What is 2+2?", "2+2 equals 4."), "clearer answer")
	if err != nil {
		t.Fatal(err)
	}
	if r2.Messages[1].Content != "2+2 equals 4." || r2.RevisionID == r.RevisionID {
		t.Fatalf("revision not applied: %+v", r2)
	}
	revs, err := s.Revisions(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 2 || revs[0].Messages[1].Content != "4" || revs[1].ParentID != revs[0].ID || revs[1].Author.Name != "alice" {
		t.Fatalf("history not kept: %+v", revs)
	}
	// Reopen: data survives and migrations are idempotent.
	if s.Dialect() != SQLite {
		return
	}
	path := s.Path()
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err := s2.Get(ctx, r.ID)
	if err != nil || got.Messages[1].Content != "2+2 equals 4." {
		t.Fatalf("reopen: %v %+v", err, got)
	}
}

func TestInvalidMessagesRejected(t *testing.T) {
	s := openTemp(t)
	for name, msgs := range map[string][]Message{
		"empty":        nil,
		"unknown role": {{Role: "bot", Content: "hi"}},
		"blank":        {{Role: "user", Content: "  "}},
	} {
		if _, err := s.CreateRecord(ctx, tool, NewRecord{Messages: msgs, Provenance: Provenance{Origin: OriginManual}}); !errors.Is(err, ErrInvalidMessages) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestStateChangesRecordAuthorAndGuidelines(t *testing.T) {
	s := openTemp(t)
	r := newRec(t, s)
	if _, err := s.AddGuideline(ctx, reviewer, GuidelineReview, "Answers must be correct."); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, tool, r.ID, StateNeedsReview, "passed filters"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, reviewer, r.ID, StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	ch, err := s.StateChanges(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := ch[len(ch)-1]
	if last.To != StateApproved || last.Author.Name != "alice" || last.GuidelineVersion != 1 || last.CreatedAt.IsZero() {
		t.Fatalf("approval not recorded: %+v", last)
	}
}

func TestRejectRequiresReason(t *testing.T) {
	s := openTemp(t)
	r := newRec(t, s)
	if err := s.SetState(ctx, reviewer, r.ID, StateRejected, " "); !errors.Is(err, ErrReasonRequired) {
		t.Fatalf("got %v", err)
	}
	if got, _ := s.Get(ctx, r.ID); got.State != StateDraft {
		t.Fatalf("state changed to %s", got.State)
	}
	if err := s.SetState(ctx, reviewer, r.ID, StateRejected, "wrong answer"); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyHumansDecide(t *testing.T) {
	s := openTemp(t)
	r := newRec(t, s)
	for _, to := range []State{StateApproved, StateRejected, StateNeedsChanges, StateNeedsReview} {
		if err := s.SetState(ctx, bot, r.ID, to, "x"); !errors.Is(err, ErrHumanOnly) {
			t.Errorf("agent -> %s: got %v", to, err)
		}
	}
	for _, to := range []State{StateApproved, StateRejected} {
		if err := s.SetState(ctx, tool, r.ID, to, "x"); !errors.Is(err, ErrHumanOnly) {
			t.Errorf("system -> %s: got %v", to, err)
		}
	}
	if _, err := s.AddRevision(ctx, bot, r.ID, qa("q", "a"), ""); !errors.Is(err, ErrHumanOnly) {
		t.Errorf("agent direct edit: got %v", err)
	}
	if got, _ := s.Get(ctx, r.ID); got.State != StateDraft {
		t.Fatalf("state changed to %s", got.State)
	}
}

func TestProposalLifecycle(t *testing.T) {
	s := openTemp(t)
	r := newRec(t, s)
	p, err := s.CreateProposal(ctx, bot, ProposalInput{RecordID: r.ID, Messages: qa("What is 2+2?", "Four."), Explanation: "spell out"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, r.ID); got.Messages[1].Content != "4" {
		t.Fatal("proposal changed the record before acceptance")
	}
	if _, err := s.AcceptProposal(ctx, bot, p.ID); !errors.Is(err, ErrHumanOnly) {
		t.Fatalf("agent accepted its own proposal: %v", err)
	}
	got, err := s.AcceptProposal(ctx, reviewer, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	revs, _ := s.Revisions(ctx, r.ID)
	last := revs[len(revs)-1]
	if got.Messages[1].Content != "Four." || last.Author != bot || last.AcceptedBy != "alice" {
		t.Fatalf("accepted revision wrong: %+v", last)
	}
	if _, err := s.AcceptProposal(ctx, reviewer, p.ID); !errors.Is(err, ErrNotPending) {
		t.Fatalf("double accept: %v", err)
	}
}

func TestStaleProposalCannotBeAccepted(t *testing.T) {
	s := openTemp(t)
	r := newRec(t, s)
	p, err := s.CreateProposal(ctx, bot, ProposalInput{RecordID: r.ID, Messages: qa("What is 2+2?", "Four.")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRevision(ctx, reviewer, r.ID, qa("What is 2+2?", "4 (four)"), "edit"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptProposal(ctx, reviewer, p.ID); !errors.Is(err, ErrStaleProposal) {
		t.Fatalf("got %v", err)
	}
	if got, _ := s.GetProposal(ctx, p.ID); got.Status != ProposalStale {
		t.Fatalf("status %s", got.Status)
	}
	if got, _ := s.Get(ctx, r.ID); got.Messages[1].Content != "4 (four)" {
		t.Fatal("stale proposal overwrote the reviewer's edit")
	}
}

func TestContaminatedCannotBeApproved(t *testing.T) {
	s := openTemp(t)
	r := newRec(t, s)
	if err := s.PutSignal(ctx, Signal{RecordID: r.ID, Kind: SignalContaminated, Name: "test-set"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, reviewer, r.ID, StateApproved, ""); !errors.Is(err, ErrContaminated) {
		t.Fatalf("got %v", err)
	}
	if err := s.RestoreFlag(ctx, reviewer, r.ID, SignalContaminated, "test-set"); !errors.Is(err, ErrContaminated) {
		t.Fatalf("restore contamination: %v", err)
	}
}

func TestApprovedUnderOlderGuidelines(t *testing.T) {
	s := openTemp(t)
	a, b := newRec(t, s), newRec(t, s)
	s.AddGuideline(ctx, reviewer, GuidelineReview, "v1")
	s.SetState(ctx, Author{Name: "quality", Kind: System}, a.ID, StateNeedsReview, "passed automatic checks")
	s.SetState(ctx, reviewer, a.ID, StateApproved, "")
	s.AddGuideline(ctx, reviewer, GuidelineReview, "v2")
	s.SetState(ctx, Author{Name: "quality", Kind: System}, b.ID, StateNeedsReview, "passed automatic checks")
	s.SetState(ctx, reviewer, b.ID, StateApproved, "")
	ids, err := s.ApprovedUnderOlderGuidelines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != a.ID {
		t.Fatalf("got %v, want [%s]", ids, a.ID)
	}
	if _, err := s.AddGuideline(ctx, bot, GuidelineReview, "v3"); !errors.Is(err, ErrHumanOnly) {
		t.Fatalf("agent published guidelines: %v", err)
	}
}

func TestBackupRestore(t *testing.T) {
	sqliteOnly(t)
	s := openTemp(t)
	r := newRec(t, s)
	newRec(t, s)
	s.AddRevision(ctx, reviewer, r.ID, qa("q", "a"), "")
	s.CreateProposal(ctx, bot, ProposalInput{RecordID: r.ID, Messages: qa("q", "b")})
	want, _ := s.Counts(ctx)
	dir := t.TempDir()
	bk, err := s.Backup(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "restored.db")
	if err := Restore(bk, dst); err != nil {
		t.Fatal(err)
	}
	if err := Restore(bk, dst); err == nil {
		t.Fatal("restore overwrote an existing store")
	}
	s2, err := Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, _ := s2.Counts(ctx)
	if got != want {
		t.Fatalf("restored counts %+v, want %+v", got, want)
	}
}

func TestApprovalNeedsCheckedUnflaggedRecord(t *testing.T) {
	s := openTemp(t)
	r := newRec(t, s)
	if err := s.SetState(ctx, reviewer, r.ID, StateApproved, ""); !errors.Is(err, ErrNotReviewable) {
		t.Fatalf("approved an unchecked draft: %v", err)
	}
	s.SetState(ctx, tool, r.ID, StateNeedsReview, "passed automatic checks")
	s.PutSignal(ctx, Signal{RecordID: r.ID, Kind: SignalRule, Name: "secrets_pii"})
	if err := s.SetState(ctx, reviewer, r.ID, StateApproved, ""); !errors.Is(err, ErrFlagged) {
		t.Fatalf("approved a flagged record: %v", err)
	}
	if err := s.RestoreFlag(ctx, reviewer, r.ID, SignalRule, "secrets_pii"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, reviewer, r.ID, StateApproved, ""); err != nil {
		t.Fatalf("approve after override: %v", err)
	}
}

func TestNewRevisionResetsApprovalAndChecks(t *testing.T) {
	s := openTemp(t)
	r := newRec(t, s)
	s.SetState(ctx, tool, r.ID, StateNeedsReview, "passed automatic checks")
	s.PutSignal(ctx, Signal{RecordID: r.ID, Kind: SignalScore, Name: "judge", Value: 5})
	s.PutSignal(ctx, Signal{RecordID: r.ID, Kind: SignalRule, Name: "refusal"})
	s.RestoreFlag(ctx, reviewer, r.ID, SignalRule, "refusal")
	if err := s.SetState(ctx, reviewer, r.ID, StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	p, err := s.CreateProposal(ctx, bot, ProposalInput{RecordID: r.ID, BaseRev: r.RevisionID, Messages: qa("What is 2+2?", "4. Card 4111 1111 1111 1111."), Explanation: "minor wording"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptProposal(ctx, reviewer, p.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, r.ID)
	if got.State != StateDraft {
		t.Fatalf("approved record changed content but stayed %s", got.State)
	}
	if sigs, _ := s.Signals(ctx, r.ID); len(sigs) != 0 {
		t.Fatalf("old check results kept for new text: %+v", sigs)
	}
	ch, _ := s.StateChanges(ctx, r.ID)
	if last := ch[len(ch)-1]; last.From != StateApproved || last.To != StateDraft || last.Author != RecheckAuthor {
		t.Fatalf("state change %+v", last)
	}
	// A human edit does the same.
	s.SetState(ctx, tool, r.ID, StateNeedsReview, "passed automatic checks")
	s.SetState(ctx, reviewer, r.ID, StateApproved, "")
	if _, err := s.AddRevision(ctx, reviewer, r.ID, qa("What is 2+2?", "Four."), "wording"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, r.ID); got.State != StateDraft {
		t.Fatalf("edited approved record stayed %s", got.State)
	}
}

func TestMigrationDemotesFlaggedApprovals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	flagged, clean := newRec(t, s), newRec(t, s)
	for _, r := range []*Record{flagged, clean} {
		// Approved directly, as the old rules allowed.
		s.db.ExecContext(ctx, `UPDATE records SET state = 'approved' WHERE @scope AND id = ?`, r.ID)
	}
	s.PutSignal(ctx, Signal{RecordID: flagged.ID, Kind: SignalRule, Name: "secrets_pii"})
	DowngradeForTest(t, s, 2)
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, _ := s.Get(ctx, flagged.ID); got.State != StateDraft {
		t.Fatalf("flagged approval kept: %s", got.State)
	}
	if pre, _ := filepath.Glob(path + ".pre-v*.db"); len(pre) != 1 {
		t.Fatalf("no pre-migration backup: %v", pre)
	}
	if got, _ := s.Get(ctx, clean.ID); got.State != StateApproved {
		t.Fatalf("clean approval changed: %s", got.State)
	}
	ch, _ := s.StateChanges(ctx, flagged.ID)
	if last := ch[len(ch)-1]; last.To != StateDraft || last.Author != RecheckAuthor || last.CreatedAt.IsZero() {
		t.Fatalf("no audit entry: %+v", last)
	}
}

func TestChatMessagesSerializeAsBefore(t *testing.T) {
	// The pre-session Message was {Role, Content}; chat records must hash identically.
	for _, m := range []Message{{Role: "user", Content: "How long do refunds take?"}, {Role: "assistant", Content: "14 days."}, {Role: "system", Content: ""}} {
		got, _ := json.Marshal(m)
		old, _ := json.Marshal(struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}{m.Role, m.Content})
		if string(got) != string(old) {
			t.Errorf("%s != %s", got, old)
		}
	}
}

func session(extra ...Message) []Message {
	base := []Message{
		{Role: "user", Content: "fix r_1"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "get_record", Arguments: json.RawMessage(`{"id":"r_1"}`)}}},
		{Role: "tool", ToolCallID: "c1", Content: `{"state":"draft"}`},
	}
	return append(base, extra...)
}

func TestValidateSessions(t *testing.T) {
	off := false
	ok := [][]Message{
		session(Message{Role: "assistant", Content: "Done."}),
		session(), // an unanswered final step is a quality flag, not a shape error
		{{Role: "user", Content: "q"}, {Role: "assistant", Content: "thinking", Train: &off, ToolCalls: []ToolCall{{ID: "a", Name: "x", Arguments: json.RawMessage(`{}`)}, {ID: "b", Name: "y", Arguments: json.RawMessage(`{"k":1}`)}}},
			{Role: "tool", ToolCallID: "b", Content: "2"}, {Role: "tool", ToolCallID: "a", Content: ""}},
	}
	for i, msgs := range ok {
		if err := ValidateMessages(msgs); err != nil {
			t.Errorf("valid session %d refused: %v", i, err)
		}
	}
	bad := map[string][]Message{
		"result without call":     {{Role: "user", Content: "q"}, {Role: "tool", ToolCallID: "zz", Content: "x"}},
		"result for unknown call": session(Message{Role: "tool", ToolCallID: "c9", Content: "x"}),
		"second result":           session(Message{Role: "tool", ToolCallID: "c1", Content: "again"}),
		"tool without id":         {{Role: "user", Content: "q"}, {Role: "tool", Content: "x"}},
		"user makes call":         {{Role: "user", Content: "q", ToolCalls: []ToolCall{{ID: "a", Name: "x", Arguments: json.RawMessage(`{}`)}}}},
		"call without name":       {{Role: "user", Content: "q"}, {Role: "assistant", ToolCalls: []ToolCall{{ID: "a", Arguments: json.RawMessage(`{}`)}}}},
		"call without id":         {{Role: "user", Content: "q"}, {Role: "assistant", ToolCalls: []ToolCall{{Name: "x", Arguments: json.RawMessage(`{}`)}}}},
		"duplicate call id":       session(Message{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "x", Arguments: json.RawMessage(`{}`)}}}),
		"arguments not object":    {{Role: "user", Content: "q"}, {Role: "assistant", ToolCalls: []ToolCall{{ID: "a", Name: "x", Arguments: json.RawMessage(`[1]`)}}}},
		"arguments missing":       {{Role: "user", Content: "q"}, {Role: "assistant", ToolCalls: []ToolCall{{ID: "a", Name: "x"}}}},
		"empty assistant":         {{Role: "user", Content: "q"}, {Role: "assistant", Content: " "}},
		"train on user":           {{Role: "user", Content: "q", Train: &off}},
		"tool id on assistant":    {{Role: "user", Content: "q"}, {Role: "assistant", Content: "a", ToolCallID: "c1"}},
	}
	for name, msgs := range bad {
		err := ValidateMessages(msgs)
		if !errors.Is(err, ErrInvalidMessages) || !strings.Contains(err.Error(), "message ") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestToolSetsPinnedByContent(t *testing.T) {
	s := openTemp(t)
	a := []ToolDef{
		{Name: "get_record", Description: "Get a record.", InputSchema: json.RawMessage(`{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`)},
		{Name: "list_records", Description: "List records.", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
	// Same tools, different order and schema key order and whitespace.
	b := []ToolDef{a[1], {Name: "get_record", Description: "Get a record.", InputSchema: json.RawMessage(`{ "properties": {"id": {"type": "string"}}, "required": ["id"], "type": "object" }`)}}
	ta, err := s.PutToolSet(ctx, tool, "curation-mcp", "v1", a)
	if err != nil {
		t.Fatal(err)
	}
	tb, _ := s.PutToolSet(ctx, tool, "curation-mcp", "v1-again", b)
	if ta.Hash != tb.Hash || tb.Label != "v1" || len(tb.Tools) != 2 || tb.Tools[0].Name != "get_record" {
		t.Fatalf("same tools, different sets: %+v %+v", ta, tb)
	}
	changed := append([]ToolDef{}, a...)
	changed[0].Description = "Get one record by id."
	tc, _ := s.PutToolSet(ctx, tool, "curation-mcp", "v2", changed)
	if tc.Hash == ta.Hash {
		t.Fatal("changed description kept the hash")
	}
	sets, _ := s.ToolSetsForHarness(ctx, "curation-mcp")
	if len(sets) != 2 || sets[0].Hash != tc.Hash {
		t.Fatalf("harness sets %+v", sets)
	}
	r, err := s.CreateRecord(ctx, tool, NewRecord{Messages: session(Message{Role: "assistant", Content: "done"}), ToolSet: ta.Hash, Provenance: Provenance{Origin: OriginImport}})
	if err != nil || r.ToolSet != ta.Hash {
		t.Fatalf("session record %+v %v", r, err)
	}
	if _, err := s.CreateRecord(ctx, tool, NewRecord{Messages: session(), ToolSet: "ts_missing", Provenance: Provenance{Origin: OriginImport}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown tool set accepted: %v", err)
	}
	for name, bad := range map[string][]ToolDef{"no name": {{InputSchema: json.RawMessage(`{}`)}}, "dup": {a[0], a[0]}, "bad schema": {{Name: "x", InputSchema: json.RawMessage(`[1]`)}}} {
		if _, err := s.PutToolSet(ctx, tool, "h", "", bad); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestUpgradeFromV3KeepsRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	s, _ := Open(path)
	r := newRec(t, s)
	before, _ := s.Get(ctx, r.ID)
	DowngradeForTest(t, s, 3)
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	after, err := s.Get(ctx, r.ID)
	if err != nil || after.ToolSet != "" || mustJSON(after.Messages) != mustJSON(before.Messages) || after.RevisionID != before.RevisionID {
		t.Fatalf("record changed by upgrade: %+v %v", after, err)
	}
}

func TestDocumentedSessionExampleIsValid(t *testing.T) {
	doc, err := os.ReadFile("../../docs/curation.md")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(doc), "<!-- session-example -->\n```json\n")
	if !ok {
		t.Fatal("session example not found in docs/curation.md")
	}
	block, _, _ = strings.Cut(block, "```")
	var msgs []Message
	if err := json.Unmarshal([]byte(block), &msgs); err != nil {
		t.Fatalf("doc example is not valid JSON: %v", err)
	}
	if err := ValidateMessages(msgs); err != nil || !IsSession(msgs) || msgs[1].Trained() || !msgs[5].Trained() {
		t.Fatalf("doc example: %v", err)
	}
}

func TestListFiltersByOriginAndCategory(t *testing.T) {
	s := openTemp(t)
	mk := func(o Origin, cat string) *Record {
		r, err := s.CreateRecord(ctx, tool, NewRecord{Messages: qa("q", "a"), Category: cat, Provenance: Provenance{Origin: o}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	imp := mk(OriginImport, "returns")
	mk(OriginImport, "billing")
	gen := mk(OriginSynthetic, "returns")
	got, err := s.List(ctx, Filter{Origin: OriginImport, Category: "returns"})
	if err != nil || len(got) != 1 || got[0].ID != imp.ID {
		t.Fatalf("import+returns: %v %v", got, err)
	}
	got, err = s.List(ctx, Filter{Origin: OriginSynthetic, IDs: []string{gen.ID, imp.ID}, Limit: 5})
	if err != nil || len(got) != 1 || got[0].ID != gen.ID {
		t.Fatalf("generated by ids: %v %v", got, err)
	}
}

func TestAgentEditForPersonKeepsBoth(t *testing.T) {
	s := openTemp(t)
	s.SetReviewers([]string{reviewer.Name, "usr_8"})
	r := newRec(t, s)
	agent := Author{Name: "usr_7", Kind: Agent, Via: "acc_tune", Display: "Mei"}
	p, err := s.CreateProposal(ctx, agent, ProposalInput{RecordID: r.ID, Messages: qa("What is 2+2?", "Four.")})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetProposal(ctx, p.ID)
	if got.Author != agent || got.Author.Label() != "Mei via acc_tune" {
		t.Fatalf("proposal author %+v (%s)", got.Author, got.Author.Label())
	}
	if _, err := s.AcceptProposal(ctx, reviewer, p.ID); err != nil {
		t.Fatal(err)
	}
	revs, _ := s.Revisions(ctx, r.ID)
	last := revs[len(revs)-1]
	if last.Author != agent || last.AcceptedBy != reviewer.Name {
		t.Fatalf("revision author %+v accepted by %q", last.Author, last.AcceptedBy)
	}
	if err := s.SetState(ctx, Author{Name: "usr_8", Kind: Human, Display: "Ana"}, r.ID, StateNeedsReview, "checked"); err != nil {
		t.Fatal(err)
	}
	chs, _ := s.StateChanges(ctx, r.ID)
	if c := chs[len(chs)-1]; c.Author.Display != "Ana" || c.Author.Via != "" {
		t.Fatalf("state change author %+v", c.Author)
	}
}

func TestUndoAgentDraftAndSuggestion(t *testing.T) {
	s := openTemp(t)
	r, _ := s.CreateRecord(ctx, bot, NewRecord{Messages: qa("q", "a"), Provenance: Provenance{Origin: OriginVariant}})
	if err := s.DeleteUntouchedDraft(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("still there: %v", err)
	}
	r2, _ := s.CreateRecord(ctx, bot, NewRecord{Messages: qa("q", "a"), Provenance: Provenance{Origin: OriginVariant}})
	if _, err := s.AddRevision(ctx, reviewer, r2.ID, qa("q", "better"), "fix"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUntouchedDraft(ctx, r2.ID); !errors.Is(err, ErrDependedOn) {
		t.Fatalf("worked-on draft: %v", err)
	}
	g, _ := s.SuggestGuideline(ctx, bot, GuidelineReview, "be brief", "")
	if err := s.WithdrawSuggestion(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.WithdrawSuggestion(ctx, g.ID); !errors.Is(err, ErrDependedOn) {
		t.Fatalf("second withdraw: %v", err)
	}
}
