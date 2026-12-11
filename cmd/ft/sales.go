package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/sales"
	"t10-finetune/internal/sourcing"
)

func newSalesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "sales", Short: "Company packs, intents and synthetic worlds for the sales extractor (docs/sales.md)"}

	intents := &cobra.Command{
		Use:   "intents",
		Short: "List the 12 capture intents with their default risk tiers (the same for every pack)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "INTENT\tTIER\tEXAMPLE")
			for _, in := range sales.Intents {
				fmt.Fprintf(w, "%s\t%s\t%s\n", in.Name, in.Tier, in.Example)
			}
			return w.Flush()
		},
	}

	pack := &cobra.Command{Use: "pack", Short: "Check company packs"}
	check := &cobra.Command{
		Use:   "check FILE...",
		Short: "Validate pack files and report what they define",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var failed []string
			for _, path := range args {
				p, err := sales.LoadPack(path)
				if err != nil {
					fmt.Fprintf(cmd.OutOrStdout(), "FAIL %v\n", err)
					failed = append(failed, path)
					continue
				}
				fmt.Fprintf(cmd.OutOrStdout(), "ok   %s: %s\n", path, p.Summary())
				if ex := p.Excluded(); len(ex) > 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "     held out of training: %s\n", strings.Join(ex, ", "))
				}
				if s, err := curation.OpenProject("data/curation.db", project.Name); err == nil {
					if h, _ := s.PackHash(cmd.Context(), p.ID, p.Version); h != "" && h != p.Hash() {
						err = fmt.Errorf("pack %s version %d: %w: its content hash is %s, but records were made under version %d with hash %s", p.ID, p.Version, curation.ErrPackChanged, p.Hash(), p.Version, h)
						fmt.Fprintf(cmd.OutOrStdout(), "FAIL %v\n", err)
						failed = append(failed, path)
					}
					s.Close()
				}
			}
			if len(failed) > 0 {
				return fmt.Errorf("%d of %d packs failed", len(failed), len(args))
			}
			return nil
		},
	}
	pack.AddCommand(check)

	var wo sales.WorldOptions
	var packID, out, start string
	world := &cobra.Command{
		Use:   "world",
		Short: "Generate a seeded synthetic world (accounts, deals, people, ledger) for a pack",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			qc, err := loadQualityConfig(defaultQualityConfig)
			if err != nil {
				return err
			}
			env := harness.NewSalesEnv(qc)
			if qc.Extraction.Packs == "" {
				return fmt.Errorf("this project has no sales packs (extraction.packs in %s)", defaultQualityConfig)
			}
			p, err := env.Pack(packID, 0)
			if err != nil {
				return err
			}
			if start != "" {
				if wo.Start, err = time.ParseInLocation("2006-01-02", start, sales.CST); err != nil {
					return fmt.Errorf("--start: %w", err)
				}
			}
			w, err := sales.GenerateWorld(p, wo)
			if err != nil {
				return err
			}
			path := out
			if path == "" {
				path = filepath.Join(qc.Extraction.Worlds, w.ID+".json")
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, w.Encode(), 0o644); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "wrote %s\n%s", project.Rel(path), w.Summary())
			return nil
		},
	}
	world.Flags().StringVar(&packID, "pack", "", "pack id (from extraction.packs)")
	world.Flags().Int64Var(&wo.Seed, "seed", 1, "seed: the same pack, seed and split give the same world")
	world.Flags().StringVar(&wo.Split, "split", sales.SplitTrain, "train (training data) or eval (gold sets only)")
	world.Flags().StringVar(&out, "out", "", "output file (default <extraction.worlds>/<split>-<pack>-<seed>.json)")
	world.Flags().StringVar(&start, "start", "", "first day of the history, YYYY-MM-DD (default 2026-10-12)")
	world.Flags().IntVar(&wo.Days, "days", 0, "days of history (default 56)")
	world.Flags().IntVar(&wo.Accounts, "accounts", 0, "accounts (default 8)")
	world.Flags().IntVar(&wo.CallNameCollisions, "collisions", 0, "people sharing a surname and title at different accounts (default 2)")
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
			qc, err := loadQualityConfig(defaultQualityConfig)
			if err != nil {
				return err
			}
			env := harness.NewSalesEnv(qc)
			if qc.Extraction.Worlds == "" {
				return fmt.Errorf("this project has no sales settings (extraction in %s)", defaultQualityConfig)
			}
			w, err := env.World(worldID)
			if err != nil {
				return err
			}
			p, err := env.Pack(w.Pack, w.PackVersion)
			if err != nil {
				return err
			}
			sbs, err := harness.LoadSandboxes(qc.Sandboxes)
			if err != nil {
				return err
			}
			sb, ok := sbs["sales"]
			if !ok {
				return fmt.Errorf("%s has no sandbox named sales", qc.Sandboxes)
			}
			fake, _ := cmd.Flags().GetBool("fake")
			g := &sourcing.ExtractionGenerator{Store: a.store, Pack: p, World: w, WorldPath: env.WorldPath(w.ID), Sandbox: sb,
				TasksPath: filepath.Join(artifacts.Tasks.Rel(), w.ID+".jsonl"), Batch: batch}
			if g.Weights, err = coverageWeights(cmd.Context(), a.store, qc, p.ID); err != nil {
				return err
			}
			if !fake {
				c, err := clientFromFlags(cmd, a, "llm")
				if err != nil {
					return err
				}
				calls := (n + max(g.Batch, 1) - 1) / max(g.Batch, 1)
				if mode == "teacher-labelled" {
					calls = 2 * n
				}
				est := c.EstimateJob(calls, g.EstimatePromptChars())
				if err := a.confirmCost(cmd, fmt.Sprintf("generate %d extraction records from %s", n, w.ID), est, c.Budget.LimitUSD); err != nil {
					return err
				}
				g.Client = c
			}
			var rep *sourcing.ExtractionReport
			switch mode {
			case "scenario":
				rep, err = g.Scenarios(cmd.Context(), n)
			case "teacher-labelled":
				rep, err = g.TeacherLabelled(cmd.Context(), n)
			default:
				return fmt.Errorf("--mode is scenario or teacher-labelled")
			}
			if rep != nil {
				fmt.Fprintf(a.out, "%s: %d scenarios, created %d draft records, skipped %d unusable replies, spent $%.4f\n", w.ID, rep.Scenarios, len(rep.Created), rep.Skipped, rep.CostUSD)
				for _, why := range sortedReasons(rep.SkipReason) {
					fmt.Fprintf(a.out, "  skipped %d: %s\n", rep.SkipReason[why], why)
				}
				if rep.Stopped != "" {
					fmt.Fprintf(a.out, "stopped early: %s (records made so far are kept)\n", rep.Stopped)
				}
				if mode == "scenario" {
					fmt.Fprintf(a.out, "  scenarios appended to %s\n", project.Rel(g.TasksPath))
				}
			}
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

func sortedReasons(m map[string]int) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return m[out[i]] > m[out[j]] || m[out[i]] == m[out[j]] && out[i] < out[j] })
	return out
}

// coverageWeights raises intents whose coverage cells for this pack are short of target.
func coverageWeights(ctx context.Context, s *curation.Store, qc quality.Config, pack string) (map[string]float64, error) {
	if len(qc.Coverage) == 0 {
		return nil, nil
	}
	recs, err := s.List(ctx, curation.Filter{})
	if err != nil {
		return nil, err
	}
	have := map[string]int{}
	for _, r := range recs {
		if r.State != curation.StateRejected {
			have[r.Category]++
		}
	}
	w := map[string]float64{}
	for cell, target := range qc.Coverage {
		parts := strings.Split(cell, "/")
		if len(parts) != 3 || parts[1] != pack {
			continue
		}
		if gap := target - have[cell]; gap > 0 {
			w[parts[0]] += float64(gap)
		}
	}
	for _, in := range sales.Intents {
		if _, ok := w[in.Name]; !ok {
			w[in.Name] = 1
		}
	}
	return w, nil
}
