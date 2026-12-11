package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/sales"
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
			qc, err := loadQualityConfig(defaultQualityConfig)
			if err != nil {
				return err
			}
			if qc.Extraction.Gold == "" {
				return fmt.Errorf("this project has no gold directory (extraction.gold in %s)", defaultQualityConfig)
			}
			env := harness.NewSalesEnv(qc)
			var recs []*curation.Record
			if len(recordIDs) > 0 {
				if recs, err = a.store.List(cmd.Context(), curation.Filter{IDs: recordIDs}); err != nil {
					return err
				}
				var bad []string
				for _, r := range recs {
					switch {
					case r.Provenance.World == "":
						bad = append(bad, r.ID+" is not a sales extraction record")
					case sales.SplitOfWorld(r.Provenance.World) != sales.SplitEval:
						bad = append(bad, fmt.Sprintf("%s comes from training world %s; gold items come only from evaluation worlds", r.ID, r.Provenance.World))
					case r.State != curation.StateApproved:
						bad = append(bad, fmt.Sprintf("%s is %s, not approved", r.ID, r.State))
					}
				}
				if len(recs) != len(recordIDs) {
					bad = append(bad, fmt.Sprintf("found %d of %d records", len(recs), len(recordIDs)))
				}
				if len(bad) > 0 {
					return fmt.Errorf("gold export refused:\n  %s", strings.Join(bad, "\n  "))
				}
			} else {
				all, err := a.store.List(cmd.Context(), curation.Filter{States: []curation.State{curation.StateApproved}})
				if err != nil {
					return err
				}
				for _, r := range all {
					if sales.SplitOfWorld(r.Provenance.World) == sales.SplitEval && (packID == "" || r.Provenance.Pack == packID) {
						recs = append(recs, r)
					}
				}
			}
			byPack := map[string][]sales.GoldItem{}
			for _, r := range recs {
				it, err := goldItem(env, r)
				if err != nil {
					return fmt.Errorf("%s: %w", r.ID, err)
				}
				key := sales.GoldFileName(it.Pack, it.PackVersion)
				byPack[key] = append(byPack[key], it)
			}
			if len(byPack) == 0 {
				fmt.Fprintln(a.out, "no approved records from evaluation worlds yet: generate from an eval world, review, then export")
				return nil
			}
			if err := os.MkdirAll(qc.Extraction.Gold, 0o755); err != nil {
				return err
			}
			var names []string
			for k := range byPack {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, name := range names {
				items := byPack[name]
				path := filepath.Join(qc.Extraction.Gold, name)
				if err := os.WriteFile(path, sales.EncodeGold(items), 0o644); err != nil {
					return err
				}
				evalPath := filepath.Join(qc.Extraction.Gold, sales.EvalFileName(items[0].Pack, items[0].PackVersion))
				if err := os.WriteFile(evalPath, sales.EncodeEvalSet(items), 0o644); err != nil {
					return err
				}
				fmt.Fprintf(a.out, "%s: %d gold items (contamination set %s)\n", project.Rel(path), len(items), project.Rel(evalPath))
			}
			fmt.Fprintln(a.out, "run `ft quality run` so training records that copy a gold utterance are flagged eval_overlap")
			return nil
		},
	}
	export.Flags().StringVar(&packID, "pack", "", "only this pack")
	export.Flags().StringSliceVar(&recordIDs, "record", nil, "export only these records (each must be an approved record from an evaluation world)")

	check := &cobra.Command{
		Use:   "check FILE...",
		Short: "Check gold files (exported or written by experts) against their worlds with the label checks",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			qc, err := loadQualityConfig(defaultQualityConfig)
			if err != nil {
				return err
			}
			env := harness.NewSalesEnv(qc)
			var failures []string
			total := 0
			for _, path := range args {
				items, err := sales.LoadGold(path)
				if err != nil {
					return err
				}
				for _, it := range items {
					total++
					p, err := env.Pack(it.Pack, it.PackVersion)
					if err != nil {
						failures = append(failures, fmt.Sprintf("%s item %s: %v", path, it.ID, err))
						continue
					}
					w, err := env.World(it.World)
					if err != nil {
						failures = append(failures, fmt.Sprintf("%s item %s: %v", path, it.ID, err))
						continue
					}
					if sales.SplitOfWorld(w.ID) != sales.SplitEval {
						failures = append(failures, fmt.Sprintf("%s item %s: world %s is a training world", path, it.ID, w.ID))
					}
					for _, pr := range sales.CheckGoldItem(p, w, it) {
						failures = append(failures, fmt.Sprintf("%s item %s: %s", path, it.ID, pr))
					}
				}
			}
			if len(failures) > 0 {
				return fmt.Errorf("%d problems in %d gold items:\n  %s", len(failures), total, strings.Join(failures, "\n  "))
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%d gold items pass the label checks\n", total)
			return nil
		},
	}
	cmd.AddCommand(export, check)
	return cmd
}

// goldItem turns an approved extraction record into a gold item. The expected answer is the
// record's approved label (a reviewer's edit included).
func goldItem(env *harness.SalesEnv, r *curation.Record) (sales.GoldItem, error) {
	pv := r.Provenance
	it := sales.GoldItem{ID: r.ID, Pack: pv.Pack, PackVersion: pv.PackVersion, World: pv.World, AsOf: pv.AsOf, Source: r.ID}
	for _, m := range r.Messages {
		switch {
		case m.Role == "user":
			at, utt, err := sales.ParseUserMessage(m.Content)
			if err != nil {
				return it, err
			}
			it.Utterance, it.RecordedAt = utt, at.Format("2006-01-02T15:04:05Z07:00")
		case len(m.ToolCalls) == 1:
			if err := json.Unmarshal(m.ToolCalls[0].Arguments, &it.Expected); err != nil {
				return it, err
			}
		}
	}
	if pv.TaskID != "" {
		t, ok, err := env.Task(pv.TaskID)
		if err != nil {
			return it, err
		}
		if ok {
			var args harness.ExtractionArgs
			if err := json.Unmarshal(t.VerifierArgs, &args); err != nil {
				return it, err
			}
			it.Scope, it.Ambiguous, it.Dates = args.Scope, args.Expected.Ambiguous, args.Expected.Dates
		}
	}
	return it, nil
}
