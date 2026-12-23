package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/catalog"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/httpx"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/projectcfg"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/runs"
)

// Config is a project's settings (ft.yaml, shared with the t10 module as projectcfg.Settings)
// plus the per-person ones that go in ft.local.yaml or environment variables.
type Config struct {
	Reviewer string
	projectcfg.Settings
}

// LLMConfig selects a model for generation, judging or the agent.
type LLMConfig = projectcfg.LLMConfig

// personal is what a person's ft.local.yaml may hold beyond the project settings.
type personal struct {
	Reviewer string `yaml:"reviewer"`
}

func loadConfig() (*Config, error) { return loadConfigIn(".") }

// loadConfigIn reads a project's settings: the workspace's ft.local.yaml (your reviewer name
// for every project), then the project's ft.yaml and ft.local.yaml.
func loadConfigIn(dir string) (*Config, error) {
	root := ""
	if project.Root != "" && project.Name != "" {
		root = project.Root
	}
	var p personal
	settings, err := projectcfg.Files{Paths: projectcfg.ProjectFiles(root, dir), Extra: &p}.Settings(context.Background())
	if err != nil {
		return nil, err
	}
	cfg := &Config{Reviewer: p.Reviewer, Settings: *settings}
	if v := os.Getenv("FT_REVIEWER"); v != "" {
		cfg.Reviewer = v
	}
	return cfg, nil
}

// reviewer returns the human author for this machine, from config or FT_REVIEWER.
func (c *Config) reviewer() (curation.Author, error) {
	if strings.TrimSpace(c.Reviewer) == "" {
		return curation.Author{}, errors.New("no reviewer name: set `reviewer:` in ft.local.yaml or FT_REVIEWER")
	}
	return curation.Author{Name: c.Reviewer, Kind: curation.Human}, nil
}

// client builds an LLM client for role ("llm", "judge", "agent"). With fake set it uses the
// offline dry-run model, so commands work without keys or spend.
func (c *Config) client(role string, fake bool, spendLimit float64) (*llm.Client, error) {
	lc := c.Role(role)
	if spendLimit <= 0 {
		spendLimit = lc.SpendLimit
	}
	var model llm.Model
	if fake {
		model = &llm.Fake{ModelName: "dry-run", Respond: llm.DryRunResponder}
		if lc.Pricing == (llm.Pricing{}) {
			lc.Pricing = llm.Pricing{InputPerM: 1, OutputPerM: 2} // nominal, so estimates show
		}
	} else {
		if lc.Model == "" {
			return nil, fmt.Errorf("no model configured for %s: set llm.model in ft.yaml (or use --fake)", role)
		}
		urlEnv, keyEnv := lc.BaseURLEnv, lc.APIKeyEnv
		if urlEnv == "" {
			urlEnv = "FT_LLM_BASE_URL"
		}
		if keyEnv == "" {
			keyEnv = "FT_LLM_API_KEY"
		}
		m, err := llm.NewOpenAICompatible(lc.Model, urlEnv, keyEnv)
		if err != nil {
			return nil, err
		}
		model = m
	}
	return &llm.Client{Model: model, Pricing: lc.Pricing, MaxTokens: lc.MaxTokens, Temperature: lc.Temperature,
		Budget: &llm.Budget{LimitUSD: spendLimit}}, nil
}

// app is what most commands need: config and an open store.
type app struct {
	cfg   *Config
	store *curation.Store
	out   io.Writer
	in    io.Reader
}

func openApp(cmd *cobra.Command) (*app, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	path, _ := cmd.Flags().GetString("store")
	s, err := curation.OpenProject(path, project.Name)
	if err != nil {
		return nil, err
	}
	s.SetReviewers(cfg.Reviewers)
	s.SetOperators(cfg.Operators)
	if cfg.Reviewer != "" {
		// Who this run acts as, for code that reads it from the context (as the module's does).
		cmd.SetContext(curation.WithAuthor(cmd.Context(), curation.Author{Name: cfg.Reviewer, Kind: curation.Human}))
	}
	a := &app{cfg: cfg, store: s, out: cmd.OutOrStdout(), in: cmd.InOrStdin()}
	cmd.PostRunE = func(*cobra.Command, []string) error { return s.Close() }
	return a, nil
}

// changesArtifacts reports whether a command writes dataset versions, runs, evaluations or
// registry records, whose index entries follow it.
func changesArtifacts(c *cobra.Command) bool {
	path := " " + c.CommandPath() + " "
	for _, p := range []string{" data build ", " run ", " eval ", " registry add ", " registry refresh "} {
		if strings.Contains(path, p) {
			return true
		}
	}
	return false
}

// indexArtifacts brings the artifact index in step after a command that wrote dataset
// versions, runs, evaluations or registry records: the files first, then their index entries
// (catalog), so pages and the module's search agree with them. A failure only warns; `ft data
// reindex` repairs it.
func indexArtifacts(c *cobra.Command) {
	if !changesArtifacts(c) {
		return
	}
	path, _ := c.Flags().GetString("store")
	if _, err := os.Stat(path); err != nil {
		return // no store here (yet)
	}
	s, err := curation.OpenProject(path, project.Name)
	if err == nil {
		defer s.Close()
		_, err = (catalog.Index{Store: s, Files: artifacts.Local{}}).Reindex(c.Context())
	}
	if err != nil {
		fmt.Fprintf(c.ErrOrStderr(), "warning: artifact index not updated: %v (run `ft data reindex`)\n", err)
	}
}

// recordCalls logs every model call in the store.
func (a *app) recordCalls(c *llm.Client) {
	c.Record = func(purpose string, r llm.Result) {
		a.store.RecordLLMCall(context.Background(), purpose, r.Model, r.PromptVersion, r.CostUSD)
	}
}

// confirmCost shows an estimate and asks before paid work. --yes skips the question;
// a non-interactive run without --yes refuses.
func (a *app) confirmCost(cmd *cobra.Command, what string, estUSD, limitUSD float64) error {
	fmt.Fprintf(a.out, "%s: estimated cost up to $%.4f", what, estUSD)
	if limitUSD > 0 {
		fmt.Fprintf(a.out, " (spend limit $%.2f; the job stops there and keeps what it made)", limitUSD)
	}
	fmt.Fprintln(a.out)
	if yes, _ := cmd.Flags().GetBool("yes"); yes {
		return nil
	}
	if f, ok := a.in.(*os.File); !ok || !isTerminal(f) {
		return errors.New("refusing to spend without confirmation: re-run with --yes")
	}
	fmt.Fprint(a.out, "Proceed? [y/N] ")
	line, _ := bufio.NewReader(a.in).ReadString('\n')
	if strings.ToLower(strings.TrimSpace(line)) != "y" {
		return errors.New("cancelled")
	}
	return nil
}

func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func addSpendFlags(cmd *cobra.Command) {
	cmd.Flags().Bool("fake", false, "use the offline dry-run model (no keys, no cost)")
	cmd.Flags().Float64("spend-limit", 0, "stop the job at this many USD (default from ft.yaml)")
	cmd.Flags().Bool("yes", false, "skip the cost confirmation")
}

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

type llmClient = llm.Client

func newHTTP(url, key string) *httpx.Client { return httpx.New(url, key) }

// agentModel builds a model that takes agent steps (tool calls) for the harness runner:
// the configured OpenAI-compatible endpoint with native tools, or the dry-run agent.
func (c *Config) agentModel(role string, fake bool, spendLimit float64) (harness.Model, *llm.Budget, error) {
	cl, err := c.client(role, fake, spendLimit)
	if err != nil {
		return nil, nil, err
	}
	if fake {
		return harness.DryRun{}, cl.Budget, nil
	}
	m, ok := cl.Model.(*llm.OpenAICompatible)
	if !ok {
		return nil, nil, fmt.Errorf("%s: agent steps need an OpenAI-compatible endpoint", role)
	}
	return &harness.OpenAIModel{ModelName: m.ModelName, HTTP: m.HTTP, Pricing: cl.Pricing, Budget: cl.Budget}, cl.Budget, nil
}

// regenerator wires "regenerate from step" for the review app.
func regenerator(cfg *Config, qc quality.Config, fake bool) (*harness.Regenerator, error) {
	return regeneratorIn("", cfg, qc, fake)
}

// regeneratorIn is regenerator for a project in dir: fixture paths in its sandboxes and
// tasks resolve against dir.
func regeneratorIn(dir string, cfg *Config, qc quality.Config, fake bool) (*harness.Regenerator, error) {
	m, _, err := cfg.agentModel("agent", fake, 0)
	if err != nil {
		return nil, err
	}
	sandboxes, err := harness.LoadSandboxes(qc.Sandboxes)
	if err != nil {
		return nil, err
	}
	for name, sb := range sandboxes {
		sb.Fixture = inDir(dir, sb.Fixture)
		sandboxes[name] = sb
	}
	tasks := map[string]harness.TaskSpec{}
	for _, p := range append(append([]string{}, qc.TaskSets...), qc.HeldOutTasks...) {
		ts, err := harness.LoadTasks(p)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			t.Fixture = inDir(dir, t.Fixture)
			tasks[t.ID] = t
		}
	}
	return &harness.Regenerator{Model: m, Sandboxes: sandboxes, Sandbox: "curation", Tasks: tasks}, nil
}

// env is what an operation (internal/ops) runs with from the CLI: this project's store and
// settings, the flags' model choice and spend limit, and the terminal's confirmation.
func (a *app) env(cmd *cobra.Command) *ops.Env {
	e := cliEnv(cmd)
	e.Store, e.Out = a.store, a.out
	e.Client = func(role string) (*llm.Client, error) { return clientFromFlags(cmd, a, role) }
	e.Confirm = func(what string, est, limit float64) error { return a.confirmCost(cmd, what, est, limit) }
	e.Reviewer = a.cfg.reviewer
	e.AgentModel = func(role string, limit float64) (harness.Model, *llm.Budget, error) {
		return a.cfg.agentModel(role, false, limit)
	}
	return e
}

// cliEnv is the environment for operations that don't need the store (runs).
func cliEnv(cmd *cobra.Command) *ops.Env {
	e := &ops.Env{Project: project.Name, Out: cmd.OutOrStdout(), RegistryDir: defaultRegistryDir}
	e.Quality = func(path string) (quality.Config, error) {
		if path == "" {
			path = defaultQualityConfig
		}
		return loadQualityConfig(path)
	}
	e.Provider = providers.New
	e.SpendLimit, _ = cmd.Flags().GetFloat64("spend-limit")
	if cmd.Flags().Lookup("runs-dir") != nil {
		e.RunOptions = runOpts(cmd)
	}
	e.ConfirmRun = func(*runs.Plan) (bool, error) {
		confirmed, _ := cmd.Flags().GetBool("yes")
		if !confirmed {
			if f, ok := cmd.InOrStdin().(*os.File); ok && isTerminal(f) {
				fmt.Fprint(cmd.OutOrStdout(), "Start this billed job? [y/N] ")
				var ans string
				fmt.Fscanln(cmd.InOrStdin(), &ans)
				confirmed = strings.EqualFold(strings.TrimSpace(ans), "y")
			}
		}
		return confirmed, nil
	}
	return e
}
