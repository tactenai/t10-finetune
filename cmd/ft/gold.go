package main

import (
	"github.com/spf13/cobra"

	"t10-finetune/internal/ops"
)

// newGoldCmd is `ft data gold`: per-pack gold sets for evaluating the extractor.
func newGoldCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "gold", Short: "Per-pack gold sets of sales extraction examples (docs/sales.md)"}
	var packID string
	var recordIDs []string
	export := &cobra.Command{
		Use:   "export",
		Short: "Write approved records from evaluation worlds as gold files, one per pack version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			_, err = ops.GoldExport(cmd.Context(), a.env(cmd), ops.GoldExportInput{Pack: packID, RecordIDs: recordIDs}, project.Rel)
			return err
		},
	}
	export.Flags().StringVar(&packID, "pack", "", "only this pack")
	export.Flags().StringSliceVar(&recordIDs, "record", nil, "export only these records (each must be an approved record from an evaluation world)")

	check := &cobra.Command{
		Use:   "check FILE...",
		Short: "Check gold files (exported or written by experts) against their worlds with the label checks",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := ops.GoldCheck(cliEnv(cmd), args)
			return err
		},
	}
	cmd.AddCommand(export, check)
	return cmd
}
