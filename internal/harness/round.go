package harness

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"sort"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
)

// RoundAuthor creates round sessions in the store.
var RoundAuthor = curation.Author{Name: "round", Kind: curation.System}

// RoundOptions configure a self-training round.
type RoundOptions struct {
	Model      Model
	Tasks      []TaskSpec // tasks with split "test" are never used
	TaskSetRef string     // recorded on the round, e.g. "data/tasks/curation-train.jsonl@<hash>"
	Sandboxes  map[string]SandboxConfig
	Attempts   int
	Limits     Limits
	Quality    quality.Config // rules for verifiers and checks
	Harness    string         // recorded with the tool sets
	Audit      curation.NewRound
	Created    curation.Author
	// Progress, when set, is told after each attempt how many of the total are done.
	Progress func(done, total int)
}

// RoundReport summarizes a round.
type RoundReport struct {
	Round      *curation.Round
	Sessions   int
	Passed     int
	Failed     int
	Unverified int
	Queued     int // verified, clean sessions now in needs_review
	Audit      int // of those, drawn for the audit
	SpendUSD   float64
	Stopped    string
}

// RunRound runs the model on every training task and attempt, stores each run as a draft
// session (with its verifier's verdict, judged live on the run's own sandbox), queues the
// verified clean ones for review, and draws the audit sample.
func RunRound(ctx context.Context, s *curation.Store, o RoundOptions) (*RoundReport, error) {
	if o.Attempts <= 0 {
		o.Attempts = 1
	}
	o.Quality.Defaults()
	in := o.Audit
	in.Model, in.TaskSet, in.Attempts = o.Model.Name(), o.TaskSetRef, o.Attempts
	round, err := s.CreateRound(ctx, o.Created, in)
	if err != nil {
		return nil, err
	}
	rep := &RoundReport{Round: round}
	status, note := "done", ""
	total, done := 0, 0
	for _, t := range o.Tasks {
		if t.Split != "test" {
			total += o.Attempts
		}
	}
	tick := func() {
		if o.Progress != nil {
			o.Progress(done, total)
		}
	}
	tick()
	var cancelled error
run:
	for _, t := range o.Tasks {
		if t.Split == "test" {
			continue
		}
		for a := 1; a <= o.Attempts; a++ {
			// Cancelled between attempts: keep and queue the sessions made so far.
			if cancelled = ctx.Err(); cancelled != nil {
				status, note, rep.Stopped = "stopped", "cancelled", "cancelled"
				break run
			}
			stop, err := runRoundAttempt(ctx, s, o, round, t, a, rep)
			if err != nil {
				s.FinishRound(context.WithoutCancel(ctx), round.ID, "stopped", err.Error(), rep.SpendUSD)
				return rep, err
			}
			done++
			tick()
			if stop != "" {
				status, note, rep.Stopped = "stopped", stop, stop
				break run
			}
		}
	}
	wctx := context.WithoutCancel(ctx)
	if err := queueRound(wctx, s, o.Quality, round, rep); err != nil {
		return rep, err
	}
	if err := s.FinishRound(wctx, round.ID, status, note, rep.SpendUSD); err != nil {
		return rep, err
	}
	rep.Round, _ = s.Round(wctx, round.ID)
	return rep, cancelled
}

func runRoundAttempt(ctx context.Context, s *curation.Store, o RoundOptions, round *curation.Round, t TaskSpec, attempt int, rep *RoundReport) (string, error) {
	sb, err := OpenForTask(ctx, o.Sandboxes, t)
	if err != nil {
		return "", err
	}
	defer sb.Close()
	out, err := Run(ctx, o.Model, sb, t.Task, o.Limits)
	if err != nil {
		return "", err
	}
	rep.SpendUSD += out.CostUSD
	if out.Steps == 0 {
		// Nothing was generated (the limit hit before the first turn): nothing to keep.
		if out.StopReason == StopSpend {
			return "spend limit reached", nil
		}
		return "", nil
	}
	v := Verify(ctx, t, sb, out, o.Quality.Rules)
	if _, err := s.PutToolSet(ctx, RoundAuthor, o.Harness, "", out.Tools); err != nil {
		return "", err
	}
	rec, err := s.CreateRecord(ctx, RoundAuthor, out.NewRecord(t.Category, curation.Provenance{Origin: curation.OriginRound,
		TaskID: t.ID, Round: round.ID, Attempt: attempt, Model: o.Model.Name(), Harness: o.Harness}))
	if err != nil {
		return "", err
	}
	if err := s.PutSignal(ctx, curation.Signal{RecordID: rec.ID, Kind: curation.SignalVerifier, Name: "task",
		Value: quality.VerdictValue(v.Status), Detail: v.Reason}); err != nil {
		return "", err
	}
	rep.Sessions++
	switch v.Status {
	case Pass:
		rep.Passed++
	case Fail:
		rep.Failed++
	default:
		rep.Unverified++
	}
	if out.StopReason == StopSpend {
		return "spend limit reached", nil
	}
	return "", nil
}

// queueRound runs the automatic checks on the round's sessions (only verified, clean ones
// reach review) and draws the audit sample: AuditShare of them, at least AuditMin.
func queueRound(ctx context.Context, s *curation.Store, cfg quality.Config, round *curation.Round, rep *RoundReport) error {
	recs, err := s.RoundRecords(ctx, round.ID)
	if err != nil {
		return err
	}
	var queued []*curation.Record
	for _, r := range recs {
		if _, err := quality.Recheck(ctx, s, cfg, r.ID); err != nil {
			return err
		}
		if got, _ := s.Get(ctx, r.ID); got != nil && got.State == curation.StateNeedsReview {
			queued = append(queued, got)
		}
	}
	rep.Queued = len(queued)
	n := int(math.Ceil(round.AuditShare * float64(len(queued))))
	n = min(max(n, round.AuditMin), len(queued))
	// A stable, unbiased choice: order by a hash of round and record id.
	sort.Slice(queued, func(i, j int) bool { return auditKey(round.ID, queued[i].ID) < auditKey(round.ID, queued[j].ID) })
	for _, r := range queued[:n] {
		if err := s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalAudit, Name: "round",
			Detail: fmt.Sprintf("audit sample of %s", round.ID)}); err != nil {
			return err
		}
	}
	rep.Audit = n
	return nil
}

func auditKey(round, id string) string {
	sum := sha256.Sum256([]byte(round + "/" + id))
	return fmt.Sprintf("%x", sum[:8])
}
