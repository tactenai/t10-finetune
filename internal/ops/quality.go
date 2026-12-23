package ops

import (
	"context"
	"fmt"

	"t10-finetune/internal/quality"
)

// QualityInput runs the automatic quality pass (ft quality run).
type QualityInput struct {
	Config  string `json:"config,omitempty"` // default configs/quality.yaml
	NoJudge bool   `json:"no_judge,omitempty"`
	Rescore bool   `json:"rescore,omitempty"`
}

// QualityRun runs dedup, rule filters, decontamination and session verification, then the paid
// judge (after Confirm), and queues clean records for review.
func QualityRun(ctx context.Context, e *Env, in QualityInput) error {
	cfg, err := e.Quality(in.Config)
	if err != nil {
		return err
	}
	// Cheap checks first, so the paid judge sees fewer records.
	n, err := quality.Dedup(ctx, e.Store, cfg.NearDupThreshold)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "duplicates marked: %d\n", n)
	if n, err = quality.ApplyRules(ctx, e.Store, cfg.Rules); err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "records flagged by rules: %d\n", n)
	if n, err = quality.Decontaminate(ctx, e.Store, cfg.EvalSets, cfg.ContaminationThreshold, cfg.HeldOutTasks...); err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "records matching evaluation data: %d (%d eval sets)\n", n, len(cfg.EvalSets)+len(cfg.HeldOutTasks))
	if vr, err := quality.VerifySessions(ctx, e.Store, cfg); err != nil {
		return err
	} else if vr.Passed+vr.Failed+vr.Unverified > 0 {
		fmt.Fprintf(e.Out, "sessions verified against their tasks: %d passed, %d failed, %d unverified\n", vr.Passed, vr.Failed, vr.Unverified)
	}
	if !in.NoJudge {
		c, err := e.Client("judge")
		if err != nil {
			return err
		}
		todo, chars, err := quality.PendingJudge(ctx, e.Store, in.Rescore)
		if err != nil {
			return err
		}
		if todo > 0 {
			if err := e.Confirm(fmt.Sprintf("judge %d records", todo), c.EstimateJob(todo, chars/max(todo, 1)+900), c.Budget.LimitUSD); err != nil {
				return err
			}
			rep, err := quality.JudgeWith(ctx, e.Store, c, quality.JudgeOptions{Rescore: in.Rescore, Progress: e.Progress})
			if rep != nil && rep.Stopped == "cancelled" {
				fmt.Fprintf(e.Out, "judged %d records before being cancelled; their scores are kept\n", rep.Scored)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(e.Out, "judged %d records (%d unparseable replies), spent $%.4f\n", rep.Scored, rep.Unparsed, rep.CostUSD)
			if rep.Stopped != "" {
				fmt.Fprintf(e.Out, "stopped early: %s\n", rep.Stopped)
			}
		}
	}
	up, down, err := quality.Promote(ctx, e.Store)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "queued for review: %d; sent back to draft: %d\n", up, down)
	return nil
}
