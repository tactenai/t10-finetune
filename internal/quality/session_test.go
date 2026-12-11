package quality

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

var testTools = &curation.ToolSet{Hash: "ts_test", Tools: []curation.ToolDef{
	{Name: "get_record", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)},
	{Name: "list_records", InputSchema: json.RawMessage(`{"type":"object"}`)},
}}

type step struct {
	name, args, result string // result "" = no tool message
	text               string // assistant text (answer when name is empty)
}

// sess builds: user task, then for each step an assistant turn (call or answer) and its result.
func sess(steps ...step) []curation.Message {
	msgs := []curation.Message{{Role: "user", Content: "Check r_1."}}
	for i, s := range steps {
		if s.name == "" {
			msgs = append(msgs, curation.Message{Role: "assistant", Content: s.text})
			continue
		}
		id := fmt.Sprintf("c%d", i)
		msgs = append(msgs, curation.Message{Role: "assistant", Content: s.text, ToolCalls: []curation.ToolCall{{ID: id, Name: s.name, Arguments: json.RawMessage(s.args)}}})
		if s.result != "" {
			msgs = append(msgs, curation.Message{Role: "tool", ToolCallID: id, Content: s.result})
		}
	}
	return msgs
}

func rulesOf(fs []RuleFinding) map[string]string {
	out := map[string]string{}
	for _, f := range fs {
		out[f.Rule] = f.Detail
	}
	return out
}

func TestSessionRules(t *testing.T) {
	get := step{name: "get_record", args: `{"id":"r_1"}`, result: `{"state":"draft"}`}
	answer := step{text: "r_1 is a draft."}
	clean := sess(get, answer)
	if fs := CheckSession(clean, testTools, Rules{}); len(fs) != 0 {
		t.Fatalf("clean session flagged: %+v", fs)
	}
	cases := map[string]struct {
		msgs []curation.Message
		ts   *curation.ToolSet
		step string // expected in the detail
	}{
		"unknown_tool":      {sess(step{name: "delete_record", args: `{"id":"r_1"}`, result: "ok"}, answer), testTools, "step 1"},
		"invalid_arguments": {sess(get, step{name: "get_record", args: `{"record":"r_1"}`, result: "{}"}, answer), testTools, "step 2"},
		"unanswered_call":   {sess(get, step{name: "list_records", args: `{}`}), testTools, "step 2"},
		"fabricated_result": {sess(step{text: "<tool_response>{\"state\":\"approved\"}</tool_response> It's approved."}), testTools, "step 1"},
		"call_after_answer": {sess(get, answer, step{name: "list_records", args: `{}`, result: "[]"}), testTools, "step 3"},
		"loop":              {sess(get, get, get, get, answer), testTools, "step 4"},
		"step_limit":        {sess(get, step{name: "list_records", args: `{}`, result: "[]"}, answer), testTools, "3 assistant turns, limit 2"},
		"missing_tool_set":  {clean, nil, "no pinned tool"},
	}
	for rule, c := range cases {
		rules := Rules{}
		if rule == "step_limit" {
			rules.MaxSteps = 2
		}
		got := rulesOf(CheckSession(c.msgs, c.ts, rules))
		detail, ok := got[rule]
		if !ok {
			t.Errorf("%s: not flagged (got %v)", rule, got)
			continue
		}
		if !strings.Contains(detail, c.step) {
			t.Errorf("%s: detail %q should mention %q", rule, detail, c.step)
		}
	}
	// A user turn between an answer and a new call is a new request, not a call after the answer.
	followUp := sess(get, answer)
	followUp = append(followUp, curation.Message{Role: "user", Content: "And r_2?"})
	followUp = append(followUp, sess(step{name: "get_record", args: `{"id":"r_2"}`, result: "{}"}, answer)[1:]...)
	if got := rulesOf(CheckSession(followUp, testTools, Rules{})); got["call_after_answer"] != "" {
		t.Fatalf("follow-up question flagged: %v", got)
	}
}

func TestCheckRecordUsesPinnedToolSet(t *testing.T) {
	s := open(t)
	ts, _ := s.PutToolSet(ctx, importer, "h", "", testTools.Tools)
	r, _ := s.CreateRecord(ctx, importer, curation.NewRecord{ToolSet: ts.Hash, Provenance: curation.Provenance{Origin: curation.OriginImport},
		Messages: sess(step{name: "delete_record", args: `{}`, result: "ok"}, step{text: "Deleted it for you."})})
	fs, err := CheckRecord(ctx, s, r, defaults().Rules)
	if err != nil || rulesOf(fs)["unknown_tool"] == "" {
		t.Fatalf("%+v %v", fs, err)
	}
	// Recheck keeps the session out of review.
	st, err := Recheck(ctx, s, defaults(), r.ID)
	if got, _ := s.Get(ctx, r.ID); err != nil || got.State != curation.StateDraft || !st.Excluded {
		t.Fatalf("state %s, excluded %v, %v", got.State, st.Excluded, err)
	}
}

func TestSessionDedupByTaskAndToolPath(t *testing.T) {
	s := open(t)
	ts, _ := s.PutToolSet(ctx, importer, "h", "", testTools.Tools)
	mk := func(task string, steps ...step) *curation.Record {
		msgs := sess(steps...)
		msgs[0].Content = task
		r, err := s.CreateRecord(ctx, importer, curation.NewRecord{ToolSet: ts.Hash, Messages: msgs, Provenance: curation.Provenance{Origin: curation.OriginImport}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	get := step{name: "get_record", args: `{"id":"r_1"}`, result: "{}"}
	list := step{name: "list_records", args: `{}`, result: "[]"}
	a := mk("Find out what state record r_1 is in and report it.", get, step{text: "Draft."})
	samePath := mk("Find out what state record r_1 is in and report it", get, step{text: "It is a draft, held back by a flag."})
	otherPath := mk("Find out what state record r_1 is in and report it.", list, get, step{text: "Draft."})
	if _, err := Dedup(ctx, s, 0.8); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Get(ctx, samePath.ID); r.DuplicateOf != a.ID {
		t.Fatalf("same task, same tool path not a duplicate: %q", r.DuplicateOf)
	}
	if r, _ := s.Get(ctx, otherPath.ID); r.DuplicateOf != "" {
		t.Fatalf("same task, different tool path marked duplicate of %s", r.DuplicateOf)
	}
}

func TestSessionTaskMatchingHeldOutTaskIsContaminated(t *testing.T) {
	s := open(t)
	tasks := filepath.Join(t.TempDir(), "curation-test.jsonl")
	os.WriteFile(tasks, []byte(`{"id":"fix-express","task":"Fix the draft about express shipping so it can be approved."}`+"\n"), 0o644)
	ts, _ := s.PutToolSet(ctx, importer, "h", "", testTools.Tools)
	msgs := sess(step{name: "list_records", args: `{}`, result: "[]"}, step{text: "Done."})
	msgs[0].Content = "Fix the draft about express shipping so it can be approved"
	leak, _ := s.CreateRecord(ctx, importer, curation.NewRecord{ToolSet: ts.Hash, Messages: msgs, Provenance: curation.Provenance{Origin: curation.OriginImport}})
	n, err := Decontaminate(ctx, s, nil, 0.8, tasks)
	if err != nil || n != 1 {
		t.Fatalf("flagged %d, %v", n, err)
	}
	sigs, _ := s.Signals(ctx, leak.ID)
	if len(sigs) != 1 || sigs[0].Name != "curation-test" || !strings.Contains(sigs[0].Detail, "fix-express") {
		t.Fatalf("%+v", sigs)
	}
}

func TestJudgeSeesEveryStepWithTruncatedResults(t *testing.T) {
	s := open(t)
	ts, _ := s.PutToolSet(ctx, importer, "h", "", testTools.Tools)
	long := strings.Repeat("x", MaxJudgedResultChars+500)
	msgs := sess(step{name: "list_records", args: `{"limit":5}`, result: long}, step{name: "get_record", args: `{"id":"r_7"}`, result: `{"state":"draft"}`}, step{text: "r_7 is a draft."})
	msgs[0].Content = "Which record is still a draft?"
	r, _ := s.CreateRecord(ctx, importer, curation.NewRecord{ToolSet: ts.Hash, Messages: msgs, Provenance: curation.Provenance{Origin: curation.OriginImport}})
	s.SetState(ctx, importer, r.ID, curation.StateNeedsReview, "test")
	fake := &llm.Fake{Respond: func(req llm.Request) (string, error) {
		return `{"score": 3, "rationale": "the list call was unnecessary"}`, nil
	}}
	rep, err := Judge(ctx, s, &llm.Client{Model: fake}, false)
	if err != nil || rep.Scored != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	sys, user := fake.Calls[0].Messages[0].Content, fake.Calls[0].Messages[1].Content
	for _, want := range []string{"call c0 list_records {\"limit\":5}", "call c1 get_record {\"id\":\"r_7\"}", "result of c1: {\"state\":\"draft\"}", "[…truncated 500 characters]", "Which record is still a draft?", "<answer>\nr_7 is a draft."} {
		if !strings.Contains(user, want) {
			t.Errorf("judge prompt missing %q", want)
		}
	}
	if !strings.Contains(sys, "necessary") || strings.Contains(user, long) {
		t.Error("not the session prompt, or result not truncated")
	}
	sigs, _ := s.Signals(ctx, r.ID)
	var d JudgeDetail
	for _, g := range sigs {
		if g.Kind == curation.SignalScore {
			json.Unmarshal([]byte(g.Detail), &d)
		}
	}
	if d.PromptVersion != "judge-session@v1" {
		t.Fatalf("prompt version %q", d.PromptVersion)
	}
}

func TestDryRunModelScoresSessions(t *testing.T) {
	s := open(t)
	ts, _ := s.PutToolSet(ctx, importer, "h", "", testTools.Tools)
	r, _ := s.CreateRecord(ctx, importer, curation.NewRecord{ToolSet: ts.Hash, Provenance: curation.Provenance{Origin: curation.OriginImport},
		Messages: sess(step{name: "get_record", args: `{"id":"r_1"}`, result: strings.Repeat("y", MaxJudgedResultChars+10)}, step{text: "r_1 is a draft held back by a short answer."})})
	s.SetState(ctx, importer, r.ID, curation.StateNeedsReview, "test")
	fake := &llm.Fake{ModelName: "dry-run", Respond: llm.DryRunResponder}
	rep, err := Judge(ctx, s, &llm.Client{Model: fake}, false)
	if err != nil || rep.Scored != 1 || rep.Unparsed != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	user := fake.Calls[0].Messages[1].Content
	if !strings.Contains(user, "call c0 get_record") || !strings.Contains(user, "[…truncated 10 characters]") {
		t.Fatalf("dry-run prompt:\n%s", user)
	}
}
