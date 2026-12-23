package main

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"t10-finetune/internal/ops"
)

// newCrossCheckCmd is `ft quality cross-check --sales`: a second model extracts each
// scenario-first record's utterance without seeing its label; disagreements go to the front
// of the review queue (a priority flag, not a blocking one: the model can be wrong).
func newCrossCheckCmd() *cobra.Command {
	var salesOnly bool
	c := &cobra.Command{
		Use:   "cross-check",
		Short: "Blind re-extraction of sales records by a second model; disagreements are reviewed first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !salesOnly {
				return fmt.Errorf("cross-check supports sales extraction records only: pass --sales")
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			cfgPath, _ := cmd.Flags().GetString("config")
			fake, _ := cmd.Flags().GetBool("fake")
			in := ops.CrossCheckInput{Config: cfgPath, Fake: fake}
			err = a.asJob(cmd, "quality.cross-check", in, func(ctx context.Context, e *ops.Env) (any, error) { return ops.CrossCheck(ctx, e, in) })
			return err
		},
	}
	c.Flags().BoolVar(&salesOnly, "sales", false, "check sales extraction records")
	addSpendFlags(c)
	return c
}
