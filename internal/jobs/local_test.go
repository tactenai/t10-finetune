package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
)

func localStore(t *testing.T) *curation.Store {
	t.Helper()
	root, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root.For(curation.Scope{Tenant: curation.LocalTenant, Project: "sales"})
}

// start queues kind as CLI commands and the app do, under its lock.
func start(st *curation.Store, kind, inputs, by string) (*curation.Job, error) {
	in := json.RawMessage(inputs)
	return st.CreateJob(context.Background(), kind, LockFor(kind, in), in, map[string]any{}, curation.Author{Name: by, Kind: curation.Human})
}

func TestConflictingJobsRefused(t *testing.T) {
	st := localStore(t)
	q, err := start(st, "quality.run", `{}`, "alice")
	if err != nil {
		t.Fatal(err)
	}
	// A cross-check is refused while a quality run is active, naming it and who started it.
	_, err = start(st, "quality.cross-check", `{"fake":true}`, "bob")
	if !errors.Is(err, curation.ErrJobConflict) || !strings.Contains(err.Error(), q.ID) || !strings.Contains(err.Error(), "quality.run") || !strings.Contains(err.Error(), "alice") {
		t.Fatalf("cross-check beside a quality run: %v", err)
	}

	// Two evaluations of one run conflict; another run's doesn't, nor its status poll.
	e1, err := start(st, "evaluation.run", `{"run_id":"r_20261207_a"}`, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(st, "evaluation.run", `{"run_id":"r_20261207_a"}`, "bob"); !errors.Is(err, curation.ErrJobConflict) || !strings.Contains(err.Error(), e1.ID) {
		t.Fatalf("second evaluation of one run: %v", err)
	}
	if _, err := start(st, "run.cancel", `{"run_id":"r_20261207_a"}`, "bob"); !errors.Is(err, curation.ErrJobConflict) {
		t.Fatalf("cancel during an evaluation of the run: %v", err)
	}
	if _, err := start(st, "evaluation.run", `{"run_id":"r_20261207_b"}`, "bob"); err != nil {
		t.Fatalf("another run's evaluation: %v", err)
	}
	if _, err := start(st, "run.refresh", `{"run_id":"r_20261207_a"}`, "bob"); err != nil {
		t.Fatalf("a status poll beside an evaluation: %v", err)
	}

	// Generation locks per world; rounds per task set; one agent bulk at a time.
	if _, err := start(st, "source.generate.extraction", `{"world":"train-c74111-1"}`, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := start(st, "source.generate.extraction", `{"world":"train-c74111-1"}`, "bob"); !errors.Is(err, curation.ErrJobConflict) {
		t.Fatalf("second generation from one world: %v", err)
	}
	if _, err := start(st, "source.generate.extraction", `{"world":"train-c74111-2"}`, "bob"); err != nil {
		t.Fatalf("another world: %v", err)
	}
	if _, err := start(st, "round.start", `{"tasks":"data/tasks.jsonl"}`, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := start(st, "round.start", `{"tasks":"data/tasks.jsonl"}`, "bob"); !errors.Is(err, curation.ErrJobConflict) {
		t.Fatalf("second round on one task set: %v", err)
	}
	if _, err := start(st, "agent.bulk", `{"instruction":"x"}`, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := start(st, "agent.bulk", `{"batch_id":"b1"}`, "bob"); !errors.Is(err, curation.ErrJobConflict) {
		t.Fatalf("second agent bulk: %v", err)
	}
	if _, err := start(st, "run.resubmit", `{"from":"r_20261207_b"}`, "bob"); !errors.Is(err, curation.ErrJobConflict) {
		t.Fatalf("resubmit during an evaluation of the run: %v", err)
	}
}

// The new kinds take only their own inputs, and names in the project.
func TestLocalKindChecks(t *testing.T) {
	st := localStore(t)
	l := Local{Store: st, Dir: t.TempDir()}
	ctx := context.Background()
	for _, c := range []struct{ kind, in, field string }{
		{"quality.cross-check", `{"config":"../secrets.yaml"}`, "config"},
		{"quality.cross-check", `{"endpoint":"http://x"}`, ""},
		{"agent.bulk", `{"record_ids":["r1"]}`, "instruction"},
		{"agent.bulk", `{"instruction":"tidy","record_ids":["nope"]}`, "record_ids"},
		{"round.start", `{}`, "tasks"},
		{"round.start", `{"tasks":"/etc/passwd"}`, "tasks"},
		{"run.resubmit", `{"from":"r_missing"}`, "from"},
		{"run.resubmit", `{"from":"../../x"}`, "from"},
		{"evaluation.run", `{"run_id":"r_missing"}`, "run_id"},
	} {
		err := LocalKinds[c.kind].Check(ctx, l, json.RawMessage(c.in))
		if err == nil {
			t.Errorf("%s %s accepted", c.kind, c.in)
			continue
		}
		var fe *FieldError
		if c.field != "" && (!errors.As(err, &fe) || fe.Field != c.field) {
			t.Errorf("%s %s: %v, want a problem with %s", c.kind, c.in, err, c.field)
		}
	}
}
