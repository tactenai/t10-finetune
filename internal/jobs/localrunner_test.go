package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/ops"
)

type countIn struct {
	Common
	Config   string `json:"config"` // only to give jobs different locks
	N        int    `json:"n"`
	Fail     bool   `json:"fail"`
	Each     int    `json:"each_ms"`
	Stubborn bool   `json:"stubborn"` // ignores cancel
}

// A kind for the runner's tests: counts to n, an item at a time, stopping between items when
// cancelled and keeping the count.
func init() {
	LocalKinds["test.count"] = NewKind(countIn{N: 3},
		func(context.Context, Local, countIn) error { return nil },
		func(ctx context.Context, _ Local, e *ops.Env, x countIn) (any, error) {
			done := 0
			for i := range x.N {
				if !x.Stubborn && ctx.Err() != nil {
					fmt.Fprintf(e.Out, "cancelled after %d\n", done)
					return map[string]int{"done": done}, ctx.Err()
				}
				time.Sleep(time.Duration(x.Each) * time.Millisecond)
				done++
				fmt.Fprintf(e.Out, "item %d\n", i+1)
				e.Progress(done, x.N)
			}
			if x.Fail {
				return map[string]int{"done": done}, errors.New("the operation failed")
			}
			return map[string]int{"done": done}, nil
		})
}

func testRunner(t *testing.T) (*LocalRunner, *curation.Store) {
	st := localStore(t)
	r := &LocalRunner{ID: "serve:test", Heartbeat: 10 * time.Millisecond, Poll: 5 * time.Millisecond, Stale: time.Minute,
		Projects: []LocalProject{{Name: "sales", Dir: t.TempDir(), Store: st,
			Env: func(*curation.Job, bool, func(float64)) (*ops.Env, error) { return &ops.Env{Store: st}, nil }}}}
	return r, st
}

func job(t *testing.T, st *curation.Store, id string) *curation.Job {
	t.Helper()
	j, err := st.Job(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestLocalRunnerSuccessAndFailure(t *testing.T) {
	r, st := testRunner(t)
	ok, _ := start(st, "test.count", `{"config":"a"}`, "alice")
	bad, _ := start(st, "test.count", `{"config":"b","fail":true}`, "alice")
	for range 2 {
		if ran, err := r.RunOnce(context.Background()); !ran || err != nil {
			t.Fatalf("ran %v, %v", ran, err)
		}
	}
	if j := job(t, st, ok.ID); j.State != curation.JobSucceeded || !strings.Contains(j.Log, "item 3") || !strings.HasPrefix(j.Progress, "3/3") || string(j.Result) != `{"done":3}` {
		t.Fatalf("succeeded job: %s %q %q %s", j.State, j.Progress, j.Log, j.Result)
	}
	if j := job(t, st, bad.ID); j.State != curation.JobFailed || j.Error != "the operation failed" {
		t.Fatalf("failed job: %s %q", j.State, j.Error)
	}
	if ran, _ := r.RunOnce(context.Background()); ran {
		t.Fatal("ran a job with none queued")
	}
}

func TestLocalRunnerCancelAtItemBoundary(t *testing.T) {
	r, st := testRunner(t)
	j, _ := start(st, "test.count", `{"n":200,"each_ms":10}`, "alice")
	done := make(chan struct{})
	go func() { r.RunOnce(context.Background()); close(done) }()
	waitFor(t, "a few items", func() bool { return strings.Contains(job(t, st, j.ID).Log, "item 3") })
	if err := st.CancelJob(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	<-done
	got := job(t, st, j.ID)
	var res struct{ Done int }
	json.Unmarshal(got.Result, &res)
	if got.State != curation.JobCancelled || res.Done < 3 || res.Done >= 200 || !strings.Contains(got.Log, fmt.Sprintf("cancelled after %d", res.Done)) {
		t.Fatalf("cancelled job: %s, %d done, log %q", got.State, res.Done, got.Log)
	}
}

func TestLocalRunnerOneJobAtATime(t *testing.T) {
	r, st := testRunner(t)
	first, _ := start(st, "test.count", `{"config":"a","n":10,"each_ms":10}`, "alice")
	second, _ := start(st, "test.count", `{"config":"b"}`, "bob")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	waitFor(t, "the first job to run", func() bool { return job(t, st, first.ID).State == curation.JobRunning })
	if s := job(t, st, second.ID).State; s != curation.JobQueued {
		t.Fatalf("second job is %s while the first runs", s)
	}
	waitFor(t, "both jobs", func() bool { return job(t, st, second.ID).State == curation.JobSucceeded })
	a, b := job(t, st, first.ID), job(t, st, second.ID)
	if a.State != curation.JobSucceeded || b.StartedAt.IsZero() || a.FinishedAt.IsZero() || b.StartedAt.Before(a.FinishedAt) {
		t.Fatalf("first %s finished %v, second started %v", a.State, a.FinishedAt, b.StartedAt)
	}
}

func TestLocalRunnerShutdown(t *testing.T) {
	t.Run("stopped in time is interrupted", func(t *testing.T) {
		r, st := testRunner(t)
		j, _ := start(st, "test.count", `{"n":500,"each_ms":10}`, "alice")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { r.Run(ctx); close(done) }()
		waitFor(t, "the job to run", func() bool { return strings.Contains(job(t, st, j.ID).Log, "item 2") })
		cancel()
		if still := r.Stop(done, 10*time.Second); still != nil {
			t.Fatalf("still running: %s", still.ID)
		}
		if got := job(t, st, j.ID); got.State != curation.JobInterrupted {
			t.Fatalf("job stopped by shutdown is %s", got.State)
		}
	})
	t.Run("still running is listed, and the next start's sweep interrupts it", func(t *testing.T) {
		r, st := testRunner(t)
		j, _ := start(st, "test.count", `{"n":30,"each_ms":10,"stubborn":true}`, "alice")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { r.Run(ctx); close(done) }()
		waitFor(t, "the job to run", func() bool { return job(t, st, j.ID).State == curation.JobRunning })
		cancel()
		still := r.Stop(done, 20*time.Millisecond)
		if still == nil || still.ID != j.ID {
			t.Fatalf("Stop listed %v", still)
		}

		// A job whose process died: claimed, then no heartbeat.
		dead, _ := start(st, "test.count", `{"config":"dead"}`, "bob")
		<-done
		if _, err := st.ClaimJob(context.Background(), "serve:gone"); err != nil {
			t.Fatal(err)
		}
		next, _ := testRunner(t)
		next.Projects[0].Store, next.Stale = st, 30*time.Millisecond
		time.Sleep(60 * time.Millisecond)
		next.Sweep(context.Background())
		if got := job(t, st, dead.ID); got.State != curation.JobInterrupted {
			t.Fatalf("a dead process's job is %s after the next start's sweep", got.State)
		}
		if ran, _ := next.RunOnce(context.Background()); ran {
			t.Fatal("an interrupted job ran again")
		}
	})
}

// A fake job skips the estimate pass; a paid one stops at it, spending nothing.
func TestLocalRunnerEstimatePass(t *testing.T) {
	LocalKinds["test.paid"] = NewKind(countIn{},
		func(context.Context, Local, countIn) error { return nil },
		func(ctx context.Context, _ Local, e *ops.Env, x countIn) (any, error) {
			if err := e.Confirm("judge 20 records", 0.42, 1); err != nil {
				return nil, err
			}
			fmt.Fprintln(e.Out, "spent")
			return nil, nil
		})
	defer delete(LocalKinds, "test.paid")
	r, st := testRunner(t)
	paid, _ := start(st, "test.paid", `{"config":"a"}`, "alice")
	fake, _ := start(st, "test.paid", `{"config":"b","fake":true}`, "alice")
	r.RunOnce(context.Background())
	r.RunOnce(context.Background())
	if j := job(t, st, paid.ID); j.State != curation.JobAwaiting || strings.Contains(j.Log, "spent") || estimateOf(j).USD != 0.42 {
		t.Fatalf("paid job: %s %q %s", j.State, j.Log, j.Estimate)
	}
	if j := job(t, st, fake.ID); j.State != curation.JobSucceeded || !strings.Contains(j.Log, "spent") {
		t.Fatalf("fake job: %s %q", j.State, j.Log)
	}
	// Confirmed, it runs.
	j := job(t, st, paid.ID)
	if err := Confirm(context.Background(), st, j.ID, Token(j, estimateOf(j)), j.Inputs); err != nil {
		t.Fatal(err)
	}
	r.RunOnce(context.Background())
	if j := job(t, st, paid.ID); j.State != curation.JobSucceeded || !strings.Contains(j.Log, "spent") {
		t.Fatalf("confirmed job: %s %q", j.State, j.Log)
	}
}
