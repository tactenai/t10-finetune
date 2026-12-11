package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/sales"
)

// approveQueue approves every record waiting for review.
func approveQueue(t *testing.T) {
	t.Helper()
	var ids []string
	for _, r := range recordsWhere(t, func(r *curation.Record) bool { return r.State == curation.StateNeedsReview }) {
		ids = append(ids, r.ID)
	}
	if len(ids) > 0 {
		ft(t, append([]string{"review", "approve"}, ids...)...)
	}
}

func submitFake(t *testing.T, config string) string {
	t.Helper()
	ft(t, "run", "submit", config, "--yes")
	runID := strings.Fields(ft(t, "run", "list"))[0]
	ft(t, "run", "status", runID, "--watch", "--interval", "1ms")
	return runID
}

// TestSalesExtractorEvaluation trains an extractor on the fake provider and scores it on gold
// sets for both packs, then checks the guards.
func TestSalesExtractorEvaluation(t *testing.T) {
	_, dir := salesProject(t)
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(dir, "fake-provider"))
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "2", "--split", "eval")
	ft(t, "sales", "world", "--pack", "meddicc-demo", "--seed", "2", "--split", "eval")
	ft(t, "source", "generate", "extraction", "--world", "train-c74111-1", "-n", "30", "--fake")
	ft(t, "source", "generate", "extraction", "--world", "eval-c74111-2", "-n", "8", "--fake")
	ft(t, "source", "generate", "extraction", "--world", "eval-meddicc-demo-2", "-n", "6", "--fake")
	ft(t, "quality", "run", "--fake", "--yes")
	approveQueue(t)
	out := ft(t, "data", "gold", "export")
	if !strings.Contains(out, "data/gold/c74111-3.jsonl") || !strings.Contains(out, "data/gold/meddicc-demo-1.jsonl") {
		t.Fatalf("%s", out)
	}
	items := 0
	for _, f := range []string{"data/gold/c74111-3.jsonl", "data/gold/meddicc-demo-1.jsonl"} {
		g, _ := sales.LoadGold(f)
		items += len(g)
	}
	ft(t, "quality", "run", "--fake", "--yes")
	ft(t, "data", "build", "--train", "0.8", "--val", "0.1", "--test", "0.1")
	runID := submitFake(t, "configs/extractor-fake.yaml")

	out = ft(t, "eval", "run", runID, "--fake", "--yes")
	for _, want := range []string{"extraction on 2 gold files", "pack c74111 ", "pack meddicc-demo (held out)", "training packs", "gate: reject",
		"mutation F1 (training packs): tuned", "guessed-when-should-ask:", "invalid calls:", "held-out pack meddicc-demo:", "sanity exact"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	outs, err := eval.LoadExtractionOutputs(filepath.Join("runs", runID, "eval", "extraction", "outputs.jsonl"))
	if err != nil || len(outs) != 2*items {
		t.Fatalf("%d outputs for %d gold items: %v", len(outs), items, err)
	}
	for _, o := range outs {
		if o.Args == nil {
			t.Fatalf("offline extractor made no call: %+v", o)
		}
	}
	again := ft(t, "eval", "recompute", runID)
	pick := func(s string) string {
		var keep []string
		for _, l := range strings.Split(s, "\n") {
			if strings.Contains(l, " F1 base ") || strings.HasPrefix(l, "gate:") || strings.Contains(l, "tuned detail") {
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "\n")
	}
	if pick(out) == "" || pick(out) != pick(again) {
		t.Fatalf("recompute differs:\n%s\n---\n%s", pick(out), pick(again))
	}
	lin := ft(t, "registry", "lineage", runID)
	if !strings.Contains(lin, "evaluated on 2 gold files") || !strings.Contains(lin, "data/gold/meddicc-demo-1.jsonl  meddicc-demo@1") || !strings.Contains(lin, "F1 meddicc-demo (held out)") {
		t.Fatalf("%s", lin)
	}

	// Pack moved on: the gold set is version 3, the project's pack is now version 4.
	b, _ := os.ReadFile("configs/packs/c74111.yaml")
	os.WriteFile("configs/packs/c74111.yaml", []byte(strings.Replace(string(b), "  version: 3", "  version: 4", 1)), 0o644)
	if _, err := ftOut(t, "eval", "run", runID, "--fake"); err == nil || !strings.Contains(err.Error(), "re-export the gold set") {
		t.Fatalf("pack moved on: %v", err)
	}
	os.WriteFile("configs/packs/c74111.yaml", b, 0o644)

	// Bad gold file: an expected person who isn't in the snapshot. No model is called.
	g, _ := sales.LoadGold("data/gold/c74111-3.jsonl")
	for i := range g {
		if len(g[i].Expected.Mutations) > 0 && g[i].Expected.Mutations[0].StakeholderID != "" {
			g[i].Expected.Mutations[0].StakeholderID = "p_999"
			break
		}
	}
	os.WriteFile("data/gold/bad.jsonl", sales.EncodeGold(g), 0o644)
	cfg, _ := os.ReadFile("configs/extractor-fake.yaml")
	os.WriteFile("configs/bad-gold.yaml", []byte(strings.Replace(strings.Replace(string(cfg), "data/gold/c74111-3.jsonl", "data/gold/bad.jsonl", 1), "kuaidan-extractor-fake", "bad-gold", 1)), 0o644)
	badRun := submitFake(t, "configs/bad-gold.yaml")
	_, err = ftOut(t, "eval", "run", badRun, "--fake")
	if err == nil || !strings.Contains(err.Error(), "unknown_entity") || !strings.Contains(err.Error(), "no model was called") {
		t.Fatalf("bad gold: %v", err)
	}
	if _, err := os.Stat(filepath.Join("runs", badRun, "eval", "extraction", "outputs.jsonl")); err == nil {
		t.Fatal("outputs written for a refused evaluation")
	}

	// Contaminated dataset: a training record copying a gold sentence, approved without a
	// quality pass, gets into a dataset; evaluating a run on it is refused.
	trainRec := recordsWhere(t, func(r *curation.Record) bool {
		return r.Provenance.World == "train-c74111-1" && r.State == curation.StateApproved
	})[0]
	copied := copyGoldUtterance(t, trainRec)
	ft(t, "data", "build", "--train", "0.8", "--val", "0.1", "--test", "0.1")
	os.WriteFile("configs/contaminated.yaml", []byte(strings.Replace(string(cfg), "kuaidan-extractor-fake", "contaminated", 1)), 0o644)
	dirtyRun := submitFake(t, "configs/contaminated.yaml")
	_, err = ftOut(t, "eval", "run", dirtyRun, "--fake")
	if err == nil || !strings.Contains(err.Error(), copied) || !strings.Contains(err.Error(), "copies gold item") {
		t.Fatalf("contaminated: %v", err)
	}
	_ = context.Background
}

// TestDocumentedExtractionEvaluation runs docs/evaluation.md's extraction commands.
func TestDocumentedExtractionEvaluation(t *testing.T) {
	repo, _ := filepath.Abs("../..")
	_, dir := salesProject(t)
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(dir, "fake-provider"))
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "2", "--split", "eval")
	ft(t, "sales", "world", "--pack", "meddicc-demo", "--seed", "2", "--split", "eval")
	ft(t, "source", "generate", "extraction", "--world", "train-c74111-1", "-n", "25", "--fake")
	ft(t, "source", "generate", "extraction", "--world", "eval-c74111-2", "-n", "5", "--fake")
	ft(t, "source", "generate", "extraction", "--world", "eval-meddicc-demo-2", "-n", "4", "--fake")
	ft(t, "quality", "run", "--fake", "--yes")
	approveQueue(t)
	ft(t, "data", "gold", "export")
	ft(t, "quality", "run", "--fake", "--yes")
	ft(t, "data", "build", "--train", "0.8", "--val", "0.1", "--test", "0.1")
	runID := ""
	var outs []string
	for _, line := range docBlock(t, filepath.Join(repo, "docs", "evaluation.md"), "<!-- extraction-eval-commands -->") {
		args := line[1:]
		for i, a := range args {
			if a == "RUN-ID" {
				args[i] = runID
			}
		}
		if args[0] == "run" && args[1] == "status" {
			args[len(args)-1] = "1ms"
		}
		outs = append(outs, ft(t, args...))
		if runID == "" {
			runID = strings.Fields(ft(t, "run", "list"))[0]
		}
	}
	if !strings.Contains(outs[2], "gate: reject") || !strings.Contains(outs[3], "pack meddicc-demo (held out)") || !strings.Contains(outs[4], "evaluated on 2 gold files") {
		t.Fatalf("%s", strings.Join(outs, "\n---\n"))
	}
}
