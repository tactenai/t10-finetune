package registry

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/providers/fake"
	"t10-finetune/internal/runs"
)

var ctx = context.Background()

type world struct {
	s                         *curation.Store
	runsDir, regDir, dataRoot string
	runID                     string
	approvedID                string
}

// completedRun builds approved data, runs a fake job to success, and evaluates it.
func completedRun(t *testing.T, decide string) world { return completedRunWith(t, decide, nil) }

// completedRunWith lets a test add records to the store before the dataset is built.
func completedRunWith(t *testing.T, decide string, extra func(s *curation.Store)) world {
	t.Helper()
	dir := t.TempDir()
	s, err := curation.Open(filepath.Join(dir, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	alice := curation.Author{Name: "alice", Kind: curation.Human}
	var first string
	for i := 0; i < 30; i++ {
		r, _ := s.CreateRecord(ctx, curation.Author{Name: "imp", Kind: curation.System}, curation.NewRecord{
			Messages: []curation.Message{{Role: "user", Content: fmt.Sprintf("q%d", i)}, {Role: "assistant", Content: fmt.Sprintf("a%d", i)}}, Provenance: curation.Provenance{Origin: curation.OriginImport, SourceRef: fmt.Sprintf("faq.csv:%d", i+2)}})
		s.AddRevision(ctx, alice, r.ID, []curation.Message{{Role: "user", Content: fmt.Sprintf("q%d", i)}, {Role: "assistant", Content: fmt.Sprintf("answer %d", i)}}, "fix")
		s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, r.ID, curation.StateNeedsReview, "passed automatic checks")
		s.SetState(ctx, alice, r.ID, curation.StateApproved, "")
		if i == 0 {
			first = r.ID
		}
	}
	if extra != nil {
		extra(s)
	}
	w := world{s: s, runsDir: filepath.Join(dir, "runs"), regDir: filepath.Join(dir, "registry"), dataRoot: filepath.Join(dir, "canonical"), approvedID: first}
	v, err := datasets.Build(ctx, s, datasets.BuildOptions{OutDir: w.dataRoot})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := runs.ParseConfig([]byte(fmt.Sprintf(`
name: reg-test
provider: fake
base_model: fake/llama-3.1-8b-instruct
method: lora
dataset: %s
spend_cap_usd: 5
eval: {metrics: [{name: exact, type: exact_match}], sanity_set: s.jsonl}
gate: {metric: exact, min_improvement: 0.1, max_sanity_drop: 0.05}
`, v.Manifest.Version)))
	if err != nil {
		t.Fatal(err)
	}
	p := fake.New(filepath.Join(dir, "fake"))
	plan, err := runs.Prepare(ctx, cfg, p, 0, runs.Options{RunsDir: w.runsDir, DatasetRoot: w.dataRoot})
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := runs.Submit(ctx, plan, true)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		runs.Refresh(ctx, p, w.runsDir, m)
	}
	w.runID = m.RunID
	res := &eval.Results{Test: map[string]eval.Comparison{"exact": {Base: 0.1, Tuned: 0.8, N: 3}}, Sanity: map[string]eval.Comparison{"exact": {Base: 1, Tuned: 1, N: 20}}}
	if decide == "reject" {
		res.Test["exact"] = eval.Comparison{Base: 0.5, Tuned: 0.5, N: 3}
	}
	d := eval.Decide(res, cfg.Gate)
	res.Decision = &d
	eval.SaveResults(filepath.Join(w.runsDir, m.RunID, "eval"), res)
	return w
}

func TestRecordHasEverything(t *testing.T) {
	w := completedRun(t, "promote")
	r, err := FromRun(w.runsDir, w.runID)
	if err != nil {
		t.Fatal(err)
	}
	if r.JobID == "" || r.DatasetVersion == "" || r.Status != "succeeded" || r.ModelID == "" || r.ResultType == "" ||
		r.Decision != "promote" || len(r.Reasons) == 0 || r.Test["exact"].Tuned != 0.8 || r.Config.Name != "reg-test" {
		t.Fatalf("record %+v", r)
	}
	if err := Save(w.regDir, r); err != nil {
		t.Fatal(err)
	}
}

func TestLineageFromModelToApprover(t *testing.T) {
	w := completedRun(t, "promote")
	r, _ := FromRun(w.runsDir, w.runID)
	Save(w.regDir, r)
	l, err := TraceLineage(ctx, w.regDir, w.dataRoot, w.s, r.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	if l.Record.RunID != w.runID || l.Record.JobID == "" || l.Dataset.Version != r.DatasetVersion || len(l.Records) == 0 {
		t.Fatalf("lineage %+v", l.Record)
	}
	for _, tr := range l.Records {
		if tr.Split == datasets.Test {
			t.Fatal("test split listed as training data")
		}
		if tr.ApprovedBy != "alice" || len(tr.Revisions) != 2 || tr.Revisions[1].Name != "alice" || tr.Source == "" {
			t.Fatalf("training record %+v", tr)
		}
	}
	// A later edit is not part of this model's lineage.
	s := w.s
	for _, tr := range l.Records {
		s.AddRevision(ctx, curation.Author{Name: "bob", Kind: curation.Human}, tr.ID, []curation.Message{{Role: "user", Content: "x"}, {Role: "assistant", Content: "y"}}, "later")
		l2, _ := TraceLineage(ctx, w.regDir, w.dataRoot, s, w.runID)
		for _, tr2 := range l2.Records {
			if tr2.ID == tr.ID && len(tr2.Revisions) != 2 {
				t.Fatalf("later edit leaked into lineage: %+v", tr2.Revisions)
			}
		}
		break
	}
	byData, _ := ForDataset(w.regDir, r.DatasetVersion[:8])
	if len(byData) != 1 || byData[0].RunID != w.runID {
		t.Fatalf("runs for dataset: %v", byData)
	}
}

func TestPromotedListsOnlyPromoted(t *testing.T) {
	good := completedRun(t, "promote")
	bad := completedRun(t, "reject")
	reg := t.TempDir()
	for _, w := range []world{good, bad} {
		r, err := FromRun(w.runsDir, w.runID)
		if err != nil {
			t.Fatal(err)
		}
		if err := Save(reg, r); err != nil {
			t.Fatal(err)
		}
	}
	ps, err := Promoted(reg)
	if err != nil || len(ps) != 1 || ps[0].Decision != "promote" {
		t.Fatalf("promoted %v %v", ps, err)
	}
	all, _ := All(reg)
	if len(all) != 2 {
		t.Fatalf("all %d", len(all))
	}
}

func TestSecretScanCatchesPlantedCredential(t *testing.T) {
	w := completedRun(t, "promote")
	r, _ := FromRun(w.runsDir, w.runID)
	Save(w.regDir, r)
	f, err := ScanForSecrets(w.regDir, w.runsDir, w.dataRoot)
	if err != nil || len(f) != 0 {
		t.Fatalf("clean outputs flagged: %+v %v", f, err)
	}
	planted := filepath.Join(w.regDir, "notes.json")
	os.WriteFile(planted, []byte(`{"api_key":"sk-proj-abcdefghijklmnopqrstuvwx1234"}`), 0o644)
	f, _ = ScanForSecrets(w.regDir, w.runsDir, w.dataRoot)
	if len(f) != 1 || f[0].Path != planted || strings.Contains(f[0].Match, "abcdefghijklmnop") {
		t.Fatalf("planted credential: %+v", f)
	}
	r.Message = "auth failed for key sk-proj-abcdefghijklmnopqrstuvwx1234"
	if err := Save(w.regDir, r); err == nil {
		t.Fatal("registry saved a record containing a credential")
	}
}

func TestLineageShowsRounds(t *testing.T) {
	var roundID string
	w := completedRunWith(t, "promote", func(s *curation.Store) {
		sys := curation.Author{Name: "round", Kind: curation.System}
		alice, bob, carol := curation.Author{Name: "alice", Kind: curation.Human}, curation.Author{Name: "bob", Kind: curation.Human}, curation.Author{Name: "carol", Kind: curation.Human}
		rd, _ := s.CreateRound(ctx, alice, curation.NewRound{Model: "teacher-model", TaskSet: "curation-train.jsonl@abc", Attempts: 4, AuditMin: 2, MaxAuditReject: 0.5})
		roundID = rd.ID
		var ids []string
		for i := 0; i < 4; i++ {
			r, _ := s.CreateRecord(ctx, sys, curation.NewRecord{Provenance: curation.Provenance{Origin: curation.OriginRound, Round: rd.ID, Attempt: i + 1, Model: "teacher-model"},
				Messages: []curation.Message{{Role: "user", Content: fmt.Sprintf("round task %d", i)}, {Role: "assistant", Content: fmt.Sprintf("round answer %d", i)}}})
			s.SetState(ctx, sys, r.ID, curation.StateNeedsReview, "verified")
			if i < 2 {
				s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalAudit, Name: "round"})
			}
			ids = append(ids, r.ID)
		}
		s.SetState(ctx, bob, ids[0], curation.StateApproved, "")
		s.SetState(ctx, carol, ids[1], curation.StateRejected, "wrong")
		if res, err := s.ApproveRoundRest(ctx, alice, rd.ID); err != nil || res.Approved != 2 {
			t.Fatalf("%+v %v", res, err)
		}
	})
	r, _ := FromRun(w.runsDir, w.runID)
	Save(w.regDir, r)
	l, err := TraceLineage(ctx, w.regDir, w.dataRoot, w.s, r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if l.Dataset.Rounds[roundID] != 3 {
		t.Fatalf("manifest rounds %v", l.Dataset.Rounds)
	}
	if len(l.Rounds) != 1 {
		t.Fatalf("lineage rounds %+v", l.Rounds)
	}
	rl := l.Rounds[0]
	if rl.ID != roundID || rl.Model != "teacher-model" || rl.StartedBy != "alice" || strings.Join(rl.Auditors, ",") != "bob,carol" || rl.Records < 1 || rl.Records > 3 {
		t.Fatalf("%+v", rl)
	}
}
