package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/sales"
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
			qc, err := loadQualityConfig(cfgPath)
			if err != nil {
				return err
			}
			env := harness.NewSalesEnv(qc)
			recs, err := a.store.List(cmd.Context(), curation.Filter{States: []curation.State{curation.StateDraft, curation.StateNeedsReview}})
			if err != nil {
				return err
			}
			var todo []*curation.Record
			for _, r := range recs {
				if r.Provenance.Pack != "" && r.Provenance.Labeler == "code" {
					todo = append(todo, r)
				}
			}
			fake, _ := cmd.Flags().GetBool("fake")
			var client *llm.Client
			if !fake {
				if client, err = clientFromFlags(cmd, a, "judge"); err != nil {
					return err
				}
				if err := a.confirmCost(cmd, fmt.Sprintf("cross-check %d records", len(todo)), client.EstimateJob(len(todo), 6000), client.Budget.LimitUSD); err != nil {
					return err
				}
			}
			agree, disagree, skipped := 0, 0, 0
			for _, r := range todo {
				p, snap, err := env.Snapshot(r)
				if err != nil {
					return fmt.Errorf("%s: %w", r.ID, err)
				}
				var sys, user string
				var args json.RawMessage
				for _, m := range r.Messages {
					switch {
					case m.Role == "system":
						sys = m.Content
					case m.Role == "user":
						user = m.Content
					case len(m.ToolCalls) > 0:
						args = m.ToolCalls[0].Arguments
					}
				}
				_, utt, err := sales.ParseUserMessage(user)
				if err != nil {
					skipped++
					continue
				}
				var label, blind sales.Label
				json.Unmarshal(args, &label)
				if client == nil {
					blind = sales.BlindExtract(p, snap, utt)
				} else {
					res, err := client.RunMessages(cmd.Context(), "cross-check", "sales-crosscheck@1", []llm.Message{{Role: "system", Content: sys + sales.LabelInstruction}, {Role: "user", Content: user}})
					if err != nil {
						if isBudget(err) {
							fmt.Fprintf(a.out, "stopped early: %v\n", err)
							break
						}
						return err
					}
					raw, err := sales.ParseArgs(res.Text)
					if err != nil {
						skipped++
						continue
					}
					json.Unmarshal(raw, &blind)
				}
				if err := a.store.ClearRecordSignals(cmd.Context(), r.ID, curation.SignalPriority); err != nil {
					return err
				}
				if d := sales.Disagreement(label, blind); d != "" {
					disagree++
					if err := a.store.PutSignal(cmd.Context(), curation.Signal{RecordID: r.ID, Kind: curation.SignalPriority, Name: sales.FlagCrossCheck, Detail: d}); err != nil {
						return err
					}
				} else {
					agree++
				}
			}
			model := "offline keyword extractor"
			if client != nil {
				model = client.Model.Name()
			}
			fmt.Fprintf(a.out, "cross-checked %d records with %s: %d agree, %d disagree (flagged %s, reviewed first), %d skipped\n", agree+disagree, model, agree, disagree, sales.FlagCrossCheck, skipped)
			return nil
		},
	}
	c.Flags().BoolVar(&salesOnly, "sales", false, "check sales extraction records")
	addSpendFlags(c)
	return c
}

func isBudget(err error) bool { return errors.Is(err, llm.ErrBudgetExhausted) }
