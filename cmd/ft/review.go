package main

import (
	"path/filepath"
	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/harness"

	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"t10-finetune/internal/workspace"
	"time"

	"github.com/spf13/cobra"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/reviewapp"
	"t10-finetune/internal/salesreview"
)

func newReviewCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "review", Short: "Serve the expert review app"}
	var addr string
	serve := &cobra.Command{
		Use:   "serve",
		Short: "Start the review app on this machine (every project, or the one selected)",
		Long: `Serves the review app on localhost. In a workspace with several projects and none
selected, every project is served under /p/<name>/ with a projects home page at /; with
--project (or from inside a project directory) only that project is served.`,
		Annotations: map[string]string{annProject: projectAny},
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			var handler http.Handler
			var who curation.Author
			var urls []string
			if project.Legacy() && !hasProjects(project.Root) {
				// Single-project root layout: one app at /.
				srv, closeFn, err := projectReviewServer(cmd, "", project.Dir)
				if err != nil {
					return err
				}
				defer closeFn()
				handler, who, urls = srv, srv.Reviewer, []string{"/"}
			} else {
				names := []string{project.Name}
				if project.Name == "" {
					var err error
					if names, err = workspace.List(project.Root); err != nil {
						return err
					}
				}
				servers := map[string]*reviewapp.Server{}
				for _, n := range names {
					srv, closeFn, err := projectReviewServer(cmd, n, filepath.Join(project.Root, workspace.ProjectsDir, n))
					if err != nil {
						return fmt.Errorf("project %s: %w", n, err)
					}
					defer closeFn()
					servers[n] = srv
					who = srv.Reviewer
					urls = append(urls, "/p/"+n+"/")
				}
				hub, err := reviewapp.NewHub(who, servers)
				if err != nil {
					return err
				}
				handler = hub
			}
			ln, err := listenReview("tcp", addr)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Review app for %s at http://%s (Ctrl-C to stop)\n", who.Name, ln.Addr())
			if len(urls) > 1 || urls[0] != "/" {
				for _, u := range urls {
					fmt.Fprintf(out, "  %s  http://%s%s\n", strings.Trim(strings.TrimPrefix(u, "/p/"), "/"), ln.Addr(), u)
				}
			}
			return serveReview(ln, handler)
		},
	}
	serve.Flags().StringVar(&addr, "addr", "127.0.0.1:8377", "listen address (keep it on localhost: there is no login)")
	cmd.PersistentFlags().StringVar(&qualityConfigPath, "quality-config", defaultQualityConfig, "quality settings (rules, evaluation sets, low score, audit rate)")
	serve.Flags().Bool("fake", false, "use the offline dry-run model for the agent panel")
	serve.Flags().Bool("no-agent", false, "hide the agent panel")
	var reason string
	decide := func(use, short string, to curation.State) *cobra.Command {
		c := &cobra.Command{
			Use: use + " RECORD-ID...", Short: short, Args: cobra.MinimumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				a, err := openApp(cmd)
				if err != nil {
					return err
				}
				who, err := a.cfg.reviewer()
				if err != nil {
					return err
				}
				for _, id := range args {
					if err := a.store.SetState(cmd.Context(), who, id, to, reason); err != nil {
						return fmt.Errorf("%s: %w", id, err)
					}
				}
				fmt.Fprintf(a.out, "%s %d records as %s\n", to, len(args), who.Name)
				return nil
			},
		}
		c.Flags().StringVar(&reason, "reason", "", "why (required to reject)")
		return c
	}
	proposal := func(use string, accept bool) *cobra.Command {
		return &cobra.Command{
			Use: use + " PROPOSAL-ID...", Short: "Decide on agent proposals (as the configured reviewer)", Args: cobra.MinimumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				a, err := openApp(cmd)
				if err != nil {
					return err
				}
				who, err := a.cfg.reviewer()
				if err != nil {
					return err
				}
				for _, arg := range args {
					id, err := strconv.ParseInt(arg, 10, 64)
					if err != nil {
						return fmt.Errorf("bad proposal id %q", arg)
					}
					if accept {
						var p *curation.Proposal
						if p, err = a.store.GetProposal(cmd.Context(), id); err == nil {
							if _, err = a.store.AcceptProposal(cmd.Context(), who, id); err == nil {
								err = recheckRecord(cmd, a, p.RecordID)
							}
						}
					} else {
						err = a.store.RejectProposal(cmd.Context(), who, id)
					}
					if err != nil {
						return fmt.Errorf("proposal %d: %w", id, err)
					}
				}
				fmt.Fprintf(a.out, "%s %d proposals as %s\n", map[bool]string{true: "accepted", false: "rejected"}[accept], len(args), who.Name)
				return nil
			},
		}
	}
	cmd.AddCommand(proposal("accept-proposal", true), proposal("reject-proposal", false))
	cmd.AddCommand(serve,
		decide("approve", "Approve records (as the configured reviewer)", curation.StateApproved),
		decide("reject", "Reject records with --reason", curation.StateRejected))
	return cmd
}

// reviewAgent is replaced when the agent is wired in; until then the panel is hidden.
var reviewAgent = func(*cobra.Command, *app) (reviewapp.Agent, error) { return nil, nil }

// recheckRecord runs the single-record checks after a new revision and reports the outcome.
func recheckRecord(cmd *cobra.Command, a *app, id string) error {
	qc, err := loadQualityConfig(qualityConfigPath)
	if err != nil {
		return err
	}
	st, err := quality.Recheck(cmd.Context(), a.store, qc, id)
	if err != nil {
		return err
	}
	if st.Excluded {
		fmt.Fprintf(a.out, "%s: new revision flagged (%s), back in draft\n", id, strings.Join(st.Flags, ", "))
	} else {
		fmt.Fprintf(a.out, "%s: new revision passed rule and evaluation-overlap checks, back in needs_review\n", id)
	}
	return nil
}

// qualityConfigPath is the --quality-config flag shared by the review commands.
var qualityConfigPath string

const defaultQualityConfig = "configs/quality.yaml"

// projectReviewServer opens one project's store and settings (from dir, without changing
// directory, so several projects can be served together) and builds its review app.
func projectReviewServer(cmd *cobra.Command, name, dir string) (*reviewapp.Server, func(), error) {
	cfg, err := loadConfigIn(dir)
	if err != nil {
		return nil, nil, err
	}
	storePath, _ := cmd.Flags().GetString("store")
	if !filepath.IsAbs(storePath) {
		storePath = filepath.Join(dir, storePath)
	}
	st, err := curation.OpenProject(storePath, name)
	if err != nil {
		return nil, nil, err
	}
	st.SetReviewers(cfg.Reviewers)
	st.SetOperators(cfg.Operators)
	closeFn := func() { st.Close() }
	who, err := cfg.reviewer()
	if err != nil {
		closeFn()
		return nil, nil, err
	}
	qc, err := loadQualityConfigIn(dir, qualityConfigPath)
	if err != nil {
		closeFn()
		return nil, nil, err
	}
	a := &app{cfg: cfg, store: st, out: cmd.OutOrStdout(), in: cmd.InOrStdin()}
	ag, err := reviewAgent(cmd, a)
	if err != nil {
		closeFn()
		return nil, nil, err
	}
	srv, err := reviewapp.New(st, who, qc, ag)
	if err != nil {
		closeFn()
		return nil, nil, err
	}
	srv.DatasetsDir, _ = artifacts.Local{Root: dir}.Dir("", "", artifacts.Datasets)
	if ex := salesreview.For(qc); ex != nil {
		srv.Extraction = ex
	}
	if noAgent, _ := cmd.Flags().GetBool("no-agent"); !noAgent {
		fake, _ := cmd.Flags().GetBool("fake")
		if g, err := regeneratorIn(dir, cfg, qc, fake); err != nil {
			fmt.Fprintf(a.out, "%sregenerate-from-step off: %v\n", labelFor(name), err)
		} else {
			srv.Regen = g
		}
	}
	return srv, closeFn, nil
}

func labelFor(name string) string {
	if name == "" {
		return ""
	}
	return name + ": "
}

func hasProjects(root string) bool {
	if root == "" {
		return false
	}
	names, _ := workspace.List(root)
	return len(names) > 0
}

func inDir(dir, p string) string { return harness.InDir(dir, p) }

func absQuality(dir string, qc quality.Config) quality.Config { return harness.AbsQuality(dir, qc) }

// listenReview opens the app's address (tests replace it).
var listenReview = net.Listen

// serveReview serves the app until the process stops (tests replace it).
var serveReview = func(ln net.Listener, h http.Handler) error {
	hs := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	return hs.Serve(ln)
}
