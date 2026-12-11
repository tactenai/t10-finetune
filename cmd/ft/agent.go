package main

import (
	"fmt"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"t10-finetune/internal/agent"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/reviewapp"
)

func init() {
	reviewAgent = func(cmd *cobra.Command, a *app) (reviewapp.Agent, error) {
		if off, _ := cmd.Flags().GetBool("no-agent"); off {
			return nil, nil
		}
		ag, err := newAgent(cmd, a)
		if err != nil {
			fmt.Fprintf(a.out, "agent panel off: %v\n", err)
			return nil, nil
		}
		return ag, nil
	}
}

func newAgent(cmd *cobra.Command, a *app) (*agent.Agent, error) {
	c, err := clientFromFlags(cmd, a, "agent")
	if err != nil {
		return nil, err
	}
	return &agent.Agent{Store: a.store, Client: c}, nil
}

func newAgentCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "agent", Short: "Ask the agent for edit proposals (it never applies or approves anything)"}

	propose := &cobra.Command{
		Use:   "propose RECORD-ID INSTRUCTION",
		Short: "Propose an edit to one record from a plain-language instruction",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			ag, err := newAgent(cmd, a)
			if err != nil {
				return err
			}
			p, err := ag.Propose(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "proposal #%d on %s: %s\nreview it at /records/%s in the review app\n", p.ID, p.RecordID, p.Explanation, p.RecordID)
			return nil
		},
	}
	addSpendFlags(propose)

	var state, category, origin, flag, instruction string
	var preview int
	bulk := &cobra.Command{Use: "bulk", Short: "Run one instruction over many records, preview first"}
	start := &cobra.Command{
		Use:   "start",
		Short: "Create a batch over filtered records and run the preview",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			who, err := a.cfg.reviewer()
			if err != nil {
				return err
			}
			items, err := reviewapp.Queue(cmd.Context(), a.store, reviewapp.QueueOptions{State: curation.State(state), Category: category, Origin: curation.Origin(origin), Flag: flag})
			if err != nil {
				return err
			}
			var ids []string
			for _, it := range items {
				ids = append(ids, it.Record.ID)
			}
			if len(ids) == 0 {
				return fmt.Errorf("no records match")
			}
			ag, err := newAgent(cmd, a)
			if err != nil {
				return err
			}
			est, err := ag.EstimateBulk(cmd.Context(), ids)
			if err != nil {
				return err
			}
			if err := a.confirmCost(cmd, fmt.Sprintf("agent instruction over %d records (preview %d first)", len(ids), preview), est, ag.Client.Budget.LimitUSD); err != nil {
				return err
			}
			res, err := ag.StartBulk(cmd.Context(), who, instruction, ids, preview)
			if err != nil {
				return err
			}
			printBulk(a, res)
			return nil
		},
	}
	start.Flags().StringVar(&instruction, "instruction", "", "what to change, in plain language (required)")
	start.Flags().StringVar(&state, "state", "", "records in this state (default needs_review)")
	start.Flags().StringVar(&category, "category", "", "only this category")
	start.Flags().StringVar(&origin, "origin", "", "only this origin")
	start.Flags().StringVar(&flag, "flag", "", "only records with this flag")
	start.Flags().IntVar(&preview, "preview", 5, "records to run before stopping for review")
	start.MarkFlagRequired("instruction")
	addSpendFlags(start)

	cont := &cobra.Command{
		Use:   "continue BATCH-ID",
		Short: "Run the rest of a batch after checking the preview",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			ag, err := newAgent(cmd, a)
			if err != nil {
				return err
			}
			b, err := a.store.GetBatch(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			done := map[string]bool{}
			for _, id := range b.DoneIDs {
				done[id] = true
			}
			var todo []string
			for _, id := range b.RecordIDs {
				if !done[id] {
					todo = append(todo, id)
				}
			}
			est, err := ag.EstimateBulk(cmd.Context(), todo)
			if err != nil {
				return err
			}
			if err := a.confirmCost(cmd, fmt.Sprintf("continue batch %s over %d records", b.ID, len(todo)), est, ag.Client.Budget.LimitUSD); err != nil {
				return err
			}
			res, err := ag.ContinueBulk(cmd.Context(), args[0], 0)
			if err != nil {
				return err
			}
			printBulk(a, res)
			return nil
		},
	}
	addSpendFlags(cont)
	bulk.AddCommand(start, cont)

	var n int
	variants := &cobra.Command{
		Use:   "variants RECORD-ID",
		Short: "Create draft variants of an approved record",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			ag, err := newAgent(cmd, a)
			if err != nil {
				return err
			}
			ids, err := ag.Variants(cmd.Context(), args[0], n)
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "added %d draft variants of %s; run `ft quality run` to queue them\n", len(ids), args[0])
			return nil
		},
	}
	variants.Flags().IntVarP(&n, "n", "n", 3, "number of variants")
	addSpendFlags(variants)

	suggest := &cobra.Command{
		Use:   "suggest-guideline",
		Short: "Suggest a guideline rule from repeated reviewer corrections",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			ag, err := newAgent(cmd, a)
			if err != nil {
				return err
			}
			g, err := ag.SuggestGuideline(cmd.Context(), category)
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "suggestion #%d (pending): %s\nevidence: %s\naccept it in the app's Guidelines page or with `ft agent suggestions accept %d`\n", g.ID, g.Addition, g.Evidence, g.ID)
			return nil
		},
	}
	suggest.Flags().StringVar(&category, "category", "", "only learn from corrections in this category")
	addSpendFlags(suggest)

	suggestions := &cobra.Command{Use: "suggestions", Short: "List, accept or reject guideline suggestions"}
	suggestions.AddCommand(&cobra.Command{
		Use: "list", Short: "List pending suggestions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			gs, err := a.store.GuidelineSuggestions(cmd.Context(), curation.SuggestionPending)
			if err != nil {
				return err
			}
			for _, g := range gs {
				fmt.Fprintf(a.out, "#%d %s\n    %s (%s)\n", g.ID, g.Addition, g.Evidence, g.Author)
			}
			if len(gs) == 0 {
				fmt.Fprintln(a.out, "no pending suggestions")
			}
			return nil
		},
	})
	for _, accept := range []bool{true, false} {
		accept := accept
		use := "reject ID"
		if accept {
			use = "accept ID"
		}
		suggestions.AddCommand(&cobra.Command{
			Use: use, Short: "Decide on a suggestion (reviewer only)", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				a, err := openApp(cmd)
				if err != nil {
					return err
				}
				who, err := a.cfg.reviewer()
				if err != nil {
					return err
				}
				id, err := strconv.ParseInt(args[0], 10, 64)
				if err != nil {
					return err
				}
				g, err := a.store.DecideGuidelineSuggestion(cmd.Context(), who, id, accept)
				if err != nil {
					return err
				}
				if g != nil {
					fmt.Fprintf(a.out, "published review guidelines v%d\n", g.Version)
				} else {
					fmt.Fprintln(a.out, "suggestion rejected")
				}
				return nil
			},
		})
	}

	var as string
	var withModel bool
	mcpCmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve the curation tools to an external agent over MCP (stdio)",
		Long: `Serve curation tools over MCP on stdin/stdout, for coding agents such as Claude Code.
Clients can read records and create proposals, drafts and guideline suggestions.
There is no tool to apply an edit, accept a proposal, or approve or reject a record.

It serves exactly one project, chosen like any other command (--project, FT_PROJECT, the
project directory you start it in, or the only project), and names it in its server info.

Register with Claude Code:
  claude mcp add ft-sales -- ft --project sales agent mcp --as claude-code`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			srv := &agent.MCPServer{Store: a.store, As: as, Project: project.Name}
			if withModel {
				if srv.Agent, err = newAgent(cmd, a); err != nil {
					return err
				}
			}
			return srv.Server().Run(cmd.Context(), &mcp.StdioTransport{})
		},
	}
	mcpCmd.Flags().StringVar(&as, "as", "client", "name for the connecting agent in the audit trail")
	mcpCmd.Flags().BoolVar(&withModel, "with-model", false, "also offer tools that use the configured model (agent_propose, agent_bulk)")
	mcpCmd.Flags().Bool("fake", false, "with --with-model: use the offline dry-run model")
	mcpCmd.Flags().Float64("spend-limit", 0, "with --with-model: spend limit for this session")

	cmd.AddCommand(propose, bulk, variants, suggest, suggestions, mcpCmd)
	return cmd
}

func printBulk(a *app, res *agent.BulkResult) {
	fmt.Fprintf(a.out, "batch %s: %d proposals, %d unchanged, %d failed, %d not yet run\n", res.Batch.ID, res.Proposed, res.NoChange, len(res.Failed), res.Remaining)
	for id, e := range res.Failed {
		fmt.Fprintf(a.out, "  %s: %s\n", id, e)
	}
	if res.Stopped != "" {
		fmt.Fprintf(a.out, "stopped early: %s\n", res.Stopped)
	}
	fmt.Fprintf(a.out, "review them at /batches/%s in the review app", res.Batch.ID)
	if res.Remaining > 0 {
		fmt.Fprintf(a.out, ", then: ft agent bulk continue %s", res.Batch.ID)
	}
	fmt.Fprintln(a.out)
}
