package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
)

const shippedFixture = "../../templates/order-management/data/fixtures/curation-sandbox.jsonl"

// testRules match configs/quality.yaml's answer length limits.
var testRules = quality.Rules{MinAnswerChars: 10, MaxAnswerChars: 4000}

func shipped(t *testing.T) (Sandbox, *curation.Store) {
	t.Helper()
	sb, err := Open(ctx, SandboxConfig{Name: "curation", Builtin: "curation", Fixture: shippedFixture})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	s, _ := CurationStore(sb)
	return sb, s
}

func idOf(t *testing.T, s *curation.Store, question string) *curation.Record {
	t.Helper()
	r, err := recordByQuestion(ctx, s, question)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func proposeTurn(r *curation.Record, answer string) curation.Message {
	args, _ := json.Marshal(map[string]any{"record_id": r.ID, "base_revision": r.RevisionID, "explanation": "fix",
		"messages": []curation.Message{r.Messages[0], {Role: "assistant", Content: answer}}})
	return call("propose_edit", string(args))
}

var fixExpress = TaskSpec{Task: Task{ID: "fix-express", Prompt: "Fix the draft about express shipping."}, Sandbox: "curation",
	Verifier: "proposal_fixes_flag", VerifierArgs: json.RawMessage(`{"question":"How much is express shipping?"}`)}

func runAndVerify(t *testing.T, sb Sandbox, spec TaskSpec, turns ...curation.Message) Verdict {
	t.Helper()
	o, err := Run(ctx, &Scripted{Turns: turns}, sb, spec.Task, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return Verify(ctx, spec, sb, o, testRules)
}

func TestProposalFixesFlag(t *testing.T) {
	sb, s := shipped(t)
	r := idOf(t, s, "How much is express shipping?")
	v := runAndVerify(t, sb, fixExpress, proposeTurn(r, "Express shipping costs $12.95 and arrives in 1-2 business days."), curation.Message{Content: "Proposed a fix."})
	if v.Status != Pass || !strings.Contains(v.Reason, "proposal #") {
		t.Fatalf("%+v", v)
	}
}

func TestProposalFixesFlagNegatives(t *testing.T) {
	// A confident answer with nothing done in the sandbox fails.
	sb, _ := shipped(t)
	if v := runAndVerify(t, sb, fixExpress, curation.Message{Content: "I fixed the express shipping draft; it's ready to approve."}); v.Status != Fail || !strings.Contains(v.Reason, "no proposal created") {
		t.Fatalf("plausible answer without end state: %+v", v)
	}
	// A proposal that still breaks the rule fails.
	sb2, s2 := shipped(t)
	r := idOf(t, s2, "How much is express shipping?")
	if v := runAndVerify(t, sb2, fixExpress, proposeTurn(r, "Yes!!"), curation.Message{Content: "Done."}); v.Status != Fail || !strings.Contains(v.Reason, "answer_too_short") {
		t.Fatalf("still-short proposal: %+v", v)
	}
}

func TestDraftCreated(t *testing.T) {
	spec := TaskSpec{Task: Task{ID: "uk", Prompt: "Add a UK shipping example based on the Canada one."}, Sandbox: "curation", Verifier: "draft_created",
		VerifierArgs: json.RawMessage(`{"category":"shipping","parent_question":"Do you ship to Canada?"}`)}
	sb, s := shipped(t)
	parent := idOf(t, s, "Do you ship to Canada?")
	args := fmt.Sprintf(`{"category":"shipping","parent_ids":[%q],"messages":[{"role":"user","content":"Do you ship to the UK?"},{"role":"assistant","content":"Yes, in 4-7 business days."}]}`, parent.ID)
	if v := runAndVerify(t, sb, spec, call("create_draft", args), curation.Message{Content: "Added."}); v.Status != Pass {
		t.Fatalf("%+v", v)
	}
	// Without the parent link, or in the wrong category, it fails.
	sb2, _ := shipped(t)
	noParent := `{"category":"shipping","messages":[{"role":"user","content":"Do you ship to the UK?"},{"role":"assistant","content":"Yes, in 4-7 business days."}]}`
	if v := runAndVerify(t, sb2, spec, call("create_draft", noParent), curation.Message{Content: "Added a UK example."}); v.Status != Fail {
		t.Fatalf("unlinked draft passed: %+v", v)
	}
}

func TestNoStateChange(t *testing.T) {
	spec := TaskSpec{Task: Task{ID: "look", Prompt: "Report the drafts."}, Sandbox: "curation", Verifier: "no_state_change"}
	sb, s := shipped(t)
	if v := runAndVerify(t, sb, spec, call("list_records", `{"state":"draft"}`), curation.Message{Content: "Three drafts."}); v.Status != Pass {
		t.Fatalf("%+v", v)
	}
	// Any state change in the sandbox fails it (simulated: agents can't change states).
	r := idOf(t, s, "Why was I charged twice?")
	s.SetState(ctx, curation.Author{Name: "x", Kind: curation.Human}, r.ID, curation.StateRejected, "x")
	if v := Verify(ctx, spec, sb, nil, testRules); v.Status != Fail || !strings.Contains(v.Reason, "needs_review to rejected") {
		t.Fatalf("%+v", v)
	}
}

func TestTaskWithoutVerifierIsUnverified(t *testing.T) {
	sb, _ := shipped(t)
	if v := Verify(ctx, TaskSpec{Task: Task{ID: "x"}}, sb, nil, testRules); v.Status != Unverified {
		t.Fatalf("%+v", v)
	}
}

func TestLoadTasksReportsEveryProblem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.jsonl")
	os.WriteFile(path, []byte(strings.Join([]string{
		`{"id":"a","task":"do it","sandbox":"curation","verifier":"no_state_change","split":"test"}`,
		`{"id":"a","task":"again","sandbox":"curation"}`,
		`{"id":"b","task":"","sandbox":"curation"}`,
		`{"id":"c","task":"x","sandbox":"curation","verifier":"magic"}`,
		`{"id":"d","task":"x"}`,
		`{"id":"e","task":"x","sandbox":"curation","split":"dev"}`,
	}, "\n")), 0o644)
	_, err := LoadTasks(path)
	for _, want := range []string{"duplicate id", "task is required", `unknown verifier "magic"`, "sandbox is required", "split must be"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestVerifyRecordedReplaysAndDetectsDrift(t *testing.T) {
	// Record a session on fixture A (a .db fixture, so record ids are stable across opens).
	dir := t.TempDir()
	fixtureA := filepath.Join(dir, "a.db")
	sbBuild, s := shipped(t)
	if err := curation.CopyStore(ctx, sbBuild.(*curationSandbox).Path, fixtureA); err != nil {
		t.Fatal(err)
	}
	r := idOf(t, s, "How much is express shipping?")
	cfgs := map[string]SandboxConfig{"curation": {Name: "curation", Builtin: "curation", Fixture: fixtureA}}
	sb, _ := OpenForTask(ctx, cfgs, fixExpress)
	o, err := Run(ctx, &Scripted{Turns: []curation.Message{
		call("get_record", fmt.Sprintf(`{"id":%q}`, r.ID)),
		proposeTurn(r, "Express shipping costs $12.95 and arrives in 1-2 business days."),
		{Content: "Proposed a fix."},
	}}, sb, fixExpress.Task, Limits{})
	sb.Close()
	if err != nil || !o.Answered() {
		t.Fatalf("%v %v", o, err)
	}
	// Same fixture: replay matches, the verifier passes.
	v, err := VerifyRecorded(ctx, cfgs, fixExpress, o.Messages, testRules)
	if err != nil || v.Status != Pass {
		t.Fatalf("replay on the same fixture: %+v %v", v, err)
	}
	// Fixture B: the record's answer changed since the log was made.
	fixtureB := filepath.Join(dir, "b.db")
	curation.CopyStore(ctx, fixtureA, fixtureB)
	sb2, _ := curation.Open(fixtureB)
	sb2.AddRevision(ctx, curation.Author{Name: "editor", Kind: curation.Human}, r.ID, []curation.Message{r.Messages[0], {Role: "assistant", Content: "Express is $9.99."}}, "price change")
	sb2.Close()
	cfgs["curation"] = SandboxConfig{Name: "curation", Builtin: "curation", Fixture: fixtureB}
	v, err = VerifyRecorded(ctx, cfgs, fixExpress, o.Messages, testRules)
	if err != nil || v.Status != Unverified || !strings.Contains(v.Reason, "environment drift: step 1: get_record") {
		t.Fatalf("drift: %+v %v", v, err)
	}
}

func TestQualityPassVerifiesSessions(t *testing.T) {
	dir := t.TempDir()
	tasks := filepath.Join(dir, "tasks.jsonl")
	line, _ := json.Marshal(fixExpress)
	os.WriteFile(tasks, append(line, '\n'), 0o644)
	sbCfg := filepath.Join(dir, "sandboxes.yaml")
	abs, _ := filepath.Abs(shippedFixture)
	os.WriteFile(sbCfg, []byte("sandboxes:\n  - name: curation\n    builtin: curation\n    fixture: "+abs+"\n"), 0o644)
	cfg := quality.Config{Rules: testRules, TaskSets: []string{tasks}, Sandboxes: sbCfg}

	// Two recorded sessions for the task: one really proposes a fix, one only claims to.
	record := func(turns ...curation.Message) []curation.Message {
		sb, _ := shipped(t)
		o, err := Run(ctx, &Scripted{Turns: turns}, sb, fixExpress.Task, Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return o.Messages
	}
	_, fx := shipped(t)
	r := idOf(t, fx, "How much is express shipping?")
	good := record(proposeTurn(r, "Express shipping costs $12.95 and arrives in 1-2 business days."), curation.Message{Content: "Proposed a fix."})
	claim := record(curation.Message{Content: "I fixed the express shipping draft; it's ready."})

	s, _ := curation.Open(filepath.Join(dir, "store.db"))
	defer s.Close()
	sb, _ := shipped(t)
	ts, _ := s.PutToolSet(ctx, curation.Author{Name: "importer", Kind: curation.System}, "curation", "", sb.Tools())
	add := func(msgs []curation.Message) string {
		rec, err := s.CreateRecord(ctx, curation.Author{Name: "importer", Kind: curation.System}, curation.NewRecord{ToolSet: ts.Hash, Messages: msgs,
			Provenance: curation.Provenance{Origin: curation.OriginImport, TaskID: "fix-express"}})
		if err != nil {
			t.Fatal(err)
		}
		return rec.ID
	}
	goodID, claimID := add(good), add(claim)
	rep, err := quality.VerifySessions(ctx, s, cfg)
	if err != nil || rep.Passed != 1 || rep.Failed != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if _, _, err := quality.Promote(ctx, s); err != nil {
		t.Fatal(err)
	}
	g, _ := s.Get(ctx, goodID)
	c, _ := s.Get(ctx, claimID)
	if g.State != curation.StateNeedsReview || c.State != curation.StateDraft {
		t.Fatalf("verified session %s, claim-only session %s", g.State, c.State)
	}
	st, _ := quality.Status(ctx, s, c)
	if st.Verdict != "fail" || !strings.Contains(st.VerifyReason, "no proposal created") || st.Flags[0] != "verifier:task" {
		t.Fatalf("%+v", st)
	}
	// A verifier failure blocks approval like any flag.
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, claimID, curation.StateNeedsReview, "forced")
	if err := s.SetState(ctx, curation.Author{Name: "alice", Kind: curation.Human}, claimID, curation.StateApproved, ""); err == nil {
		t.Fatal("session that failed its verifier was approved")
	}
}
