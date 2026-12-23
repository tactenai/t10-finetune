package main

import (
	"context"
	"fmt"
	"strings"
	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/workspace"
	"time"

	"github.com/spf13/cobra"

	"t10-finetune/internal/runs"
)

func runOpts(cmd *cobra.Command) runs.Options {
	dir, _ := cmd.Flags().GetString("runs-dir")
	root, _ := cmd.Flags().GetString("datasets")
	allowS, _ := cmd.Flags().GetBool("allow-sensitive")
	allowU, _ := cmd.Flags().GetBool("allow-unknown-cost")
	return runs.Options{RunsDir: dir, DatasetRoot: root, AllowSensitive: allowS, AllowUnknownCost: allowU, Project: project.Name}
}

// loadRun accepts a run id or a manifest path, refusing a run from another project.
func loadRun(dir, ref string) (*runs.Manifest, error) {
	var m *runs.Manifest
	var err error
	if strings.HasSuffix(ref, ".json") {
		m, err = runs.LoadFile(ref)
	} else {
		m, err = runs.Load(dir, ref)
	}
	if err != nil {
		return nil, err
	}
	if err := workspace.CheckProject("run", m.RunID, m.Project, project.Name); err != nil {
		return nil, err
	}
	return m, nil
}

func newRunCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "run", Short: "Submit and manage fine-tuning runs"}
	cmd.PersistentFlags().String("runs-dir", artifacts.Runs.Rel(), "where run manifests live")
	cmd.PersistentFlags().String("datasets", artifacts.Datasets.Rel(), "where dataset versions live")

	submitFlags := func(c *cobra.Command) {
		c.Flags().Bool("yes", false, "confirm the billed job without asking")
		c.Flags().Bool("allow-sensitive", false, "upload even if secrets or personal data were found")
		c.Flags().Bool("allow-unknown-cost", false, "submit even if the provider gives no cost estimate")
	}

	submit := &cobra.Command{
		Use:   "submit CONFIG.yaml",
		Short: "Check, estimate, confirm, upload and start a fine-tuning job",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in := ops.SubmitInput{Config: args[0]}
			return asCLIJob(cmd, "run.submit", in, func(ctx context.Context, e *ops.Env) (any, error) { return ops.SubmitRun(ctx, e, in) })
		},
	}
	submitFlags(submit)

	resubmit := &cobra.Command{
		Use:   "resubmit RUN-ID|MANIFEST.json",
		Short: "Run again with exactly the same config, dataset version and seed",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in := ops.SubmitInput{From: args[0]}
			return asCLIJob(cmd, "run.resubmit", in, func(ctx context.Context, e *ops.Env) (any, error) { return ops.SubmitRun(ctx, e, in) })
		},
	}
	submitFlags(resubmit)

	var watch bool
	var interval time.Duration
	status := &cobra.Command{
		Use:   "status RUN-ID",
		Short: "Poll the provider and update the run manifest",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e := cliEnv(cmd)
			for {
				m, err := ops.RefreshRun(cmd.Context(), e, args[0])
				if err != nil || m.Job.Status.Terminal() || !watch {
					return err
				}
				select {
				case <-cmd.Context().Done():
					return cmd.Context().Err()
				case <-time.After(interval):
				}
			}
		},
	}
	status.Flags().BoolVar(&watch, "watch", false, "keep polling until the job finishes")
	status.Flags().DurationVar(&interval, "interval", 30*time.Second, "poll interval with --watch")

	cancel := &cobra.Command{
		Use:   "cancel RUN-ID",
		Short: "Cancel the provider job",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return asCLIJob(cmd, "run.cancel", map[string]string{"run_id": args[0]}, func(ctx context.Context, e *ops.Env) (any, error) { return ops.CancelRun(ctx, e, args[0]) })
		},
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "List runs, newest first",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ms, err := runs.List(runOpts(cmd).RunsDir)
			if err != nil {
				return err
			}
			for _, m := range ms {
				fmt.Fprintf(cmd.OutOrStdout(), "%s  %-10s %-20s %s  dataset %s  %s\n", m.RunID, m.Job.Status, m.Config.Name, m.Provider, short(m.DatasetVersion), m.SubmittedAt.Format("2006-01-02 15:04"))
			}
			if len(ms) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no runs yet")
			}
			return nil
		},
	}

	cmd.AddCommand(submit, resubmit, status, cancel, list)
	return cmd
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
