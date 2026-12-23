package main

import (
	"context"
	"fmt"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/ops"

	"github.com/spf13/cobra"

	"t10-finetune/internal/quality"
)

func loadQualityConfig(path string) (quality.Config, error) { return loadQualityConfigIn("", path) }

// loadQualityConfigIn reads a project's quality settings (harness.LoadQualityConfig).
func loadQualityConfigIn(dir, path string) (quality.Config, error) {
	return harness.LoadQualityConfig(dir, path)
}

func newQualityCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "quality", Short: "Run automatic quality checks and reports"}
	cmd.PersistentFlags().String("config", "configs/quality.yaml", "quality settings")

	var noJudge, rescore bool
	run := &cobra.Command{
		Use:   "run",
		Short: "Dedup, rule filters, decontamination and judge scoring, then queue clean records for review",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			path, _ := cmd.Flags().GetString("config")
			in := ops.QualityInput{Config: path, NoJudge: noJudge, Rescore: rescore}
			return a.asJob(cmd, "quality.run", in, func(ctx context.Context, e *ops.Env) (any, error) { return nil, ops.QualityRun(ctx, e, in) })
		},
	}
	run.Flags().BoolVar(&noJudge, "no-judge", false, "skip model scoring")
	run.Flags().BoolVar(&rescore, "rescore", false, "score again even if already scored under this rubric")
	addSpendFlags(run)

	var asJSON bool
	report := &cobra.Command{
		Use:   "report",
		Short: "Counts by state, origin and flag; score distribution; coverage; audit rejection rate",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			path, _ := cmd.Flags().GetString("config")
			cfg, err := loadQualityConfig(path)
			if err != nil {
				return err
			}
			rep, err := quality.BuildReport(cmd.Context(), a.store, cfg)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(a.out, rep)
			}
			rep.Print(a.out)
			return nil
		},
	}
	report.Flags().BoolVar(&asJSON, "json", false, "print JSON")

	restore := &cobra.Command{
		Use:   "restore RECORD-ID KIND NAME",
		Short: "Override a rule or duplicate flag (e.g. restore r_123 rule refusal)",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			who, err := a.cfg.reviewer()
			if err != nil {
				return err
			}
			if err := quality.Restore(cmd.Context(), a.store, who, args[0], args[1], args[2]); err != nil {
				return err
			}
			fmt.Fprintf(a.out, "restored %s:%s on %s\n", args[1], args[2], args[0])
			return nil
		},
	}
	cmd.AddCommand(run, report, restore, newCrossCheckCmd())
	return cmd
}
