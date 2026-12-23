package ops

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/quality"
)

// cancelAfter is an Env.Progress that cancels once done reaches n, recording what it saw.
func cancelAfter(n int, cancel context.CancelFunc, seen *[][2]int) func(done, total int) {
	return func(done, total int) {
		*seen = append(*seen, [2]int{done, total})
		if done == n {
			cancel()
		}
	}
}

// TestGenerateCancelKeepsWhatWasMade: a generation cancelled after its first record stops
// before the next call, keeps the record, and says so.
func TestGenerateCancelKeepsWhatWasMade(t *testing.T) {
	asked := 0
	e := briefEnv(t, 10, &asked)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen [][2]int
	e.Progress = cancelAfter(1, cancel, &seen)
	rep, err := GenerateBrief(ctx, e, BriefInput{Brief: "A returns assistant", Topics: []string{"a", "b"}, N: 20})
	if !errors.Is(err, context.Canceled) || rep == nil || len(rep.Created) != 1 || rep.Stopped != "cancelled" {
		t.Fatalf("err=%v rep=%+v", err, rep)
	}
	if seen[0] != [2]int{0, 20} || seen[len(seen)-1] != [2]int{1, 20} {
		t.Fatalf("progress %v", seen)
	}
	kept, _ := e.Store.List(context.Background(), curation.Filter{})
	if len(kept) != 1 || kept[0].ID != rep.Created[0] {
		t.Fatalf("kept %d", len(kept))
	}
}

// TestDistillCancelKeepsWhatWasMade: distill cancelled after one answer keeps that answer and
// leaves the other drafts unanswered.
func TestDistillCancelKeepsWhatWasMade(t *testing.T) {
	e := judgeEnv(t)
	for _, q := range []string{"Where is my order?", "Can I return shoes?", "Do you ship abroad?"} {
		if _, err := e.Store.CreateRecord(context.Background(), importer, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: q}},
			Provenance: curation.Provenance{Origin: curation.OriginImport}}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen [][2]int
	e.Progress = cancelAfter(1, cancel, &seen)
	rep, err := Distill(ctx, e, DistillInput{})
	if !errors.Is(err, context.Canceled) || len(rep.Created) != 1 {
		t.Fatalf("err=%v rep=%+v", err, rep)
	}
	if seen[len(seen)-1] != [2]int{1, 3} {
		t.Fatalf("progress %v", seen)
	}
	answered := 0
	recs, _ := e.Store.List(context.Background(), curation.Filter{})
	for _, r := range recs {
		if len(r.Messages) == 2 {
			answered++
		}
	}
	if answered != 1 {
		t.Fatalf("%d answered", answered)
	}
}

// TestQualityJudgeCancelKeepsScores: the judge cancelled after one record keeps its score and
// scores no other.
func TestQualityJudgeCancelKeepsScores(t *testing.T) {
	e := judgeEnv(t)
	for _, q := range []string{"Where is my order?", "Can I return shoes?", "Do you ship abroad?"} {
		if _, err := e.Store.CreateRecord(context.Background(), importer, curation.NewRecord{
			Messages: []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: "We can help with that: " + q}}, Category: "returns",
			Provenance: curation.Provenance{Origin: curation.OriginImport}}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen [][2]int
	e.Progress = cancelAfter(1, cancel, &seen)
	err := QualityRun(ctx, e, QualityInput{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	scored := 0
	recs, _ := e.Store.List(context.Background(), curation.Filter{})
	for _, r := range recs {
		if st, _ := quality.Status(context.Background(), e.Store, r); st.HasScore {
			scored++
		}
	}
	if scored != 1 {
		t.Fatalf("%d scored, progress %v", scored, seen)
	}
}

var importer = curation.Author{Name: "importer", Kind: curation.System}

// judgeEnv is an Env with the dry-run model for every role and default quality settings.
func judgeEnv(t *testing.T) *Env {
	t.Helper()
	s, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &Env{Store: s, Out: io.Discard,
		Client: func(string) (*llm.Client, error) {
			return &llm.Client{Model: &llm.Fake{ModelName: "m", Respond: llm.DryRunResponder}, Budget: &llm.Budget{LimitUSD: 10}}, nil
		},
		Quality: func(string) (quality.Config, error) {
			var qc quality.Config
			qc.Defaults()
			return qc, nil
		},
		Confirm: func(string, float64, float64) error { return nil }}
}
