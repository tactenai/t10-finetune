package main

import (
	"fmt"
	"path/filepath"
	"t10-finetune/internal/artifacts"

	"github.com/spf13/cobra"

	"t10-finetune/internal/eval"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/runs"
)

func newEvalCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "eval", Short: "Evaluate a run against its base model and apply the promotion gate"}
	cmd.PersistentFlags().String("runs-dir", artifacts.Runs.Rel(), "where run manifests live")
	cmd.PersistentFlags().String("datasets", artifacts.Datasets.Rel(), "where dataset versions live")

	var tunedURL, tunedModel, keyEnv string
	run := &cobra.Command{
		Use:   "run RUN-ID",
		Short: "Score base and tuned models on the held-out test split and the sanity set",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			_, err = ops.EvalRun(cmd.Context(), a.env(cmd), ops.EvalInput{RunID: args[0], Endpoint: tunedURL, TunedModel: tunedModel, KeyEnv: keyEnv})
			return err
		},
	}
	run.Flags().StringVar(&tunedURL, "endpoint", "", "OpenAI-compatible endpoint serving both models (default: the provider's)")
	run.Flags().StringVar(&tunedModel, "tuned-model", "", "tuned model id at the endpoint (default: the run's result)")
	run.Flags().StringVar(&keyEnv, "key-env", "", "environment variable with the endpoint key")
	addSpendFlags(run)

	var metricsFile string
	recompute := &cobra.Command{
		Use:   "recompute RUN-ID",
		Short: "Re-score saved outputs (e.g. with a new metric) without calling the evaluated models",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			dir, _ := cmd.Flags().GetString("runs-dir")
			m, err := loadRun(dir, args[0])
			if err != nil {
				return err
			}
			c := m.Config.Eval
			gate := m.Config.Gate
			if metricsFile != "" {
				rc, err := runs.LoadConfig(metricsFile)
				if err != nil {
					return err
				}
				c, gate = rc.Eval, rc.Gate
			}
			var judge *llm.Client
			for _, mc := range c.Metrics {
				if mc.Type == "judge" {
					if judge, err = clientFromFlags(cmd, a, "judge"); err != nil {
						return err
					}
				}
			}
			res, _, err := eval.Recompute(cmd.Context(), filepath.Join(dir, m.RunID, "eval", "outputs.jsonl"), c, judge)
			if err != nil {
				return err
			}
			res.RunID = m.RunID
			if c.Mode == "rollout" {
				rollDir := filepath.Join(dir, m.RunID, "eval", "rollouts")
				recs, err := eval.LoadRollouts(rollDir)
				if err != nil {
					return err
				}
				ag := eval.SummarizeRollouts(recs)
				ag.Dir = rollDir
				tasks := map[string]bool{}
				for _, r := range recs {
					tasks[r.Task] = true
					ag.Attempts = max(ag.Attempts, r.Attempt)
				}
				ag.Tasks = len(tasks)
				res.Agent = &ag
			}
			if c.Mode == "extraction" {
				x, err := ops.RecomputeExtraction(cmd.Context(), a.env(cmd), dir, m, c)
				if err != nil {
					return err
				}
				res.Extraction = x
				if prev, err := eval.LoadResults(filepath.Join(dir, m.RunID, "eval")); err == nil {
					res.BaseModel, res.TunedModel = prev.BaseModel, prev.TunedModel
				}
			}
			d := eval.Decide(res, gate)
			res.Decision = &d
			ops.PrintResults(a.out, res)
			return nil
		},
	}
	recompute.Flags().StringVar(&metricsFile, "config", "", "run config whose eval/gate sections to use instead of the run's own")
	addSpendFlags(recompute)

	var metric string
	var threshold float64
	feedback := &cobra.Command{
		Use:   "feedback RUN-ID",
		Short: "Send failing test cases to curation as generation seeds (never trainable themselves)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			dir, _ := cmd.Flags().GetString("runs-dir")
			m, err := loadRun(dir, args[0])
			if err != nil {
				return err
			}
			if metric == "" {
				metric = m.Config.Gate.Metric
			}
			outs, err := eval.LoadOutputs(filepath.Join(dir, m.RunID, "eval", "outputs.jsonl"))
			if err != nil {
				return err
			}
			ids, err := eval.Feedback(cmd.Context(), a.store, outs, metric, threshold, m.RunID, m.DatasetVersion)
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "added %d failing cases as seed drafts (flagged so they can't be trained on)\n", len(ids))
			if len(ids) > 0 {
				fmt.Fprintf(a.out, "generate new examples from them: ft source generate seeds --seeds %s -n 20\n", joinIDs(ids))
			}
			return nil
		},
	}
	feedback.Flags().StringVar(&metric, "metric", "", "metric that defines failure (default: the gate metric)")
	feedback.Flags().Float64Var(&threshold, "below", 0.5, "a case fails when the tuned score is below this")

	cmd.AddCommand(run, recompute, feedback)
	return cmd
}

func joinIDs(ids []string) string {
	s := ""
	for i, id := range ids {
		if i > 0 {
			s += ","
		}
		s += id
	}
	return s
}
