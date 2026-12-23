package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/registry"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/workspace"
	"t10-finetune/templates"
)

func newProjectCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "project", Short: "Create, list and migrate fine-tune projects",
		Annotations: map[string]string{annProject: projectNone}}

	var tmpl string
	newc := &cobra.Command{
		Use:   "new NAME",
		Short: "Create a project from a template (" + strings.Join(templates.Names(), ", ") + ")",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := workspace.ValidName(name); err != nil {
				return err
			}
			root, err := workspaceRoot(true)
			if err != nil {
				return err
			}
			dir := filepath.Join(root, workspace.ProjectsDir, name)
			if _, err := os.Stat(dir); err == nil {
				return fmt.Errorf("project %s already exists at %s", name, dir)
			}
			if err := templates.CopyTo(tmpl, dir); err != nil {
				return err
			}
			s, err := curation.Open(filepath.Join(dir, "data", "curation.db"))
			if err != nil {
				return err
			}
			defer s.Close()
			if err := s.SetProject(cmd.Context(), name); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "created project %s from template %s at %s\n", name, tmpl, relTo(root, dir))
			fmt.Fprintf(out, "  store: %s (marked for project %s)\n", relTo(root, s.Path()), name)
			fmt.Fprintf(out, "  next: list reviewers in %s, then `ft --project %s quality run`\n", relTo(root, filepath.Join(dir, "ft.yaml")), name)
			return nil
		},
	}
	newc.Flags().StringVar(&tmpl, "template", "blank", "template: "+strings.Join(templates.Names(), ", "))

	list := &cobra.Command{
		Use:   "list",
		Short: "List projects with records by state, datasets, runs and last activity",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := workspaceRoot(false)
			if err != nil {
				return err
			}
			names, err := workspace.List(root)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(names) == 0 {
				fmt.Fprintln(out, "no projects yet: create one with `ft project new NAME --template "+strings.Join(templates.Names(), "|")+"`")
				return nil
			}
			for _, n := range names {
				sum, err := summarize(cmd.Context(), n, filepath.Join(root, workspace.ProjectsDir, n))
				if err != nil {
					fmt.Fprintf(out, "%-20s error: %v\n", n, err)
					continue
				}
				fmt.Fprintf(out, "%-20s %s · datasets %d · runs %d · last activity %s\n", n, sum.states(), sum.Datasets, sum.Runs, orDash(sum.LastActivity))
			}
			if workspace.HasRootLayout(root) {
				fmt.Fprintln(out, "note: the workspace root also has a single-project store; move it into a project with `ft project migrate NAME`")
			}
			return nil
		},
	}

	show := &cobra.Command{
		Use:         "show",
		Short:       "Show the selected project: paths, reviewers, records, datasets and runs",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{annProject: ""},
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			sum, err := summarize(cmd.Context(), project.Name, project.Dir)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "project:   %s\n", project.Label())
			fmt.Fprintf(out, "directory: %s\n", project.Dir)
			fmt.Fprintf(out, "reviewers: %s\n", reviewerList(cfg.Reviewers))
			fmt.Fprintf(out, "operators: %s\n", operatorList(cfg.Operators))
			fmt.Fprintf(out, "records:   %s\n", sum.states())
			fmt.Fprintf(out, "datasets:  %d", sum.Datasets)
			if sum.LatestDataset != "" {
				fmt.Fprintf(out, " (latest %s)", sum.LatestDataset)
			}
			fmt.Fprintf(out, "\nruns:      %d\nlast activity: %s\n", sum.Runs, orDash(sum.LastActivity))
			return nil
		},
	}

	migrate := &cobra.Command{
		Use:   "migrate NAME",
		Short: "Move the single-project layout (store, ft.yaml, configs, data, runs, registry) into projects/NAME",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := workspaceRoot(false)
			if err != nil {
				return err
			}
			return migrateProject(cmd.Context(), cmd.OutOrStdout(), root, args[0], time.Now().UTC())
		},
	}
	cmd.AddCommand(newc, list, show, migrate)
	return cmd
}

// workspaceRoot finds the workspace above the working directory. With create set and none
// found, the working directory becomes the workspace (ft-workspace.yaml is written).
func workspaceRoot(create bool) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	root, err := workspace.FindRoot(cwd)
	if err != nil || root != "" {
		return root, err
	}
	if !create {
		return cwd, nil
	}
	body := "# A t10 workspace: fine-tune projects live under projects/<name>/ (see docs/projects.md).\n"
	if err := os.WriteFile(filepath.Join(cwd, workspace.Marker), []byte(body), 0o644); err != nil {
		return "", err
	}
	return cwd, nil
}

type projectSummary struct {
	States        map[curation.State]int
	Datasets      int
	LatestDataset string
	Runs          int
	LastActivity  string
}

func (p projectSummary) states() string {
	var parts []string
	for _, st := range []curation.State{curation.StateNeedsReview, curation.StateDraft, curation.StateNeedsChanges, curation.StateApproved, curation.StateRejected} {
		parts = append(parts, fmt.Sprintf("%s %d", st, p.States[st]))
	}
	return strings.Join(parts, " · ")
}

// summarize reads a project's store, datasets and runs without changing them.
func summarize(ctx context.Context, name, dir string) (projectSummary, error) {
	var sum projectSummary
	storePath := filepath.Join(dir, "data", "curation.db")
	if _, err := os.Stat(storePath); err == nil {
		s, err := curation.OpenProject(storePath, name)
		if err != nil {
			return sum, err
		}
		defer s.Close()
		if sum.States, err = s.StateCounts(ctx); err != nil {
			return sum, err
		}
		if sum.LastActivity, err = s.LastActivity(ctx); err != nil {
			return sum, err
		}
		if t, err := time.Parse(time.RFC3339Nano, sum.LastActivity); err == nil {
			sum.LastActivity = t.Local().Format("2006-01-02 15:04")
		}
	}
	vs, err := datasets.List(filepath.Join(dir, artifacts.Datasets.Rel()))
	if err != nil {
		return sum, err
	}
	sum.Datasets = len(vs)
	if len(vs) > 0 {
		sum.LatestDataset = vs[len(vs)-1].Manifest.Version
	}
	rs, err := runs.List(filepath.Join(dir, artifacts.Runs.Rel()))
	if err != nil {
		return sum, err
	}
	sum.Runs = len(rs)
	return sum, nil
}

func reviewerList(names []string) string {
	if len(names) == 0 {
		return "anyone (no reviewers listed in ft.yaml)"
	}
	return strings.Join(names, ", ")
}

// operatorList says who may use the operator actions in the review app. The CLI doesn't
// check the list.
func operatorList(names []string) string {
	if len(names) == 0 {
		return "none (no operators listed in ft.yaml; the app's operator actions are off)"
	}
	return strings.Join(names, ", ")
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func relTo(root, p string) string {
	if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}

// migratedPaths are the single-project files moved into a project, relative to the root.
var migratedPaths = []string{"ft.yaml", "ft.local.yaml", "configs", "data", "runs", "registry"}

// migrateProject moves the root layout into projects/NAME: refuse while the store is in use,
// back everything up, move, mark the store, then verify dataset hashes and run lineage.
func migrateProject(ctx context.Context, out io.Writer, root, name string, now time.Time) error {
	if err := workspace.ValidName(name); err != nil {
		return err
	}
	dst := filepath.Join(root, workspace.ProjectsDir, name)
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("project %s already exists at %s", name, relTo(root, dst))
	}
	storePath := filepath.Join(root, "data", "curation.db")
	if _, err := os.Stat(storePath); err != nil {
		return fmt.Errorf("nothing to migrate: no single-project store at %s", relTo(root, storePath))
	}
	if inUse, why := storeInUse(storePath); inUse {
		return fmt.Errorf("the store is open in another process (%s): stop `ft review serve` and `ft agent mcp`, then run the migration again", why)
	}
	// Lineage before the move, to compare after.
	before, err := lineageSnapshot(ctx, root, "")
	if err != nil {
		return err
	}

	backup := filepath.Join(root, "backups", "pre-project-"+now.Format("20060102T150405Z"))
	var moved []string
	for _, p := range migratedPaths {
		src := filepath.Join(root, p)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := copyPath(src, filepath.Join(backup, p)); err != nil {
			return fmt.Errorf("backup %s: %w", p, err)
		}
		moved = append(moved, p)
	}
	fmt.Fprintf(out, "backed up %s to %s\n", strings.Join(moved, ", "), relTo(root, backup))

	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, p := range moved {
		if err := os.Rename(filepath.Join(root, p), filepath.Join(dst, p)); err != nil {
			return fmt.Errorf("move %s: %w (restore from %s)", p, err, relTo(root, backup))
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "ft.yaml")); err != nil {
		if err := os.WriteFile(filepath.Join(dst, "ft.yaml"), []byte("reviewers: []\n"), 0o644); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(root, workspace.Marker)); err != nil {
		if _, err := workspaceRootAt(root); err != nil {
			return err
		}
	}
	s, err := curation.Open(filepath.Join(dst, "data", "curation.db"))
	if err != nil {
		return err
	}
	if err := s.SetProject(ctx, name); err != nil {
		s.Close()
		return err
	}
	s.Close()

	vs, err := datasets.List(filepath.Join(dst, artifacts.Datasets.Rel()))
	if err != nil {
		return err
	}
	for _, v := range vs {
		if err := v.Verify(); err != nil {
			return fmt.Errorf("after the move: %w (restore from %s)", err, relTo(root, backup))
		}
	}
	after, err := lineageSnapshot(ctx, dst, name)
	if err != nil {
		return err
	}
	if before != after {
		return fmt.Errorf("lineage changed in the move (restore from %s):\nbefore: %s\nafter:  %s", relTo(root, backup), before, after)
	}
	fmt.Fprintf(out, "moved into %s; store marked for project %s; %d dataset versions verified; lineage unchanged\n", relTo(root, dst), name, len(vs))
	fmt.Fprintf(out, "restart the review app with `ft --project %s review serve` (or `ft review serve` for all projects)\n", name)
	return nil
}

func workspaceRootAt(dir string) (string, error) {
	body := "# A t10 workspace: fine-tune projects live under projects/<name>/ (see docs/projects.md).\n"
	return dir, os.WriteFile(filepath.Join(dir, workspace.Marker), []byte(body), 0o644)
}

// lineageSnapshot summarises every registry entry's lineage (dataset, records, reviewers)
// in dir, so a move can be checked to change nothing.
func lineageSnapshot(ctx context.Context, dir, name string) (string, error) {
	regDir := filepath.Join(dir, artifacts.Registry.Rel())
	recs, err := registry.All(regDir)
	if err != nil || len(recs) == 0 {
		return "", err
	}
	s, err := curation.OpenProject(filepath.Join(dir, "data", "curation.db"), name)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var b strings.Builder
	for _, r := range recs {
		l, err := registry.TraceLineage(ctx, regDir, filepath.Join(dir, artifacts.Datasets.Rel()), s, r.RunID)
		if err != nil {
			fmt.Fprintf(&b, "%s: %v; ", r.RunID, err)
			continue
		}
		fmt.Fprintf(&b, "%s: dataset %s, %d records", r.RunID, l.Record.DatasetVersion, len(l.Records))
		for _, tr := range l.Records {
			fmt.Fprintf(&b, " %s@%d:%s", tr.ID, tr.RevisionID, tr.ApprovedBy)
		}
		b.WriteString("; ")
	}
	return b.String(), nil
}

// storeInUse reports whether another process has the SQLite store open. A WAL store's -wal
// and -shm files are removed when its last connection closes, so after opening and closing
// it ourselves they remain only if someone else still has it open.
func storeInUse(path string) (bool, string) {
	s, err := curation.Open(path)
	if err != nil {
		return true, err.Error()
	}
	s.Close()
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err == nil {
			return true, filepath.Base(path+suffix) + " is still present"
		}
	}
	return false, ""
}

// copyPath copies a file or directory tree.
func copyPath(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, b, info.Mode().Perm()|0o200)
	})
}
