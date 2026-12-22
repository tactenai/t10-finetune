package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"t10-finetune/internal/ops"
	"t10-finetune/internal/sourcing"
)

func newSourceCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "source", Short: "Import or generate candidate records"}

	var m sourcing.Mapping
	imp := &cobra.Command{
		Use:   "import FILE...",
		Short: "Import chat data (JSONL, CSV, transcripts) or agent sessions as draft records",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			m.Project = project.Name
			for _, f := range args {
				rep, err := sourcing.ImportFile(cmd.Context(), a.store, f, m)
				if err != nil {
					return err
				}
				fmt.Fprintf(a.out, "%s: %d records imported, %d rows skipped\n", f, len(rep.Created), len(rep.Errors))
				if len(rep.ToolSets) > 0 {
					fmt.Fprintf(a.out, "  tool sets: %s\n", strings.Join(rep.ToolSets, ", "))
				}
				for _, e := range rep.Errors {
					fmt.Fprintf(a.out, "  line %d: %s\n", e.Line, e.Reason)
				}
			}
			return nil
		},
	}
	imp.Flags().StringVar(&m.Format, "format", "", "jsonl, csv or transcript (default: from extension); openai-tools or anthropic for agent sessions; ft-records for records exported from another project")
	imp.Flags().StringVar(&m.ToolsFile, "tools", "", "sessions: the tool definitions the harness offered (OpenAI tools, MCP tools/list, or Anthropic tools JSON)")
	imp.Flags().StringVar(&m.Harness, "harness", "", "sessions: name of the agent harness the log came from")
	imp.Flags().StringVar(&m.HarnessVersion, "harness-version", "", "sessions: harness version, recorded with the tool set")
	imp.Flags().StringVar(&m.MessagesField, "messages-field", "", "JSONL field holding [{role, content}] (default messages)")
	imp.Flags().StringVar(&m.SystemField, "system-field", "", "field or column for a system prompt")
	imp.Flags().StringVar(&m.UserField, "user-field", "", "field or column for the user message")
	imp.Flags().StringVar(&m.AssistantField, "assistant-field", "", "field or column for the answer (may be empty: distill later)")
	imp.Flags().StringVar(&m.CategoryField, "category-field", "", "field or column holding the category")
	imp.Flags().StringVar(&m.Category, "category", "", "category for every imported record")

	var harnessName, harnessVersion string
	tools := &cobra.Command{
		Use:   "tools FILE",
		Short: "Publish a harness's current tool definitions (lists approved sessions they outdate)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			if harnessName == "" {
				return fmt.Errorf("--harness is required")
			}
			b, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			defs, err := sourcing.ParseToolDefs(b)
			if err != nil {
				return err
			}
			ts, err := a.store.PutToolSet(cmd.Context(), sourcing.Importer, harnessName, harnessVersion, defs)
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "tool set %s for %s (%d tools)\n", ts.Hash, harnessName, len(ts.Tools))
			out, err := a.store.ApprovedWithOlderToolSets(cmd.Context())
			if err != nil {
				return err
			}
			n := 0
			for _, o := range out {
				if o.Harness == harnessName {
					n++
				}
			}
			if n > 0 {
				fmt.Fprintf(a.out, "%d approved sessions were made with older %s tools: re-review them (Guidelines page)\n", n, harnessName)
			}
			return nil
		},
	}
	tools.Flags().StringVar(&harnessName, "harness", "", "harness the tools belong to")
	tools.Flags().StringVar(&harnessVersion, "harness-version", "", "harness version label")
	cmd.AddCommand(imp, tools, newGenerateCmd(), newDistillCmd())
	return cmd
}

func newGenerateCmd() *cobra.Command {
	gen := &cobra.Command{Use: "generate", Short: "Generate draft records with a model"}

	var seedIDs, instructions string
	var seedFile, category string
	var n, perCall int
	seeds := &cobra.Command{
		Use:   "seeds",
		Short: "Expand expert-written seed examples into many varied drafts",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			var ids []string
			if seedIDs != "" {
				ids = strings.Split(seedIDs, ",")
			}
			_, err = ops.GenerateSeeds(cmd.Context(), a.env(cmd), ops.SeedsInput{SeedIDs: ids, SeedFile: seedFile, N: n, SeedsPerCall: perCall, Category: category, Instructions: instructions})
			return err
		},
	}
	seeds.Flags().StringVar(&seedFile, "seed-file", "", "JSONL of expert-written examples to import and expand")
	seeds.Flags().StringVar(&seedIDs, "seeds", "", "comma-separated ids of existing records to use as seeds")
	seeds.Flags().IntVarP(&n, "n", "n", 50, "number of drafts to generate")
	seeds.Flags().IntVar(&perCall, "seeds-per-call", 3, "seed examples shown in each prompt")
	seeds.Flags().StringVar(&category, "category", "", "category for generated records (default: the seed's)")
	seeds.Flags().StringVar(&instructions, "instructions", "", "extra guidance for the generator")
	addSpendFlags(seeds)

	var perPassage, maxPassages, chunk int
	var docCategory, docInstructions string
	docs := &cobra.Command{
		Use:   "docs FILE...",
		Short: "Generate question-and-answer drafts grounded in documents",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			_, err = ops.GenerateDocs(cmd.Context(), a.env(cmd), ops.DocsInput{Paths: args, PerPassage: perPassage, MaxPassages: maxPassages, ChunkChars: chunk, Category: docCategory, Instructions: docInstructions})
			return err
		},
	}
	docs.Flags().IntVar(&perPassage, "per-passage", 3, "Q&A pairs per passage")
	docs.Flags().IntVar(&maxPassages, "max-passages", 0, "stop after this many passages (0 = all)")
	docs.Flags().IntVar(&chunk, "chunk-chars", 1500, "passage size in characters")
	docs.Flags().StringVar(&docCategory, "category", "", "category for generated records")
	docs.Flags().StringVar(&docInstructions, "instructions", "", "extra guidance for the generator")
	addSpendFlags(docs)

	var brief, briefFile, topicsFile, examplesFile, briefCategory, briefInstructions string
	var briefN int
	fromBrief := &cobra.Command{
		Use:   "brief",
		Short: "Write drafts from a description of the assistant, with no seeds or files",
		Long: `Write drafts from a description of the assistant you want. Give topics (one per line in
--topics-file) to spread the drafts across them, and example conversations (User:/Assistant:
turns, "---" between conversations, in --examples-file) to show the tone and format wanted.
Examples guide the model only; they don't become records.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if (brief == "") == (briefFile == "") {
				return fmt.Errorf("give the description with --brief or --brief-file")
			}
			text := brief
			if briefFile != "" {
				b, err := os.ReadFile(briefFile)
				if err != nil {
					return err
				}
				text = string(b)
			}
			var topics []string
			if topicsFile != "" {
				b, err := os.ReadFile(topicsFile)
				if err != nil {
					return err
				}
				for _, l := range strings.Split(string(b), "\n") {
					if l = strings.TrimSpace(l); l != "" {
						topics = append(topics, l)
					}
				}
			}
			var examples string
			if examplesFile != "" {
				b, err := os.ReadFile(examplesFile)
				if err != nil {
					return err
				}
				examples = string(b)
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			_, err = ops.GenerateBrief(cmd.Context(), a.env(cmd), ops.BriefInput{Brief: text, Topics: topics, Examples: examples, N: briefN, Category: briefCategory, Instructions: briefInstructions})
			return err
		},
	}
	fromBrief.Flags().StringVar(&brief, "brief", "", "what the assistant is for, how it answers, who asks")
	fromBrief.Flags().StringVar(&briefFile, "brief-file", "", "read the description from a file")
	fromBrief.Flags().StringVar(&topicsFile, "topics-file", "", "topics to cover, one per line")
	fromBrief.Flags().StringVar(&examplesFile, "examples-file", "", "example conversations showing the tone and format")
	fromBrief.Flags().IntVarP(&briefN, "n", "n", 20, "number of drafts to generate")
	fromBrief.Flags().StringVar(&briefCategory, "category", "", "category for generated records")
	fromBrief.Flags().StringVar(&briefInstructions, "instructions", "", "extra guidance for the generator")
	addSpendFlags(fromBrief)

	gen.AddCommand(seeds, docs, fromBrief)
	gen.AddCommand(newExtractionGenerateCmd())
	return gen
}

func newDistillCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "distill",
		Short: "Have a teacher model answer draft records that have no answer yet",
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			_, err = ops.Distill(cmd.Context(), a.env(cmd), ops.DistillInput{Limit: limit})
			return err
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "answer at most this many records")
	addSpendFlags(cmd)
	return cmd
}

func clientFromFlags(cmd *cobra.Command, a *app, role string) (*llmClient, error) {
	fake, _ := cmd.Flags().GetBool("fake")
	limit, _ := cmd.Flags().GetFloat64("spend-limit")
	c, err := a.cfg.client(role, fake, limit)
	if err != nil {
		return nil, err
	}
	a.recordCalls(c)
	return c, nil
}

func reportGen(a *app, rep *sourcing.GenReport, err error, verb string) error {
	if rep != nil {
		fmt.Fprintf(a.out, "%s %d draft records, skipped %d unusable replies, spent $%.4f\n", verb, len(rep.Created), rep.Skipped, rep.CostUSD)
		if rep.Stopped != "" {
			fmt.Fprintf(a.out, "stopped early: %s (records made so far are kept)\n", rep.Stopped)
		}
	}
	return err
}
