package main

import (
	"context"
	"github.com/spf13/cobra"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/sales"
)

func newSalesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "sales", Short: "Company packs, intents and synthetic worlds for the sales extractor (docs/sales.md)"}

	intents := &cobra.Command{
		Use:   "intents",
		Short: "List the 12 capture intents with their default risk tiers (the same for every pack)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return ops.PrintIntents(cmd.OutOrStdout())
		},
	}

	pack := &cobra.Command{Use: "pack", Short: "Check company packs"}
	check := &cobra.Command{
		Use:   "check FILE...",
		Short: "Validate pack files and report what they define",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e := cliEnv(cmd)
			// With a store, a pack changed under a version already used is refused too.
			if s, err := curation.OpenProject("data/curation.db", project.Name); err == nil {
				defer s.Close()
				e.Store = s
			}
			_, err := ops.PackCheck(cmd.Context(), e, args)
			return err
		},
	}
	pack.AddCommand(check)

	var in ops.WorldInput
	world := &cobra.Command{
		Use:   "world",
		Short: "Generate a seeded synthetic world (accounts, deals, people, ledger) for a pack",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := ops.GenerateWorld(cliEnv(cmd), in, project.Rel)
			return err
		},
	}
	world.Flags().StringVar(&in.Pack, "pack", "", "pack id (from extraction.packs)")
	world.Flags().Int64Var(&in.Seed, "seed", 1, "seed: the same pack, seed and split give the same world")
	world.Flags().StringVar(&in.Split, "split", sales.SplitTrain, "train (training data) or eval (gold sets only)")
	world.Flags().StringVar(&in.Out, "out", "", "output file (default <extraction.worlds>/<split>-<pack>-<seed>.json)")
	world.Flags().StringVar(&in.Start, "start", "", "first day of the history, YYYY-MM-DD (default 2026-10-12)")
	world.Flags().IntVar(&in.Days, "days", 0, "days of history (default 56)")
	world.Flags().IntVar(&in.Accounts, "accounts", 0, "accounts (default 8)")
	world.Flags().IntVar(&in.Collisions, "collisions", 0, "people sharing a surname and title at different accounts (default 2)")
	world.MarkFlagRequired("pack")

	cmd.AddCommand(intents, pack, world)
	return cmd
}

// newExtractionGenerateCmd is `ft source generate extraction`.
func newExtractionGenerateCmd() *cobra.Command {
	var worldID, mode string
	var n, batch int
	c := &cobra.Command{
		Use:   "extraction",
		Short: "Generate sales extraction records from a synthetic world (scenario-first or teacher-labelled)",
		Long: `Scenario-first (default): code draws scenarios from the world as of a moment (intents,
targets, deliberate ambiguity, relative dates) and builds each label; the teacher only
writes the rep's sentence and marks the evidence. Teacher-labelled: the teacher writes a
free-form sentence and its label; those records get structure checks only.
With --fake, template sentences stand in for the teacher: no keys, no cost.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			fake, _ := cmd.Flags().GetBool("fake")
			in := ops.ExtractionInput{World: worldID, N: n, Mode: mode, Batch: batch, Fake: fake}
			err = a.asJob(cmd, "source.generate.extraction", in, func(ctx context.Context, e *ops.Env) (any, error) {
				return ops.GenerateExtraction(ctx, e, in, project.Rel)
			})
			return err
		},
	}
	c.Flags().StringVar(&worldID, "world", "", "world id, e.g. train-c74111-1 (from `ft sales world`)")
	c.Flags().IntVarP(&n, "n", "n", 20, "records to generate")
	c.Flags().StringVar(&mode, "mode", "scenario", "scenario (code-built labels) or teacher-labelled")
	c.Flags().IntVar(&batch, "batch", 5, "scenarios per teacher call")
	c.MarkFlagRequired("world")
	addSpendFlags(c)
	return c
}
