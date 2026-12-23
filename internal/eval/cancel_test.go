package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"t10-finetune/internal/harness"
)

// TestRunnerCancelBetweenOutputs: cancelled after the first output, the chat evaluation stops
// before the next one and writes no results (half an evaluation must not feed the gate).
func TestRunnerCancelBetweenOutputs(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen [][2]int
	r := &Runner{Config: cfg, Base: NewFakeModel("base", sanityRecs), Tuned: NewFakeModel("tuned", sanityRecs, testRecs), Judge: judge(), OutDir: dir,
		Progress: func(done, total int) {
			seen = append(seen, [2]int{done, total})
			if done == 1 {
				cancel()
			}
		}}
	_, err := r.Run(ctx, "run-x", ExamplesFrom("test", testRecs), ExamplesFrom("sanity", sanityRecs))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	total := 2 * (len(testRecs) + len(sanityRecs))
	if len(seen) != 2 || seen[0] != [2]int{0, total} || seen[1] != [2]int{1, total} {
		t.Fatalf("progress %v", seen)
	}
	if _, err := os.Stat(filepath.Join(dir, "outputs.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("outputs written: %v", err)
	}
}

// TestExtractionRunnerCancelKeepsOutputs: cancelled after the first gold item, the extraction
// evaluation stops at the item boundary and saves both models' outputs for that item.
func TestExtractionRunnerCancelKeepsOutputs(t *testing.T) {
	dir := t.TempDir()
	items := goldItems(t, dir, "c74111", 3)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var last [2]int
	r := &ExtractionRunner{Base: &scripted{name: "base", tools: map[string]string{}}, Tuned: &scripted{name: "tuned", tools: map[string]string{}},
		Items: items, OutDir: dir, Sandbox: harness.SandboxConfig{Name: "sales", Builtin: "sales", Packs: packsDir},
		Progress: func(done, total int) {
			last = [2]int{done, total}
			if done == 1 {
				cancel()
			}
		}}
	outs, stopped, err := r.Run(ctx)
	if !errors.Is(err, context.Canceled) || stopped != "cancelled" || len(outs) != 2 {
		t.Fatalf("%d outputs, %q, %v", len(outs), stopped, err)
	}
	if last != [2]int{1, len(items)} {
		t.Fatalf("progress %v", last)
	}
	saved, err := LoadExtractionOutputs(filepath.Join(dir, "extraction", "outputs.jsonl"))
	if err != nil || len(saved) != 2 || saved[0].Item != items[0].Item.ID {
		t.Fatalf("%d saved, %v", len(saved), err)
	}
}

// TestRolloutRunnerCancelKeepsRollouts: cancelled after the first held-out task, the rollout
// evaluation starts no other task, and the rollouts it finished stay saved.
func TestRolloutRunnerCancelKeepsRollouts(t *testing.T) {
	r := rolloutSetup(t)
	r.Tasks = append(r.Tasks, r.Tasks[0])
	r.Tasks[2].ID = "fix-express-again"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Progress = func(done, total int) {
		if total != 2 {
			t.Errorf("total %d", total)
		}
		if done == 1 {
			cancel()
		}
	}
	if _, err := r.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	files, _ := filepath.Glob(filepath.Join(r.OutDir, "rollouts", "*"))
	if len(files) != 4 { // one task × 2 attempts × 2 models
		t.Fatalf("%d rollouts saved: %v", len(files), files)
	}
}
