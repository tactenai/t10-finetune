package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/sales"
)

// TestAppBuildMatchesCLI: a dataset built the way the app builds it (ops.BuildDataset with its
// own store handle and environment, no cobra) has the same content hash as `ft data build`
// with the same approved records, ratios and seed.
func TestAppBuildMatchesCLI(t *testing.T) {
	scratchProject(t, "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	ft(t, "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")
	ft(t, "quality", "run", "--fake", "--yes")
	queue := ids(t, curation.StateNeedsReview)
	if len(queue) == 0 {
		t.Fatal("nothing queued")
	}
	ft(t, append([]string{"review", "approve"}, queue...)...)
	ft(t, "data", "build", "--seed", "7", "--train", "0.6", "--val", "0.2", "--test", "0.2")
	vs, err := datasets.List("data/canonical")
	if err != nil || len(vs) != 1 {
		t.Fatalf("%d versions, %v", len(vs), err)
	}

	s, err := curation.OpenProject("data/curation.db", "demo")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := &ops.Env{Store: s, Project: "demo", Out: io.Discard,
		Quality: func(string) (quality.Config, error) { return harness.LoadQualityConfig("", ops.DefaultQualityConfig) }}
	v, err := ops.BuildDataset(context.Background(), e, ops.BuildInput{Root: t.TempDir(), Seed: 7, Train: 0.6, Val: 0.2, Test: 0.2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v.Manifest.Version != vs[0].Manifest.Version {
		t.Fatalf("app build %s, CLI build %s", v.Manifest.Version, vs[0].Manifest.Version)
	}
}

// TestWorldMatchesPreviousOutput: for every template pack, `ft sales world` and the app's
// ops.GenerateWorld write the bytes the CLI wrote before the move (the pack's generated world,
// encoded), and the CLI prints what it printed.
func TestWorldMatchesPreviousOutput(t *testing.T) {
	salesProject(t)
	qc, err := harness.LoadQualityConfig("", ops.DefaultQualityConfig)
	if err != nil {
		t.Fatal(err)
	}
	packs, err := harness.NewSalesEnv(qc).Packs()
	if err != nil || len(packs) < 2 {
		t.Fatalf("%d packs, %v", len(packs), err)
	}
	app := &ops.Env{Project: "sales", Out: io.Discard,
		Quality: func(string) (quality.Config, error) { return qc, nil }}
	for _, p := range packs {
		w, err := sales.GenerateWorld(p, sales.WorldOptions{Seed: 3, Split: sales.SplitEval})
		if err != nil {
			t.Fatal(err)
		}
		want := w.Encode()
		path := filepath.Join(qc.Extraction.Worlds, w.ID+".json")
		out := ft(t, "sales", "world", "--pack", p.ID, "--seed", "3", "--split", "eval")
		if out != "wrote "+filepath.Join("projects", "sales", path)+"\n"+w.Summary() {
			t.Fatalf("%s: CLI printed\n%s", p.ID, out)
		}
		if got, _ := os.ReadFile(path); !bytes.Equal(got, want) {
			t.Fatalf("%s: CLI world differs", p.ID)
		}
		appPath := filepath.Join(t.TempDir(), "w.json")
		if _, err := ops.GenerateWorld(app, ops.WorldInput{Pack: p.ID, Seed: 3, Split: sales.SplitEval, Out: appPath}, nil); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(appPath); !bytes.Equal(got, want) {
			t.Fatalf("%s: app world differs", p.ID)
		}
	}
}

// appEnv is an operation environment as the app builds one for this project: its own store
// handle, the dry-run model for every role, alice as the person, no prompts.
func appEnv(t *testing.T, project string) *ops.Env {
	t.Helper()
	s, err := curation.OpenProject("data/curation.db", project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &ops.Env{Store: s, Project: project, Out: io.Discard,
		Quality: func(path string) (quality.Config, error) {
			if path == "" {
				path = ops.DefaultQualityConfig
			}
			return harness.LoadQualityConfig("", path)
		},
		Client: func(string) (*llm.Client, error) {
			return &llm.Client{Model: &llm.Fake{ModelName: "dry-run", Respond: llm.DryRunResponder}, Budget: &llm.Budget{LimitUSD: 10}}, nil
		},
		Confirm:  func(string, float64, float64) error { return nil },
		Reviewer: func() (curation.Author, error) { return curation.Author{Name: "alice", Kind: curation.Human}, nil },
	}
}

// cancelAt cancels once an operation reports n items done.
func cancelAt(n int) (context.Context, func(done, total int)) {
	ctx, cancel := context.WithCancel(context.Background())
	return ctx, func(done, _ int) {
		if done == n {
			cancel()
		}
	}
}

// TestCrossCheckCancelKeepsWhatWasMade: a cross-check cancelled after one record stops there;
// that record's outcome is kept and the others are untouched.
func TestCrossCheckCancelKeepsWhatWasMade(t *testing.T) {
	salesProject(t)
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	ft(t, "source", "generate", "extraction", "--world", "train-c74111-1", "-n", "5", "--fake")
	e := appEnv(t, "sales")
	ctx, progress := cancelAt(1)
	e.Progress = progress
	res, err := ops.CrossCheck(ctx, e, ops.CrossCheckInput{Fake: true})
	if !errors.Is(err, context.Canceled) || res.Stopped != "cancelled" || res.Agree+res.Disagree+res.Skipped != 1 {
		t.Fatalf("err=%v res=%+v", err, res)
	}
}

// TestAgentBulkCancelKeepsWhatWasMade: a bulk pass cancelled after one record keeps that
// record's outcome; `continue` runs the rest.
func TestAgentBulkCancelKeepsWhatWasMade(t *testing.T) {
	scratchProject(t, "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	ft(t, "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")
	all := ids(t, curation.StateDraft)
	if len(all) < 3 {
		t.Fatalf("%d drafts", len(all))
	}
	e := appEnv(t, "demo")
	ctx, progress := cancelAt(1)
	e.Progress = progress
	res, err := ops.AgentBulk(ctx, e, ops.BulkInput{Instruction: "add a short polite closing", RecordIDs: all})
	if !errors.Is(err, context.Canceled) || res.Stopped != "cancelled" {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	if ran := res.Proposed + res.NoChange + len(res.Failed); ran != 1 || res.Remaining != len(all)-1 {
		t.Fatalf("ran %d, %d remaining: %+v", ran, res.Remaining, res)
	}
	e.Progress = nil
	rest, err := ops.AgentBulk(context.Background(), e, ops.BulkInput{BatchID: res.Batch.ID})
	if err != nil || rest.Remaining != 0 || rest.Proposed+rest.NoChange+len(rest.Failed) != len(all)-1 {
		t.Fatalf("continue: err=%v %+v", err, rest)
	}
}

// TestRoundCancelKeepsWhatWasMade: a round cancelled after its first attempt stops there,
// keeps and queues that session, and is recorded as stopped.
func TestRoundCancelKeepsWhatWasMade(t *testing.T) {
	scratchProject(t, "order-management")
	e := appEnv(t, "demo")
	ctx, progress := cancelAt(1)
	e.Progress = progress
	rep, err := ops.RoundStart(ctx, e, ops.RoundInput{Tasks: "data/tasks/curation-train.jsonl", Harness: "curation-mcp", Attempts: 2, MaxSteps: 12, Fake: true})
	if !errors.Is(err, context.Canceled) || rep.Sessions != 1 || rep.Round.Status != "stopped" || rep.Stopped != "cancelled" {
		t.Fatalf("err=%v rep=%+v", err, rep)
	}
	recs, _ := e.Store.List(context.Background(), curation.Filter{})
	if len(recs) != 1 {
		t.Fatalf("%d records kept", len(recs))
	}
}

// TestExtractionGenerateCancelKeepsWhatWasMade: generating 20 extraction records with --fake,
// one per batch, cancelled after 7 keeps those 7 as drafts and stops.
func TestExtractionGenerateCancelKeepsWhatWasMade(t *testing.T) {
	salesProject(t)
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	e := appEnv(t, "sales")
	ctx, progress := cancelAt(7)
	var last [2]int
	e.Progress = func(done, total int) { last = [2]int{done, total}; progress(done, total) }
	rep, err := ops.GenerateExtraction(ctx, e, ops.ExtractionInput{World: "train-c74111-1", N: 20, Batch: 1, Fake: true}, nil)
	if !errors.Is(err, context.Canceled) || rep.Stopped != "cancelled" || rep.Scenarios != 7 {
		t.Fatalf("err=%v rep=%+v", err, rep)
	}
	if last != [2]int{7, 20} {
		t.Fatalf("progress %v", last)
	}
	recs, _ := e.Store.List(context.Background(), curation.Filter{States: []curation.State{curation.StateDraft}})
	if len(recs) != len(rep.Created) || len(recs) == 0 {
		t.Fatalf("%d drafts kept, %d made", len(recs), len(rep.Created))
	}
}
