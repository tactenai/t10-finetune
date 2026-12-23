package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"t10-finetune/internal/workspace"
)

// project is the project the running command works on, set by the root pre-run hook.
// Its Name is empty for the single-project root layout.
var project workspace.Project

// Annotations on commands that change how the project is chosen.
const (
	annProject = "ft/project"
	// projectNone: the command works on the workspace, not a project (project new, list).
	projectNone = "none"
	// projectAny: with several projects and none chosen, the command runs across all of them
	// (review serve).
	projectAny = "any"
)

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "ft",
		Short:         "Curate data and fine-tune open-weight LLMs on hosted services",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return selectProject(cmd)
		},
	}
	root.PersistentFlags().String("store", "data/curation.db", "path to the curation store (inside the project)")
	root.PersistentFlags().String("project", "", "project to work on (default: FT_PROJECT, the project directory you are in, or the only project)")
	root.AddCommand(newSourceCmd(), newQualityCmd(), newReviewCmd(), newAgentCmd(), newDataCmd(), newRunCmd(), newEvalCmd(), newRoundCmd(), newRegistryCmd(), newProjectCmd(), newSalesCmd(), newTenantCmd(), newJobCmd())
	return root
}

// selectProject resolves the project and makes its directory the working directory, so every
// relative default (data/curation.db, configs/, runs/, registry/) resolves inside it.
func selectProject(cmd *cobra.Command) error {
	mode := ""
	for c := cmd; c != nil; c = c.Parent() {
		if v, ok := c.Annotations[annProject]; ok {
			mode = v
			break
		}
	}
	project = workspace.Project{}
	if mode == projectNone {
		return nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	flag, _ := cmd.Flags().GetString("project")
	p, err := workspace.Resolve(cwd, flag, os.Getenv("FT_PROJECT"))
	var amb *workspace.AmbiguousError
	if mode == projectAny && errors.As(err, &amb) {
		project = workspace.Project{Root: amb.Root, Dir: amb.Root}
		return nil
	}
	if err != nil {
		return err
	}
	project = p
	if p.Legacy() {
		if workspace.HasRootLayout(p.Dir) && showNotices(cmd) {
			fmt.Fprintln(cmd.ErrOrStderr(), rootLayoutNotice)
		}
		return nil
	}
	return os.Chdir(p.Dir)
}

const rootLayoutNotice = "note: single-project layout; move it into a project with `ft project migrate NAME` (see docs/projects.md)"

// showNotices reports whether advisory notices go to a person: stderr is a terminal. Scripts
// and tests that parse output never see them.
var showNotices = func(cmd *cobra.Command) bool {
	f, ok := cmd.ErrOrStderr().(*os.File)
	return ok && isTerminal(f)
}
