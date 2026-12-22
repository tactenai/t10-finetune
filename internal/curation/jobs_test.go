package curation

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestJobQueue(t *testing.T) {
	eachBackend(t, func(t *testing.T, o opener, root *Store) {
		p := root.For(Scope{Tenant: "ten_a", Project: "sales"})
		j, err := p.CreateJob(ctx, "dataset.build", "dataset.build", map[string]any{"seed": 1}, nil, reviewer)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.CreateJob(ctx, "dataset.build", "dataset.build", nil, nil, reviewer); !errors.Is(err, ErrJobConflict) || !strings.Contains(err.Error(), j.ID) {
			t.Fatalf("conflict: %v", err)
		}
		// Another project's build doesn't conflict.
		if _, err := root.For(Scope{Tenant: "ten_a", Project: "support"}).CreateJob(ctx, "dataset.build", "dataset.build", nil, nil, reviewer); err != nil {
			t.Fatal(err)
		}
		got, err := root.ClaimJob(ctx, "w1")
		if err != nil || got == nil || got.ID != j.ID || got.State != JobRunning || got.Project != "sales" {
			t.Fatalf("claim %+v %v", got, err)
		}
		var lines strings.Builder
		for i := range MaxJobLog + 10 {
			fmt.Fprintf(&lines, "line %d\n", i)
		}
		if err := root.JobProgress(ctx, j.ID, "half", 0.5, lines.String()); err != nil {
			t.Fatal(err)
		}
		if err := p.CancelJob(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
		if c, err := root.HeartbeatJob(ctx, j.ID); err != nil || !c {
			t.Fatalf("cancel not seen: %v %v", c, err)
		}
		if err := root.FinishJob(ctx, j.ID, JobCancelled, map[string]any{"kept": 3}, "", 0.5); err != nil {
			t.Fatal(err)
		}
		done, _ := p.Job(ctx, j.ID)
		if done.State != JobCancelled || done.CostUSD != 0.5 || strings.Count(done.Log, "\n") != MaxJobLog || !strings.HasPrefix(done.Log, "line 10\n") {
			t.Fatalf("finished job %s cost %v, %d log lines", done.State, done.CostUSD, strings.Count(done.Log, "\n"))
		}
		// With the build finished, another may start.
		if _, err := p.CreateJob(ctx, "dataset.build", "dataset.build", nil, nil, reviewer); err != nil {
			t.Fatalf("after finish: %v", err)
		}
		// A queued job is cancelled at once.
		q, _ := p.CreateJob(ctx, "quality.run", "quality.run", nil, nil, reviewer)
		p.CancelJob(ctx, q.ID)
		if qj, _ := p.Job(ctx, q.ID); qj.State != JobCancelled {
			t.Fatalf("queued cancel: %s", qj.State)
		}
		// Jobs are the project's own.
		if _, err := root.For(Scope{Tenant: "ten_b", Project: "sales"}).Job(ctx, j.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("other tenant sees the job: %v", err)
		}
	})
}

func TestStaleJobsAreInterrupted(t *testing.T) {
	eachBackend(t, func(t *testing.T, o opener, root *Store) {
		p := root.For(Scope{Tenant: "ten_a", Project: "sales"})
		at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		root.SetClock(func() time.Time { return at })
		p.SetClock(func() time.Time { return at })
		j, _ := p.CreateJob(ctx, "quality.run", "quality.run", nil, nil, reviewer)
		root.ClaimJob(ctx, "w1")
		at = at.Add(30 * time.Second)
		if n, _ := root.SweepJobs(ctx, time.Minute); n != 0 {
			t.Fatalf("swept a live job")
		}
		at = at.Add(2 * time.Minute)
		if n, _ := root.SweepJobs(ctx, time.Minute); n != 1 {
			t.Fatalf("stale job not swept")
		}
		if got, _ := p.Job(ctx, j.ID); got.State != JobInterrupted {
			t.Fatalf("state %s", got.State)
		}
		// Its worker, if it was only slow, is told to stop.
		if stop, err := root.HeartbeatJob(ctx, j.ID); err != nil || !stop {
			t.Fatalf("an interrupted job's worker goes on: %v %v", stop, err)
		}
		if next, _ := root.ClaimJob(ctx, "w2"); next != nil {
			t.Fatalf("an interrupted job was claimed again: %s", next.ID)
		}
	})
}

func TestTwoWorkersClaimOnce(t *testing.T) {
	root, _ := OpenTestPostgres(t)
	p := root.For(Scope{Tenant: "ten_a", Project: "sales"})
	for round := range 20 {
		j, err := p.CreateJob(ctx, "quality.run", fmt.Sprint("lock-", round), nil, nil, reviewer)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		got := make([]*Job, 2)
		for w := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got[w], _ = root.ClaimJob(ctx, fmt.Sprint("w", w))
			}()
		}
		wg.Wait()
		n := 0
		for _, g := range got {
			if g != nil {
				n++
				if g.ID != j.ID {
					t.Fatalf("claimed %s", g.ID)
				}
			}
		}
		if n != 1 {
			t.Fatalf("round %d: %d workers claimed the job", round, n)
		}
	}
}

func TestJobAfterSurvivesMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	by := Author{Name: "alice", Kind: Human}
	j, err := s.CreateJob(ctx, "dataset.build", "dataset", map[string]any{}, nil, by)
	if err != nil {
		t.Fatal(err)
	}
	DowngradeForTest(t, s, 11)
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	old, err := s.Job(ctx, j.ID)
	if err != nil || old.After != "" {
		t.Fatalf("existing job after migrating: %+v %v", old, err)
	}
	next, err := s.CreateJobAfter(ctx, "quality.run", "quality", map[string]any{}, nil, by, j.ID)
	if err != nil || next.After != j.ID {
		t.Fatalf("%+v %v", next, err)
	}
}
