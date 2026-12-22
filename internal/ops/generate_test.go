package ops

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
)

func briefEnv(t *testing.T, limit float64, asked *int) *Env {
	t.Helper()
	s, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &Env{Store: s, Out: io.Discard,
		Client: func(string) (*llm.Client, error) {
			return &llm.Client{Model: &llm.Fake{ModelName: "m", Respond: llm.DryRunResponder}, Pricing: llm.Pricing{InputPerM: 1, OutputPerM: 1}, Budget: &llm.Budget{LimitUSD: limit}}, nil
		},
		Confirm: func(what string, est, _ float64) error {
			*asked++
			if est <= 0 || !strings.Contains(what, "across 2 topics") {
				t.Errorf("confirm %q $%f", what, est)
			}
			return nil
		}}
}

func TestGenerateBriefStopsAtTheSpendLimit(t *testing.T) {
	asked := 0
	e := briefEnv(t, 0.0035, &asked)
	rep, err := GenerateBrief(context.Background(), e, BriefInput{Brief: "A returns assistant", Topics: []string{"a", "b"}, N: 200})
	if err != nil || asked != 1 {
		t.Fatalf("err=%v asked=%d", err, asked)
	}
	if rep.Stopped == "" || len(rep.Created) == 0 || len(rep.Created) >= 200 {
		t.Fatalf("report %+v", rep)
	}
	kept, _ := e.Store.List(context.Background(), curation.Filter{})
	if len(kept) != len(rep.Created) {
		t.Fatalf("kept %d, made %d", len(kept), len(rep.Created))
	}
}

func TestGenerateBriefRefusesBadExamplesBeforeSpending(t *testing.T) {
	asked := 0
	e := briefEnv(t, 0, &asked)
	_, err := GenerateBrief(context.Background(), e, BriefInput{Brief: "A returns assistant", Topics: []string{"a", "b"}, Examples: "Assistant: hi", N: 2})
	if err == nil || !strings.Contains(err.Error(), "line 1") || asked != 0 {
		t.Fatalf("err=%v asked=%d", err, asked)
	}
}
