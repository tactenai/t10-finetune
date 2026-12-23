package main

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/ops"
)

func newRoundCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "round", Short: "Self-training rounds: sample a model in sandboxes, keep verified sessions, audit, approve"}
	var tasksPath, runID, harnessName string
	var attempts int
	var audit curation.NewRound
	var limits harness.Limits
	start := &cobra.Command{
		Use:   "start",
		Short: "Run a model on the training tasks of a task set and store each attempt as a draft session",
		Long: `Runs the model on every task without split "test" in the task set, several attempts each, in
fresh sandboxes. Every attempt is stored as a draft session with its verifier's verdict. Verified,
clean sessions go to the review queue, and a share of them is drawn for the round's audit: the
rest of the round can be approved in bulk only once the audit is decided.

The model is the run's tuned model (--run), the configured agent model (a teacher), or the
offline dry-run agent (--fake).`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			fake, _ := cmd.Flags().GetBool("fake")
			in := ops.RoundInput{Tasks: tasksPath, RunID: runID, Harness: harnessName, Attempts: attempts, MaxSteps: limits.Steps, Fake: fake}
			in.Audit.Share, in.Audit.Min, in.Audit.MaxReject = audit.AuditShare, audit.AuditMin, audit.MaxAuditReject
			return a.asJob(cmd, "round.start", in, func(ctx context.Context, e *ops.Env) (any, error) { return ops.RoundStart(ctx, e, in) })
		},
	}
	start.Flags().StringVar(&tasksPath, "tasks", "", "task set (JSONL); tasks with split test are never used")
	start.Flags().StringVar(&runID, "run", "", "use this run's tuned model")
	start.Flags().String("runs-dir", artifacts.Runs.Rel(), "runs directory")
	start.Flags().StringVar(&harnessName, "harness", "curation-mcp", "harness name recorded with the sessions' tool sets")
	start.Flags().IntVar(&attempts, "attempts", 4, "attempts per task")
	start.Flags().IntVar(&limits.Steps, "max-steps", 12, "assistant turns per attempt")
	start.Flags().Float64Var(&audit.AuditShare, "audit-share", 0.2, "share of verified sessions drawn for the audit")
	start.Flags().IntVar(&audit.AuditMin, "audit-min", 5, "minimum audit sample")
	start.Flags().Float64Var(&audit.MaxAuditReject, "max-audit-reject", 0.2, "audit reject share above which bulk approval stays blocked")
	addSpendFlags(start)

	list := &cobra.Command{
		Use:   "list",
		Short: "List rounds",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			rs, err := a.store.Rounds(cmd.Context())
			if err != nil {
				return err
			}
			for _, r := range rs {
				fmt.Fprintf(a.out, "%s  %-8s %-24s %s  $%.4f\n", r.ID, r.Status, r.Model, r.TaskSet, r.SpendUSD)
			}
			return nil
		},
	}
	show := &cobra.Command{
		Use:   "show ROUND-ID",
		Short: "Show a round's sessions and audit progress",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			r, audit, err := a.store.RoundAudit(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			recs, _ := a.store.RoundRecords(cmd.Context(), r.ID)
			states := map[curation.State]int{}
			for _, rec := range recs {
				states[rec.State]++
			}
			fmt.Fprintf(a.out, "round %s (%s) by %s: model %s on %s, %d attempts each; spent $%.4f\n", r.ID, r.Status, r.CreatedBy, r.Model, r.TaskSet, r.Attempts, r.SpendUSD)
			if r.Note != "" {
				fmt.Fprintf(a.out, "  note: %s\n", r.Note)
			}
			fmt.Fprintf(a.out, "  sessions: %d (needs_review %d, draft %d, approved %d, rejected %d)\n", len(recs), states[curation.StateNeedsReview], states[curation.StateDraft], states[curation.StateApproved], states[curation.StateRejected])
			fmt.Fprintf(a.out, "  audit: %d sampled, %d approved, %d rejected, %d undecided (reject limit %.0f%%)\n", audit.Sampled, audit.Approved, audit.Rejected, len(audit.Pending), 100*audit.MaxReject)
			for _, id := range audit.Pending {
				fmt.Fprintf(a.out, "    undecided: %s\n", id)
			}
			if err := audit.Blocked(); err != nil {
				fmt.Fprintf(a.out, "  bulk approval blocked: %v\n", err)
			} else {
				fmt.Fprintf(a.out, "  bulk approval allowed: ft round approve %s\n", r.ID)
			}
			return nil
		},
	}
	approve := &cobra.Command{
		Use:   "approve ROUND-ID",
		Short: "Approve the rest of a round once its audit is decided and passed",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			who, err := a.cfg.reviewer()
			if err != nil {
				return err
			}
			res, err := a.store.ApproveRoundRest(cmd.Context(), who, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "approved %d sessions of %s as %s\n", res.Approved, args[0], who.Name)
			for reason, n := range res.Skipped {
				fmt.Fprintf(a.out, "  skipped %d: %s\n", n, reason)
			}
			return nil
		},
	}
	cmd.AddCommand(start, list, show, approve)
	return cmd
}
