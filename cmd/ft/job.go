package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/jobs"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/ops"
)

// Job-kind commands (generation, quality, cross-check, agent bulk, eval, rounds, runs) record
// what they do as jobs in the project's store, beside the jobs `review serve` runs: a command
// is refused while a job changes the same thing, its output also goes to the job's log, and
// `ft job cancel` (or the app's cancel button) stops it at its next item.

// cliJobHeartbeat is how often a command's job reports and checks for cancel (tests shorten it).
var cliJobHeartbeat = 10 * time.Second

// jobStarter is who a command's job is recorded as started by: the configured reviewer
// (ft.local.yaml or FT_REVIEWER), or the OS user.
func jobStarter(a *app) curation.Author {
	if name := strings.TrimSpace(a.cfg.Reviewer); name != "" {
		return curation.Author{Name: name, Kind: curation.Human}
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return curation.Author{Name: u.Username, Kind: curation.Human}
	}
	return curation.Author{Name: "unknown", Kind: curation.Human}
}

// asJob runs op as a job of kind with inputs, recorded as running by this process: refused,
// naming the other job, when one changes the same thing; heartbeating; stopped when cancelled.
// It prints as the command always has, and the job's log gets the same lines.
func (a *app) asJob(cmd *cobra.Command, kind string, inputs any, op func(ctx context.Context, e *ops.Env) (any, error)) error {
	in, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	j, err := a.store.StartJob(ctx, kind, jobs.LockFor(kind, in), json.RawMessage(in), jobStarter(a), fmt.Sprintf("cli:%s:%d", host, os.Getpid()))
	if err != nil {
		if errors.Is(err, curation.ErrJobConflict) {
			return fmt.Errorf("%w; wait for it, or stop it with `ft job cancel`", err)
		}
		return err
	}
	r := jobs.Runner{Store: a.store, Heartbeat: cliJobHeartbeat}
	err = r.Run(ctx, j, func(ctx context.Context, log *jobs.Log, spent func(float64)) (any, curation.JobEstimate, error) {
		e := a.env(cmd)
		e.Out = io.MultiWriter(a.out, log)
		e.Progress, e.Spent = log.Progress, spent
		client := e.Client
		e.Client = func(role string) (*llm.Client, error) {
			c, err := client(role)
			if err != nil {
				return nil, err
			}
			record := c.Record
			c.Record = func(purpose string, res llm.Result) {
				if record != nil {
					record(purpose, res)
				}
				spent(res.CostUSD)
			}
			return c, nil
		}
		result, err := op(ctx, e)
		return result, curation.JobEstimate{}, err
	}, nil)
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("job %s was cancelled; what it made before stopping is kept", j.ID)
	}
	return err
}

// asCLIJob is asJob for a command that doesn't otherwise open the project's store.
func asCLIJob(cmd *cobra.Command, kind string, inputs any, op func(ctx context.Context, e *ops.Env) (any, error)) error {
	a, err := openApp(cmd)
	if err != nil {
		return err
	}
	return a.asJob(cmd, kind, inputs, op)
}

func newJobCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "job", Short: "List, show and cancel the project's jobs (from the CLI and the review app)"}
	var limit int
	list := &cobra.Command{
		Use: "list", Short: "List the project's jobs, newest first", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			// Jobs whose process is gone show as interrupted, not running.
			if _, err := a.store.SweepJobs(cmd.Context(), time.Minute); err != nil {
				return err
			}
			js, err := a.store.Jobs(cmd.Context(), limit)
			if err != nil {
				return err
			}
			if len(js) == 0 {
				fmt.Fprintln(a.out, "no jobs")
				return nil
			}
			w := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tKIND\tSTATE\tSTARTED BY\tCREATED\tCOST\tPROGRESS")
			for _, j := range js {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t$%.4f\t%s\n", j.ID, j.Kind, j.State, j.StartedBy, j.CreatedAt.Local().Format("2006-01-02 15:04"), j.CostUSD, oneLine(j.Progress, 60))
			}
			return w.Flush()
		},
	}
	list.Flags().IntVar(&limit, "limit", 50, "most jobs to list")
	show := &cobra.Command{
		Use: "show JOB-ID", Short: "Show a job: inputs, state, cost, result and log", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			j, err := a.store.Job(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "job %s: %s\nstate: %s\nstarted by: %s\n", j.ID, j.Kind, j.State, j.StartedBy)
			if j.Worker != "" {
				fmt.Fprintf(a.out, "run by: %s\n", j.Worker)
			}
			fmt.Fprintf(a.out, "created: %s\n", j.CreatedAt.Local().Format(time.RFC3339))
			if !j.FinishedAt.IsZero() {
				fmt.Fprintf(a.out, "finished: %s\n", j.FinishedAt.Local().Format(time.RFC3339))
			}
			fmt.Fprintf(a.out, "inputs: %s\ncost: $%.4f\n", j.Inputs, j.CostUSD)
			if j.Progress != "" {
				fmt.Fprintf(a.out, "progress: %s\n", j.Progress)
			}
			if j.CancelRequested && j.State == curation.JobRunning {
				fmt.Fprintln(a.out, "cancel requested: it stops at its next item")
			}
			if len(j.Result) > 0 && string(j.Result) != "null" {
				fmt.Fprintf(a.out, "result: %s\n", j.Result)
			}
			if j.Error != "" {
				fmt.Fprintf(a.out, "error: %s\n", j.Error)
			}
			if j.Log != "" {
				fmt.Fprintf(a.out, "log:\n%s", j.Log)
				if !strings.HasSuffix(j.Log, "\n") {
					fmt.Fprintln(a.out)
				}
			}
			return nil
		},
	}
	cancel := &cobra.Command{
		Use: "cancel JOB-ID", Short: "Cancel a job: a queued one at once, a running one at its next item", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			if err := a.store.CancelJob(cmd.Context(), args[0]); err != nil {
				return err
			}
			j, err := a.store.Job(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if j.State == curation.JobRunning {
				fmt.Fprintf(a.out, "asked job %s (%s) to stop; it stops at its next item and keeps what it made\n", j.ID, j.Kind)
			} else {
				fmt.Fprintf(a.out, "cancelled job %s (%s)\n", j.ID, j.Kind)
			}
			return nil
		},
	}
	cmd.AddCommand(list, show, cancel)
	return cmd
}

// oneLine is s on one line, cut to n characters.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
