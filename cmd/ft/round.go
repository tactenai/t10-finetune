package main

import (
	"crypto/sha256"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/llm"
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
			who, err := a.cfg.reviewer()
			if err != nil {
				return err
			}
			if tasksPath == "" {
				return fmt.Errorf("--tasks is required")
			}
			tasks, err := harness.LoadTasks(tasksPath)
			if err != nil {
				return err
			}
			b, _ := os.ReadFile(tasksPath)
			ref := fmt.Sprintf("%s@%x", tasksPath, sha256.Sum256(b))[:len(tasksPath)+13]
			qc, err := loadQualityConfig(defaultQualityConfig)
			if err != nil {
				return err
			}
			sandboxes, err := harness.LoadSandboxes(qc.Sandboxes)
			if err != nil {
				return err
			}
			fake, _ := cmd.Flags().GetBool("fake")
			limit, _ := cmd.Flags().GetFloat64("spend-limit")
			var model harness.Model
			var budget *llm.Budget
			switch {
			case fake:
				model = harness.DryRun{}
			case runID != "":
				dir, _ := cmd.Flags().GetString("runs-dir")
				m, err := loadRun(dir, runID)
				if err != nil {
					return err
				}
				budget = &llm.Budget{LimitUSD: limit}
				_, tuned, err := ops.AgentModels(cliEnv(cmd), m, "", "", "", budget)
				if err != nil {
					return err
				}
				model = tuned
			default:
				if model, budget, err = a.cfg.agentModel("agent", false, limit); err != nil {
					return err
				}
			}
			n := 0
			for _, t := range tasks {
				if t.Split != "test" {
					n++
				}
			}
			if n == 0 {
				return fmt.Errorf("%s has no training tasks (every task has split test)", tasksPath)
			}
			if !fake {
				cap := limit
				if budget != nil {
					cap = budget.LimitUSD
				}
				if err := a.confirmCost(cmd, fmt.Sprintf("round: %d tasks × %d attempts with %s", n, max(attempts, 1), model.Name()), cap, cap); err != nil {
					return err
				}
			}
			rep, err := harness.RunRound(cmd.Context(), a.store, harness.RoundOptions{Model: model, Tasks: tasks, TaskSetRef: ref,
				Sandboxes: sandboxes, Attempts: attempts, Limits: limits, Quality: qc, Harness: harnessName, Audit: audit, Created: who})
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "round %s (%s): %d sessions from %s — %d passed, %d failed, %d unverified; spent $%.4f\n",
				rep.Round.ID, rep.Round.Status, rep.Sessions, model.Name(), rep.Passed, rep.Failed, rep.Unverified, rep.SpendUSD)
			if rep.Stopped != "" {
				fmt.Fprintf(a.out, "stopped early: %s (kept what it made)\n", rep.Stopped)
			}
			fmt.Fprintf(a.out, "%d verified sessions queued for review; %d drawn for the audit. Decide those first, then `ft round approve %s`.\n", rep.Queued, rep.Audit, rep.Round.ID)
			return nil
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
