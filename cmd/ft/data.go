package main

import (
	"fmt"
	"os"
	"path/filepath"
	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/catalog"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/sourcing"
	"t10-finetune/internal/workspace"

	"github.com/spf13/cobra"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
)

func newDataCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "data", Short: "Build, validate and export dataset versions"}
	cmd.PersistentFlags().String("root", artifacts.Datasets.Rel(), "where dataset versions live")

	var seed int64
	var train, val, test float64
	build := &cobra.Command{
		Use:   "build",
		Short: "Freeze approved records into a new content-hashed dataset version",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			root, _ := cmd.Flags().GetString("root")
			_, err = ops.BuildDataset(cmd.Context(), a.env(cmd), ops.BuildInput{Root: root, Seed: seed, Train: train, Val: val, Test: test}, project.Rel)
			return err
		},
	}
	build.Flags().Int64Var(&seed, "seed", 0, "split seed (part of the version)")
	build.Flags().Float64Var(&train, "train", 0.8, "train fraction")
	build.Flags().Float64Var(&val, "val", 0.1, "validation fraction")
	build.Flags().Float64Var(&test, "test", 0.1, "test fraction")

	var maxTokens int
	validate := &cobra.Command{
		Use:   "validate VERSION",
		Short: "Check record shape, ids, token length and cross-split leaks locally",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, _ := cmd.Flags().GetString("root")
			v, err := resolveDataset(root, args[0])
			if err != nil {
				return err
			}
			issues, err := v.Validate(datasets.ValidateOptions{MaxTokens: maxTokens})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for _, is := range issues {
				fmt.Fprintf(out, "%s %s: %s\n", is.Split, is.RecordID, is.Problem)
			}
			if len(issues) > 0 {
				return fmt.Errorf("%d issues in %s", len(issues), v.Manifest.Version)
			}
			fmt.Fprintf(out, "%s is valid\n", v.Manifest.Version)
			return nil
		},
	}
	validate.Flags().IntVar(&maxTokens, "max-tokens", 4096, "maximum tokens per example for the target model (0 = no limit)")

	var format, outDir string
	var allowSensitive bool
	export := &cobra.Command{
		Use:   "export VERSION",
		Short: "Write train and validation splits in a provider's format (never the test split)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, _ := cmd.Flags().GetString("root")
			v, err := resolveDataset(root, args[0])
			if err != nil {
				return err
			}
			issues, err := v.Validate(datasets.ValidateOptions{MaxTokens: maxTokens})
			if err != nil {
				return err
			}
			if len(issues) > 0 {
				return fmt.Errorf("%d validation issues; run `ft data validate %s`", len(issues), v.Manifest.Version)
			}
			out := cmd.OutOrStdout()
			findings, err := v.CheckUpload(allowSensitive)
			for _, f := range findings {
				for _, m := range f.Matches {
					fmt.Fprintf(out, "sensitive: %s %s: %s %s\n", f.Split, f.RecordID, m.Name, m.Match)
				}
			}
			if err != nil {
				return err
			}
			e, err := datasets.GetExporter(format)
			if err != nil {
				return err
			}
			dir := outDir
			if dir == "" {
				dir = filepath.Join(artifacts.Exports.Rel(), v.Manifest.Version)
			}
			res, err := v.Export(e, dir)
			if err != nil {
				return err
			}
			for _, sp := range []string{datasets.Train, datasets.Val} {
				if p := res.Files[sp]; p != "" {
					fmt.Fprintf(out, "%s: %s (%d records)\n", sp, p, res.Counts[sp])
				}
			}
			return nil
		},
	}
	export.Flags().StringVar(&format, "format", "openai-chat", "export format")
	export.Flags().StringVar(&outDir, "out", "", "output directory (default data/exports/<version>)")
	export.Flags().BoolVar(&allowSensitive, "allow-sensitive", false, "export even if secrets or personal data were found")
	export.Flags().IntVar(&maxTokens, "max-tokens", 4096, "maximum tokens per example (0 = no limit)")

	list := &cobra.Command{
		Use:   "list",
		Short: "List built dataset versions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, _ := cmd.Flags().GetString("root")
			vs, err := datasets.List(root)
			if err != nil {
				return err
			}
			if len(vs) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no dataset versions yet: run `ft data build`")
				return nil
			}
			for _, v := range vs {
				m := v.Manifest
				if workspace.CheckProject("dataset", m.Version, m.Project, project.Name) != nil {
					continue // another project's version copied here: not part of this project
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s  %s  train %d · val %d · test %d\n", m.Version, m.CreatedAt.Format("2006-01-02 15:04"), m.Counts["train"], m.Counts["val"], m.Counts["test"])
			}
			return nil
		},
	}

	var backupDir string
	backup := &cobra.Command{
		Use:   "backup",
		Short: "Write a dated copy of the curation store",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			p, err := a.store.Backup(cmd.Context(), backupDir)
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "backed up to %s\n", p)
			return nil
		},
	}
	backup.Flags().StringVar(&backupDir, "dir", artifacts.Backups.Rel(), "backup directory")

	restore := &cobra.Command{
		Use:   "restore BACKUP TARGET",
		Short: "Copy a backup to a new store path (never overwrites)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := curation.Restore(args[0], args[1]); err != nil {
				return err
			}
			s, err := curation.Open(args[1])
			if err != nil {
				return err
			}
			defer s.Close()
			c, err := s.Counts(cmd.Context())
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "restored %s: %d records, %d revisions, %d decisions, %d proposals\n", args[1], c.Records, c.Revisions, c.StateChanges, c.Proposals)
			return nil
		},
	}

	var prefsOut string
	prefs := &cobra.Command{Use: "prefs", Short: "Preference data from reviewer decisions"}
	prefsExport := &cobra.Command{
		Use:   "export",
		Short: "Export accepted-vs-rejected agent proposals as preference pairs (JSONL)",
		Long: `For each approved record, pairs every accepted proposal with every rejected proposal made
against the same revision: the accepted one is preferred. Each line has the shared "prompt"
messages, the "chosen" and "rejected" continuations, and who decided.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			pairs, err := datasets.PreferencePairs(cmd.Context(), a.store)
			if err != nil {
				return err
			}
			w := a.out
			if prefsOut != "" && prefsOut != "-" {
				f, err := os.Create(prefsOut)
				if err != nil {
					return err
				}
				defer f.Close()
				w = f
			}
			if err := datasets.WritePreferencePairs(w, pairs); err != nil {
				return err
			}
			if prefsOut != "" && prefsOut != "-" {
				fmt.Fprintf(a.out, "%d preference pairs written to %s\n", len(pairs), prefsOut)
			}
			return nil
		},
	}
	prefsExport.Flags().StringVar(&prefsOut, "out", "", "output file (default: stdout)")
	prefs.AddCommand(prefsExport)
	var recOut string
	var recStates []string
	records := &cobra.Command{Use: "records", Short: "Move records between projects"}
	recExport := &cobra.Command{
		Use:   "export",
		Short: "Export records with provenance (ft-records JSONL) for `ft source import --format ft-records` in another project",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			var states []curation.State
			for _, st := range recStates {
				if !curation.State(st).Valid() {
					return fmt.Errorf("unknown state %q", st)
				}
				states = append(states, curation.State(st))
			}
			if project.Name == "" {
				return fmt.Errorf("records can only be moved between named projects: run `ft project migrate NAME` first")
			}
			w := a.out
			if recOut != "" && recOut != "-" {
				f, err := os.Create(recOut)
				if err != nil {
					return err
				}
				defer f.Close()
				w = f
			}
			n, err := sourcing.ExportRecords(cmd.Context(), a.store, project.Name, states, w)
			if err != nil {
				return err
			}
			if recOut != "" && recOut != "-" {
				fmt.Fprintf(a.out, "%d records from project %s written to %s\n", n, project.Name, recOut)
			}
			return nil
		},
	}
	recExport.Flags().StringVar(&recOut, "out", "", "output file (default: stdout)")
	recExport.Flags().StringSliceVar(&recStates, "state", []string{"approved"}, "states to export (repeat or comma-separate; empty for all)")
	records.AddCommand(recExport)
	var check bool
	reindex := &cobra.Command{
		Use:   "reindex",
		Short: "Rebuild the index of dataset versions, runs, evaluations and models from their files",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			x := catalog.Index{Store: a.store, Files: artifacts.Local{}}
			var ms []catalog.Mismatch
			if check {
				ms, err = x.Check(cmd.Context())
			} else {
				ms, err = x.Reindex(cmd.Context())
			}
			if err != nil {
				return err
			}
			for _, m := range ms {
				fmt.Fprintln(a.out, m)
			}
			switch {
			case check && len(ms) > 0:
				return fmt.Errorf("%d index entries disagree with the files; run `ft data reindex`", len(ms))
			case check:
				fmt.Fprintln(a.out, "index matches the files")
			default:
				fmt.Fprintf(a.out, "index rebuilt (%d fixed)\n", len(ms))
			}
			return nil
		},
	}
	reindex.Flags().BoolVar(&check, "check", false, "list where the index and the files disagree, and change nothing")
	cmd.AddCommand(build, validate, export, list, backup, restore, prefs, records, reindex, newGoldCmd())
	return cmd
}

// resolveDataset finds a dataset version, refusing one built in another project.
func resolveDataset(root, ref string) (*datasets.Version, error) {
	v, err := datasets.Resolve(root, ref)
	if err != nil {
		return nil, err
	}
	if err := workspace.CheckProject("dataset", v.Manifest.Version, v.Manifest.Project, project.Name); err != nil {
		return nil, err
	}
	return v, nil
}
