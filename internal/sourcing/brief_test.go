package sourcing

import (
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

func TestFromBriefSpreadsTopics(t *testing.T) {
	s, _ := setup(t)
	g := &Generator{Store: s, Client: dryClient(0)}
	ex, err := ParseExamples("User: Where is my order?\nAssistant: Let me check.\nIt ships Friday.\n---\nuser: Hi\nassistant: Hello!")
	if err != nil || len(ex) != 2 || ex[0].Messages[1].Content != "Let me check.\nIt ships Friday." {
		t.Fatalf("examples %+v %v", ex, err)
	}
	rep, err := g.FromBrief(ctx, BriefOptions{Brief: "An order-tracking assistant", Topics: []string{"late", "address", "refund"}, Examples: ex, N: 10, Category: "orders"})
	if err != nil || len(rep.Created) != 10 || rep.Skipped != 0 {
		t.Fatalf("rep=%+v err=%v", rep, err)
	}
	per := map[string]int{}
	for _, id := range rep.Created {
		r, _ := s.Get(ctx, id)
		p := r.Provenance
		if p.Origin != curation.OriginSynthetic || p.PromptVersion != "brief-expand@v1" || r.Category != "orders" || r.State != curation.StateDraft {
			t.Fatalf("record %+v", r)
		}
		per[p.SourceRef]++
	}
	if per["brief: late"] != 4 || per["brief: address"] != 3 || per["brief: refund"] != 3 {
		t.Fatalf("spread %v", per)
	}
	// Examples guide the prompt only: no records come from them.
	all, _ := s.List(ctx, curation.Filter{})
	if len(all) != 10 {
		t.Fatalf("%d records", len(all))
	}
}

func TestFromBriefWithoutTopics(t *testing.T) {
	s, _ := setup(t)
	g := &Generator{Store: s, Client: dryClient(0)}
	rep, err := g.FromBrief(ctx, BriefOptions{Brief: "A returns assistant", N: 2})
	if err != nil || len(rep.Created) != 2 {
		t.Fatalf("rep=%+v err=%v", rep, err)
	}
	r, _ := s.Get(ctx, rep.Created[0])
	if r.Provenance.SourceRef != "brief" {
		t.Fatalf("ref %q", r.Provenance.SourceRef)
	}
	if _, err := g.FromBrief(ctx, BriefOptions{Brief: "  ", N: 1}); err == nil {
		t.Fatal("an empty brief was accepted")
	}
}

func TestFromBriefSkipsUnusableReplies(t *testing.T) {
	s, _ := setup(t)
	n := 0
	g := &Generator{Store: s, Client: &llm.Client{Model: &llm.Fake{Respond: func(r llm.Request) (string, error) {
		n++
		if n == 2 {
			return "sorry, I can't", nil
		}
		return llm.DryRunResponder(r)
	}}}}
	rep, err := g.FromBrief(ctx, BriefOptions{Brief: "A returns assistant", N: 3})
	if err != nil || rep.Skipped != 1 || len(rep.Created) != 2 {
		t.Fatalf("rep=%+v err=%v", rep, err)
	}
}

func TestParseExamplesNamesTheLine(t *testing.T) {
	for in, want := range map[string]string{
		"Assistant: Hello":                           "line 1: an Assistant: turn",
		"User: a\nAssistant: b\n---\n\nAssistant: c": "line 5: an Assistant: turn",
		"Hello there\nUser: a":                       "line 1: text before",
	} {
		_, err := ParseExamples(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}
