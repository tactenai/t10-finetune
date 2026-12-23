package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"t10-finetune/internal/curation"
)

var alice = curation.Author{Name: "alice", Kind: curation.Human}

// awaiting is a job that stopped at its estimate, with the store it is in.
func awaiting(t *testing.T, est curation.JobEstimate) (*curation.Store, *curation.Job) {
	t.Helper()
	root, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	st := root.For(curation.Scope{Tenant: curation.LocalTenant, Project: "p"})
	ctx := context.Background()
	j, err := st.CreateJob(ctx, "quality.run", "quality", map[string]any{"n": 20}, nil, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.ClaimJob(ctx, "w"); err != nil {
		t.Fatal(err)
	}
	if err := root.AwaitConfirmation(ctx, j.ID, est); err != nil {
		t.Fatal(err)
	}
	if j, err = st.Job(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	return st, j
}

func estimateOf(j *curation.Job) curation.JobEstimate {
	var est curation.JobEstimate
	json.Unmarshal(j.Estimate, &est)
	return est
}

func TestConfirm(t *testing.T) {
	ctx := context.Background()
	fresh := curation.JobEstimate{What: "judge", USD: 0.42, LimitUSD: 1, At: time.Now().UTC()}

	t.Run("valid, then reused", func(t *testing.T) {
		st, j := awaiting(t, fresh)
		tok := Token(j, estimateOf(j))
		if err := Confirm(ctx, st, j.ID, tok, j.Inputs); err != nil {
			t.Fatal(err)
		}
		got, _ := st.Job(ctx, j.ID)
		if got.State != curation.JobQueued || !estimateOf(got).Confirmed {
			t.Fatalf("confirmed job is %s, estimate %+v", got.State, estimateOf(got))
		}
		// Single-use: the job no longer waits, so the same token is refused.
		if err := Confirm(ctx, st, j.ID, tok, j.Inputs); !errors.Is(err, curation.ErrNotPending) {
			t.Fatalf("reuse: %v", err)
		}
	})
	t.Run("changed inputs", func(t *testing.T) {
		st, j := awaiting(t, fresh)
		if err := Confirm(ctx, st, j.ID, Token(j, estimateOf(j)), json.RawMessage(`{"n":200}`)); !errors.Is(err, ErrInputsDiffer) {
			t.Fatalf("changed inputs: %v", err)
		}
		// Same inputs, spaced differently, are the same.
		if err := Confirm(ctx, st, j.ID, Token(j, estimateOf(j)), json.RawMessage(`{ "n" : 20 }`)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("expired", func(t *testing.T) {
		old := fresh
		old.At = time.Now().Add(-EstimateLife - time.Minute)
		st, j := awaiting(t, old)
		if err := Confirm(ctx, st, j.ID, Token(j, estimateOf(j)), nil); !errors.Is(err, ErrTokenExpired) {
			t.Fatalf("expired: %v", err)
		}
	})
	t.Run("another key", func(t *testing.T) {
		st, j := awaiting(t, fresh)
		other := tokenWith([]byte("another process's key, 32 bytes"), j, estimateOf(j))
		if err := Confirm(ctx, st, j.ID, other, nil); !errors.Is(err, ErrTokenWrong) {
			t.Fatalf("another key: %v", err)
		}
		if got, _ := st.Job(ctx, j.ID); got.State != curation.JobAwaiting {
			t.Fatalf("a refused confirmation left the job %s", got.State)
		}
	})
}
