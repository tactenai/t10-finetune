package quality

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

var (
	ctx      = context.Background()
	reviewer = curation.Author{Name: "alice", Kind: curation.Human}
	importer = curation.Author{Name: "importer", Kind: curation.System}
)

func open(t *testing.T) *curation.Store {
	t.Helper()
	s, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func add(t *testing.T, s *curation.Store, q, a string) *curation.Record {
	t.Helper()
	msgs := []curation.Message{{Role: "user", Content: q}}
	if a != "" {
		msgs = append(msgs, curation.Message{Role: "assistant", Content: a})
	}
	r, err := s.CreateRecord(ctx, importer, curation.NewRecord{Messages: msgs, Category: "returns", Provenance: curation.Provenance{Origin: curation.OriginImport}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func defaults() Config { c := Config{}; c.Defaults(); return c }

func TestDedupWhitespaceAndCasing(t *testing.T) {
	s := open(t)
	a := add(t, s, "How do I return an item?", "Start a return from Orders within 30 days.")
	b := add(t, s, "  how do I RETURN an item ", "start a return from orders, within 30 days")
	c := add(t, s, "What payment methods do you accept?", "Cards and PayPal.")
	n, err := Dedup(ctx, s, defaults().NearDupThreshold)
	if err != nil || n != 1 {
		t.Fatalf("marked %d err %v", n, err)
	}
	gotB, _ := s.Get(ctx, b.ID)
	gotA, _ := s.Get(ctx, a.ID)
	gotC, _ := s.Get(ctx, c.ID)
	if gotB.DuplicateOf != a.ID || gotA.DuplicateOf != "" || gotC.DuplicateOf != "" {
		t.Fatalf("a=%q b=%q c=%q", gotA.DuplicateOf, gotB.DuplicateOf, gotC.DuplicateOf)
	}
	// Marked, not deleted.
	if all, _ := s.List(ctx, curation.Filter{}); len(all) != 3 {
		t.Fatalf("records deleted: %d left", len(all))
	}
}

func TestDedupMinorWording(t *testing.T) {
	s := open(t)
	a := add(t, s, "Can I return an item I bought 20 days ago if it is unused?",
		"Yes. Returns are accepted within 30 days of delivery if the item is unused and in its original packaging. Start the return from Orders.")
	b := add(t, s, "Can I return an item that I bought 20 days ago if it is unused?",
		"Yes. Returns are accepted within 30 days of delivery if the item is unused and in its original packaging. Start your return from Orders.")
	n, err := Dedup(ctx, s, 0.6)
	if err != nil || n != 1 {
		t.Fatalf("marked %d err %v (similarity %.2f)", n, err, Similarity(MinHash(Text(a.Messages)), MinHash(Text(b.Messages))))
	}
	if got, _ := s.Get(ctx, b.ID); got.DuplicateOf != a.ID {
		t.Fatalf("b not marked: %q", got.DuplicateOf)
	}
}

func TestDedupPrefersApprovedRepresentative(t *testing.T) {
	s := open(t)
	draft := add(t, s, "How long do refunds take?", "Within 14 days.")
	approved := add(t, s, "How long do refunds take?", "Within 14 days.")
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, approved.ID, curation.StateNeedsReview, "passed automatic checks")
	if err := s.SetState(ctx, reviewer, approved.ID, curation.StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	Dedup(ctx, s, 0.8)
	if got, _ := s.Get(ctx, draft.ID); got.DuplicateOf != approved.ID {
		t.Fatalf("draft should point at the approved record, got %q", got.DuplicateOf)
	}
}

func TestRuleFilters(t *testing.T) {
	rules := defaults().Rules
	rules.MinAnswerChars, rules.MaxAnswerChars, rules.Scripts = 10, 200, []string{"latin"}
	cases := map[string][]curation.Message{
		"missing_answer":        {{Role: "user", Content: "Hello there?"}},
		"refusal":               {{Role: "user", Content: "Reset my password"}, {Role: "assistant", Content: "I'm sorry, but I can't help with that request."}},
		"answer_too_short":      {{Role: "user", Content: "Fee?"}, {Role: "assistant", Content: "$5."}},
		"answer_too_long":       {{Role: "user", Content: "Explain"}, {Role: "assistant", Content: strings.Repeat("word ", 60)}},
		"template_tokens":       {{Role: "user", Content: "Hi {{name}}"}, {Role: "assistant", Content: "Hello, how can I help you today?"}},
		"unbalanced_code_fence": {{Role: "user", Content: "Code?"}, {Role: "assistant", Content: "Here it is: ```go\nfmt.Println(1)"}},
		"language":              {{Role: "user", Content: "Как вернуть товар?"}, {Role: "assistant", Content: "Оформите возврат в разделе Заказы."}},
		"secrets_pii":           {{Role: "user", Content: "my key is sk-proj-abcdefghijklmnopqrstuvwx1234"}, {Role: "assistant", Content: "Please never share your API key."}},
	}
	for want, msgs := range cases {
		fs, err := CheckRules(&curation.Record{Messages: msgs}, rules)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range fs {
			if f.Rule == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: not flagged, got %+v", want, fs)
		}
	}
	good := []curation.Message{{Role: "user", Content: "How long do refunds take?"}, {Role: "assistant", Content: "Refunds are issued within 14 days."}}
	if fs, _ := CheckRules(&curation.Record{Messages: good}, rules); len(fs) != 0 {
		t.Errorf("clean record flagged: %+v", fs)
	}
}

func TestRuleFlagExcludesAndRestoreReentersQueue(t *testing.T) {
	s := open(t)
	r := add(t, s, "Reset my password", "I'm sorry, but I can't help with that request.")
	ok := add(t, s, "How long do refunds take?", "Refunds are issued within 14 days.")
	if n, err := ApplyRules(ctx, s, defaults().Rules); err != nil || n != 1 {
		t.Fatalf("flagged %d err %v", n, err)
	}
	if _, _, err := Promote(ctx, s); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, r.ID); got.State != curation.StateDraft {
		t.Fatalf("flagged record entered review: %s", got.State)
	}
	if got, _ := s.Get(ctx, ok.ID); got.State != curation.StateNeedsReview {
		t.Fatalf("clean record not promoted: %s", got.State)
	}
	if err := Restore(ctx, s, reviewer, r.ID, curation.SignalRule, "refusal"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, r.ID); got.State != curation.StateNeedsReview {
		t.Fatalf("restored record not back in queue: %s", got.State)
	}
	// Re-running the rules keeps the reviewer's override.
	ApplyRules(ctx, s, defaults().Rules)
	Promote(ctx, s)
	if got, _ := s.Get(ctx, r.ID); got.State != curation.StateNeedsReview {
		t.Fatalf("override lost on re-run: %s", got.State)
	}
}

func TestDecontamination(t *testing.T) {
	s := open(t)
	dir := t.TempDir()
	eval := filepath.Join(dir, "test-set.jsonl")
	os.WriteFile(eval, []byte(`{"id":"t1","messages":[{"role":"user","content":"Can I return a gift without a receipt if it was bought last month?"},{"role":"assistant","content":"x"}]}`+"\n"), 0o644)
	leak := add(t, s, "Can I return a gift without a receipt if it was bought last month", "Yes, for store credit.")
	clean := add(t, s, "Do you ship to Canada?", "Yes, within 7 days.")
	n, err := Decontaminate(ctx, s, []string{eval}, 0.8)
	if err != nil || n != 1 {
		t.Fatalf("flagged %d err %v", n, err)
	}
	sigs, _ := s.Signals(ctx, leak.ID)
	if len(sigs) != 1 || sigs[0].Name != "test-set" || !strings.Contains(sigs[0].Detail, "t1") {
		t.Fatalf("signals %+v", sigs)
	}
	if err := s.SetState(ctx, reviewer, leak.ID, curation.StateApproved, ""); !errors.Is(err, curation.ErrContaminated) {
		t.Fatalf("contaminated record approved: %v", err)
	}
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, clean.ID, curation.StateNeedsReview, "passed automatic checks")
	if err := s.SetState(ctx, reviewer, clean.ID, curation.StateApproved, ""); err != nil {
		t.Fatal(err)
	}
}

func dryJudge() *llm.Client {
	return &llm.Client{Model: &llm.Fake{ModelName: "judge-x", Respond: llm.DryRunResponder}, Pricing: llm.Pricing{InputPerM: 1, OutputPerM: 1}, Budget: &llm.Budget{}}
}

func TestJudgeStoresScoreModelAndRubricAndNeverApproves(t *testing.T) {
	s := open(t)
	short := add(t, s, "Fee?", "Five dollars.")
	long := add(t, s, "How long do refunds take?", "Refunds are issued to the original payment method within 14 days of us receiving the return.")
	flagged := add(t, s, "Hi", "I'm sorry, but I can't help with that.")
	ApplyRules(ctx, s, defaults().Rules)
	s.AddGuideline(ctx, reviewer, curation.GuidelineRubric, "Score 1-5 for correctness.")
	rep, err := Judge(ctx, s, dryJudge(), false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Scored != 2 || rep.Skipped != 1 {
		t.Fatalf("report %+v", rep)
	}
	stS, _ := Status(ctx, s, short)
	stL, _ := Status(ctx, s, long)
	if !stS.HasScore || stS.Score >= 3 || stL.Score < 3 || stS.Rationale == "" || stS.RubricVersion != 1 {
		t.Fatalf("short=%+v long=%+v", stS, stL)
	}
	sigs, _ := s.Signals(ctx, short.ID)
	if !strings.Contains(sigs[0].Detail, `"model":"judge-x"`) || !strings.Contains(sigs[0].Detail, "judge@v1") {
		t.Fatalf("detail %s", sigs[0].Detail)
	}
	if st, _ := Status(ctx, s, flagged); st.HasScore {
		t.Fatal("excluded record was scored")
	}
	// Re-run skips records scored under the same rubric.
	if rep2, _ := Judge(ctx, s, dryJudge(), false); rep2.Scored != 0 {
		t.Fatalf("rescored %d", rep2.Scored)
	}
	Promote(ctx, s)
	for _, id := range []string{short.ID, long.ID, flagged.ID} {
		if r, _ := s.Get(ctx, id); r.State == curation.StateApproved {
			t.Fatalf("automatic checks approved %s", id)
		}
	}
	if r, _ := s.Get(ctx, long.ID); r.State != curation.StateNeedsReview {
		t.Fatalf("top-scoring record not waiting for a human: %s", r.State)
	}
}

func TestReportCoverageAndCounts(t *testing.T) {
	s := open(t)
	a := add(t, s, "q1 refunds", "a1 is a long enough answer")
	add(t, s, "q2 refunds", "a2 is a long enough answer")
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, a.ID, curation.StateNeedsReview, "passed automatic checks")
	s.SetState(ctx, reviewer, a.ID, curation.StateApproved, "")
	cfg := defaults()
	cfg.Coverage = map[string]int{"returns": 5, "shipping": 2}
	rep, err := BuildReport(ctx, s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 2 || rep.ByState["approved"] != 1 || rep.ByOrigin["import"] != 2 {
		t.Fatalf("report %+v", rep)
	}
	var returns, shipping CoverageEntry
	for _, c := range rep.Coverage {
		switch c.Category {
		case "returns":
			returns = c
		case "shipping":
			shipping = c
		}
	}
	if returns.Approved != 1 || !returns.Below || shipping.Total != 0 || !shipping.Below {
		t.Fatalf("coverage %+v", rep.Coverage)
	}
	var b strings.Builder
	rep.Print(&b)
	if !strings.Contains(b.String(), "below target") {
		t.Fatal("printed report does not highlight gaps")
	}
}

func TestRefusalPatterns(t *testing.T) {
	cfg := defaults()
	refusals := []string{
		"Sorry, I can't help with that.",
		"Unfortunately, I'm unable to do that for you.",
		"Apologies, but I cannot process this request.",
		"I'm not able to help with account changes.",
		"Thanks for asking. I can't assist with that.",
		"That's not something I can look into.",
		"I'm sorry, but I can't share that.",
	}
	answers := []string{
		"Sorry about that. First check around your door; if it hasn't arrived in 48 hours we'll open a claim.",
		"Sorry for the mix-up. Start a return and choose 'Wrong item received'.",
		"A jacket that has been worn can't be returned, but you can report a defect.",
		"Gift cards can't be returned or exchanged for cash.",
		"Orders can't be changed once placed. Place a second order for the extra item.",
		"Unfortunately the sale has ended, but the item is back in stock next week.",
	}
	check := func(text string) bool {
		r := &curation.Record{Messages: []curation.Message{{Role: "user", Content: "q?"}, {Role: "assistant", Content: text}}}
		fs, err := CheckRules(r, cfg.Rules)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fs {
			if f.Rule == "refusal" {
				return true
			}
		}
		return false
	}
	for _, s := range refusals {
		if !check(s) {
			t.Errorf("refusal not caught: %q", s)
		}
	}
	for _, s := range answers {
		if check(s) {
			t.Errorf("normal answer flagged as refusal: %q", s)
		}
	}
}

func TestRecheckQueuesCleanAndHoldsFlagged(t *testing.T) {
	s := open(t)
	dir := t.TempDir()
	eval := filepath.Join(dir, "test-set.jsonl")
	os.WriteFile(eval, []byte(`{"id":"t1","messages":[{"role":"user","content":"Is store credit ever going to expire?"},{"role":"assistant","content":"No."}]}`+"\n"), 0o644)
	cfg := defaults()
	cfg.EvalSets = []string{eval}

	clean := add(t, s, "Do you ship to Canada?", "Yes, tracked delivery in 5 to 8 business days.")
	card := add(t, s, "Can you update my card?", "Done: 4111 1111 1111 1111, exp 08/29.")
	leak := add(t, s, "Is store credit ever going to expire?", "No, store credit never expires.")
	for _, c := range []struct {
		r    *curation.Record
		want curation.State
		flag string
	}{{clean, curation.StateNeedsReview, ""}, {card, curation.StateDraft, "rule:secrets_pii"}, {leak, curation.StateDraft, "contaminated:test-set"}} {
		st, err := Recheck(ctx, s, cfg, c.r.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := s.Get(ctx, c.r.ID)
		if got.State != c.want || (c.flag != "" && !slices.Contains(st.Flags, c.flag)) {
			t.Errorf("%q: state %s flags %v, want %s %s", c.r.Messages[0].Content, got.State, st.Flags, c.want, c.flag)
		}
	}
}

func TestSecretsInToolTrafficFlagged(t *testing.T) {
	cfg := defaults()
	for where, msgs := range map[string][]curation.Message{
		"tool result": {
			{Role: "user", Content: "What's in the env?"},
			{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c1", Name: "read_env", Arguments: json.RawMessage(`{}`)}}},
			{Role: "tool", ToolCallID: "c1", Content: "AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE"},
			{Role: "assistant", Content: "I found the environment settings."},
		},
		"tool arguments": {
			{Role: "user", Content: "Log in to the API."},
			{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c1", Name: "login", Arguments: json.RawMessage(`{"api_key":"sk-ant-abcdefghijklmnopqrstuvwxyz0123"}`)}}},
			{Role: "tool", ToolCallID: "c1", Content: "ok"},
			{Role: "assistant", Content: "Logged in."},
		},
	} {
		fs, err := CheckRules(&curation.Record{Messages: msgs}, cfg.Rules)
		if err != nil {
			t.Fatal(err)
		}
		flagged := false
		for _, f := range fs {
			flagged = flagged || f.Rule == "secrets_pii"
		}
		if !flagged {
			t.Errorf("secret in %s not flagged: %+v", where, fs)
		}
	}
}
