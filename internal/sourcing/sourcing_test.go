package sourcing

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

var ctx = context.Background()

func setup(t *testing.T) (*curation.Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := curation.Open(filepath.Join(dir, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dir
}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestImportCSVReportsUnmappableRows(t *testing.T) {
	s, dir := setup(t)
	p := write(t, dir, "faq.csv", "question,answer,topic\nHow do I reset?,Click reset.,account\n,No question here,account\nWhat is the fee?,,billing\n")
	rep, err := ImportFile(ctx, s, p, Mapping{UserField: "question", AssistantField: "answer", CategoryField: "topic"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Created) != 2 {
		t.Fatalf("created %d, want 2 (one without an answer is kept for distillation)", len(rep.Created))
	}
	if len(rep.Errors) != 1 || rep.Errors[0].Line != 3 {
		t.Fatalf("errors %+v, want line 3", rep.Errors)
	}
	r, _ := s.Get(ctx, rep.Created[0])
	if r.State != curation.StateDraft || r.Category != "account" || r.Provenance.SourceRef != "faq.csv:2" || r.Provenance.Origin != curation.OriginImport {
		t.Fatalf("record %+v", r)
	}
}

func TestImportCSVUnknownColumn(t *testing.T) {
	s, dir := setup(t)
	p := write(t, dir, "x.csv", "q,a\nhi,there\n")
	if _, err := ImportFile(ctx, s, p, Mapping{UserField: "question"}); err == nil || !strings.Contains(err.Error(), `"question"`) {
		t.Fatalf("got %v", err)
	}
}

func TestImportJSONL(t *testing.T) {
	s, dir := setup(t)
	p := write(t, dir, "chat.jsonl", `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"}]}
not json
{"messages":[{"role":"robot","content":"x"}]}

{"messages":[{"role":"user","content":"bye"},{"role":"assistant","content":"later"}]}
`)
	rep, err := ImportFile(ctx, s, p, Mapping{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Created) != 2 || len(rep.Errors) != 2 || rep.Errors[0].Line != 2 || rep.Errors[1].Line != 3 {
		t.Fatalf("report %+v", rep)
	}
}

func TestImportTranscript(t *testing.T) {
	s, dir := setup(t)
	p := write(t, dir, "calls.txt", `User: My order is late.
Assistant: Sorry about that.
It should arrive Friday.
---
just some notes
User: hello
---
User: Can I change my address?
Assistant: Yes, in settings.
`)
	rep, err := ImportFile(ctx, s, p, Mapping{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Created) != 2 || len(rep.Errors) != 1 || rep.Errors[0].Line != 5 {
		t.Fatalf("report %+v", rep)
	}
	r, _ := s.Get(ctx, rep.Created[0])
	if r.Messages[1].Content != "Sorry about that.\nIt should arrive Friday." {
		t.Fatalf("continuation lost: %q", r.Messages[1].Content)
	}
}

func dryClient(limit float64) *llm.Client {
	return &llm.Client{Model: &llm.Fake{ModelName: "teacher-x", Respond: llm.DryRunResponder}, Pricing: llm.Pricing{InputPerM: 1, OutputPerM: 1}, Budget: &llm.Budget{LimitUSD: limit}}
}

func seedRecords(t *testing.T, s *curation.Store, n int) []string {
	var ids []string
	for i := 0; i < n; i++ {
		r, err := s.CreateRecord(ctx, curation.Author{Name: "alice", Kind: curation.Human}, curation.NewRecord{
			Messages: []curation.Message{{Role: "user", Content: "How do I export my data?"}, {Role: "assistant", Content: "Go to Settings > Export."}},
			Category: "account", Provenance: curation.Provenance{Origin: curation.OriginManual},
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	return ids
}

func TestExpandSeedsLinksSeedsAndPrompt(t *testing.T) {
	s, _ := setup(t)
	seeds := seedRecords(t, s, 4)
	g := &Generator{Store: s, Client: dryClient(0)}
	rep, err := g.ExpandSeeds(ctx, SeedOptions{SeedIDs: seeds, N: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Created) != 10 || rep.Skipped != 0 {
		t.Fatalf("report %+v", rep)
	}
	r, _ := s.Get(ctx, rep.Created[0])
	p := r.Provenance
	if p.Origin != curation.OriginSynthetic || p.Model != "teacher-x" || p.PromptVersion != "seed-expand@v1" || len(p.ParentIDs) != 3 || r.Category != "account" {
		t.Fatalf("provenance %+v", p)
	}
	for _, id := range p.ParentIDs {
		if !contains(seeds, id) {
			t.Fatalf("parent %s is not a seed", id)
		}
	}
}

func TestExpandSeedsStopsAtSpendLimit(t *testing.T) {
	s, _ := setup(t)
	seeds := seedRecords(t, s, 2)
	g := &Generator{Store: s, Client: dryClient(0.0035)}
	rep, err := g.ExpandSeeds(ctx, SeedOptions{SeedIDs: seeds, N: 200})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Stopped == "" || len(rep.Created) == 0 || len(rep.Created) >= 200 {
		t.Fatalf("report %+v", rep)
	}
	n, _ := s.List(ctx, curation.Filter{Origin: curation.OriginSynthetic})
	if len(n) != len(rep.Created) {
		t.Fatalf("store has %d synthetic records, report says %d", len(n), len(rep.Created))
	}
}

func TestBadModelRepliesAreSkipped(t *testing.T) {
	s, _ := setup(t)
	seeds := seedRecords(t, s, 1)
	g := &Generator{Store: s, Client: &llm.Client{Model: &llm.Fake{Respond: func(llm.Request) (string, error) { return "sorry, I can't", nil }}}}
	rep, err := g.ExpandSeeds(ctx, SeedOptions{SeedIDs: seeds, N: 3})
	if err != nil || rep.Skipped != 3 || len(rep.Created) != 0 {
		t.Fatalf("rep=%+v err=%v", rep, err)
	}
}

func TestDocumentGroundedRecordsKeepPassage(t *testing.T) {
	s, dir := setup(t)
	doc := write(t, dir, "refunds.md", "Refunds are issued within 14 days. Items must be unused.\n\nShipping costs are not refunded. Store credit never expires.")
	g := &Generator{Store: s, Client: dryClient(0)}
	rep, err := g.GenerateFromDocuments(ctx, DocOptions{Paths: []string{doc}, PerPassage: 2, ChunkChars: 60})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Created) != 4 {
		t.Fatalf("created %d, want 4", len(rep.Created))
	}
	r, _ := s.Get(ctx, rep.Created[0])
	if r.Provenance.Origin != curation.OriginDocument || r.Provenance.SourceRef != "refunds.md#passage-1" || !strings.Contains(r.Provenance.Passage, r.Messages[1].Content[:20]) {
		t.Fatalf("record %+v", r)
	}
}

func TestDistillFillsMissingAnswers(t *testing.T) {
	s, dir := setup(t)
	p := write(t, dir, "q.csv", "q,a\nWhat is the fee?,\nHow do I log in?,Use your email.\n")
	rep, err := ImportFile(ctx, s, p, Mapping{UserField: "q", AssistantField: "a"})
	if err != nil {
		t.Fatal(err)
	}
	g := &Generator{Store: s, Client: dryClient(0)}
	drep, err := g.Distill(ctx, DistillOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(drep.Created) != 1 || drep.Created[0] != rep.Created[0] {
		t.Fatalf("distilled %v", drep.Created)
	}
	revs, _ := s.Revisions(ctx, rep.Created[0])
	last := revs[len(revs)-1]
	if last.Author.Name != "teacher:teacher-x" || last.Messages[len(last.Messages)-1].Role != "assistant" || !strings.Contains(last.Reason, "model-generated") {
		t.Fatalf("revision %+v", last)
	}
}

func TestSplitPassages(t *testing.T) {
	got := SplitPassages("a\n\nb\n\n\n\nc", 3)
	if len(got) != 2 || got[0] != "a\n\nb" || got[1] != "c" {
		t.Fatalf("got %q", got)
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestImportFromAReader(t *testing.T) {
	s, _ := setup(t)
	// A byte-order mark, as Excel writes; a broken first field; an empty answer.
	const data = "\uFEFFquestion,answer\nHow?,So.\nx\"y,z\nWhy?,\nWhen?,Now.\n"
	m := Mapping{UserField: "question", AssistantField: "answer", RequireAnswer: true, Category: "faq"}
	if cols, err := Columns(strings.NewReader(data), "csv"); err != nil || strings.Join(cols, ",") != "question,answer" {
		t.Fatalf("columns %q %v", cols, err)
	}
	rows, err := Preview(strings.NewReader(data), "faq.csv", m, 3)
	if err != nil || len(rows) != 3 || rows[0].Problem != "" || rows[0].Category != "faq" || len(rows[0].Messages) != 2 || rows[1].Line != 3 || rows[1].Problem == "" ||
		rows[2].Line != 4 || !strings.Contains(rows[2].Problem, `"answer"`) {
		t.Fatalf("preview %+v %v", rows, err)
	}
	if recs, _ := s.List(ctx, curation.Filter{}); len(recs) != 0 {
		t.Fatal("a preview added records")
	}
	rep, err := Import(ctx, s, strings.NewReader(data), "faq.csv", m)
	if err != nil || len(rep.Created) != 2 || len(rep.Errors) != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
	r, _ := s.Get(ctx, rep.Created[1])
	if r.Provenance.SourceRef != "faq.csv:5" {
		t.Fatalf("source %q", r.Provenance.SourceRef)
	}
}

func TestPreviewSessions(t *testing.T) {
	tools, err := os.ReadFile(examples + "curation-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(examples + "openai-sessions.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := Preview(f, "log.jsonl", Mapping{Format: "openai-tools", Tools: tools}, 2)
	if err != nil || len(rows) != 2 || rows[0].Problem != "" || len(rows[0].Messages) < 3 {
		t.Fatalf("%+v %v", rows, err)
	}
	if _, err := Preview(strings.NewReader("{}"), "log.jsonl", Mapping{Format: "anthropic", Tools: []byte("not json")}, 2); err == nil {
		t.Fatal("bad tool definitions accepted")
	}
}
