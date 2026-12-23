package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/jobs"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/reviewapp"
	"t10-finetune/internal/salesreview"
	"t10-finetune/internal/workspace"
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
			var served []jobs.LocalProject
			if project.Legacy() && !hasProjects(project.Root) {
				// Single-project root layout: one app at /.
				srv, lp, closeFn, err := projectReviewServer(cmd, "", project.Dir)
				if err != nil {
					return err
				}
				defer closeFn()
				handler, who, urls = srv, srv.Reviewer, []string{"/"}
				served = append(served, lp)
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
					srv, lp, closeFn, err := projectReviewServer(cmd, n, filepath.Join(project.Root, workspace.ProjectsDir, n))
					if err != nil {
						return fmt.Errorf("project %s: %w", n, err)
					}
					defer closeFn()
					servers[n] = srv
					served = append(served, lp)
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
			// Every request, static files included, passes the loopback Host and CSRF checks.
			fake, _ := cmd.Flags().GetBool("fake")
			host, _ := os.Hostname()
			runner := &jobs.LocalRunner{Projects: served, ID: fmt.Sprintf("serve:%s:%d", host, os.Getpid()), Fake: fake,
				Logf: func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }}
			guarded := reviewapp.Guard(handler, ln.Addr())
			return serveWithJobs(cmd.Context(), out, runner, func() error { return serveReview(ln, guarded) })
		},
	}
	serve.Flags().StringVar(&addr, "addr", "127.0.0.1:8377", "listen address (keep it on localhost: there is no login)")
	cmd.PersistentFlags().StringVar(&qualityConfigPath, "quality-config", defaultQualityConfig, "quality settings (rules, evaluation sets, low score, audit rate)")
	serve.Flags().Bool("fake", false, "use the offline dry-run model for the agent panel and every job: no keys, no cost")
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
func projectReviewServer(cmd *cobra.Command, name, dir string) (*reviewapp.Server, jobs.LocalProject, func(), error) {
	var none jobs.LocalProject
	cfg, err := loadConfigIn(dir)
	if err != nil {
		return nil, none, nil, err
	}
	storePath, _ := cmd.Flags().GetString("store")
	if !filepath.IsAbs(storePath) {
		storePath = filepath.Join(dir, storePath)
	}
	st, err := curation.OpenProject(storePath, name)
	if err != nil {
		return nil, none, nil, err
	}
	st.SetReviewers(cfg.Reviewers)
	st.SetOperators(cfg.Operators)
	closeFn := func() { st.Close() }
	who, err := cfg.reviewer()
	if err != nil {
		closeFn()
		return nil, none, nil, err
	}
	qc, err := loadQualityConfigIn(dir, qualityConfigPath)
	if err != nil {
		closeFn()
		return nil, none, nil, err
	}
	a := &app{cfg: cfg, store: st, out: cmd.OutOrStdout(), in: cmd.InOrStdin()}
	ag, err := reviewAgent(cmd, a)
	if err != nil {
		closeFn()
		return nil, none, nil, err
	}
	srv, err := reviewapp.New(st, who, qc, ag)
	if err != nil {
		closeFn()
		return nil, none, nil, err
	}
	srv.DatasetsDir, _ = artifacts.Local{Root: dir}.Dir("", "", artifacts.Datasets)
	srv.Dir = dir
	if ex := salesreview.For(qc); ex != nil {
		srv.Extraction = ex
	}
	fakeJobs, _ := cmd.Flags().GetBool("fake")
	srv.Jobs = &reviewapp.LocalJobs{Fake: fakeJobs, Needs: jobNeeds(cfg, dir)}
	if noAgent, _ := cmd.Flags().GetBool("no-agent"); !noAgent {
		fake, _ := cmd.Flags().GetBool("fake")
		if g, err := regeneratorIn(dir, cfg, qc, fake); err != nil {
			fmt.Fprintf(a.out, "%sregenerate-from-step off: %v\n", labelFor(name), err)
		} else {
			srv.Regen = g
		}
	}
	return srv, jobs.LocalProject{Name: name, Dir: dir, Store: st, Env: jobEnv(name, cfg, st)}, closeFn, nil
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

// jobEnv builds a served project's environment for the jobs `review serve` runs. The runner
// runs them in the project's folder, so the paths are the project's relative paths, as the CLI
// has them in a project.
func jobEnv(name string, cfg *Config, st *curation.Store) func(*curation.Job, bool, func(float64)) (*ops.Env, error) {
	return func(_ *curation.Job, fake bool, spent func(float64)) (*ops.Env, error) {
		e := &ops.Env{Store: st, Project: name, RegistryDir: defaultRegistryDir, Provider: providers.New}
		e.Quality = func(path string) (quality.Config, error) {
			if path == "" {
				path = defaultQualityConfig
			}
			return loadQualityConfig(path)
		}
		e.Client = func(role string) (*llm.Client, error) {
			c, err := cfg.client(role, fake, 0)
			if err != nil {
				return nil, err
			}
			c.Record = func(purpose string, r llm.Result) {
				st.RecordLLMCall(context.Background(), purpose, r.Model, r.PromptVersion, r.CostUSD)
				spent(r.CostUSD)
			}
			return c, nil
		}
		e.AgentModel = func(role string, limit float64) (harness.Model, *llm.Budget, error) {
			return cfg.agentModel(role, fake, limit)
		}
		return e, nil
	}
}

// jobsStopWait is how long stopping `review serve` waits for a running job to stop.
var jobsStopWait = 10 * time.Second

// serveWithJobs serves the app and runs its jobs until serve returns or the process is asked
// to stop. Then it asks the running job to stop at its next item and waits up to 10 s; a job
// still running is named, and the next start marks it interrupted.
func serveWithJobs(ctx context.Context, out io.Writer, r *jobs.LocalRunner, serve func() error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { r.Run(runCtx); close(done) }()
	errc := make(chan error, 1)
	go func() { errc <- serve() }()
	var err error
	select {
	case err = <-errc:
	case <-ctx.Done():
		fmt.Fprintln(out, "stopping")
	}
	cancel()
	if j := r.Stop(done, jobsStopWait); j != nil {
		fmt.Fprintf(out, "job %s (%s in %s) is still running; it will show as interrupted when the app starts again\n", j.ID, j.Kind, cmp.Or(j.Project, "this project"))
	}
	return err
}
