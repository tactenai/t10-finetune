package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/sales"
)

var update = flag.Bool("update", false, "rewrite golden files")

const salesPacks = "../../templates/sales-extractor/configs/packs"

// salesWorld writes a world file and returns its path.
func salesWorld(t *testing.T) (string, *sales.World, *sales.Pack) {
	t.Helper()
	p, err := sales.LoadPack(filepath.Join(salesPacks, "c74111.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	w, err := sales.GenerateWorld(p, sales.WorldOptions{Seed: 4})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), w.ID+".json")
	os.WriteFile(path, w.Encode(), 0o644)
	return path, w, p
}

// runExternalSalesServer is "the real application's MCP server" for the swap test: a
// separate process serving the same tool contract over stdio.
func runExternalSalesServer() {
	b, _ := os.ReadFile(os.Getenv("WORLD"))
	w, _ := sales.DecodeWorld(b)
	p, _ := sales.LoadPack(filepath.Join(os.Getenv("PACKS"), "c74111.yaml"))
	at, _ := time.Parse(time.RFC3339, os.Getenv("AS_OF"))
	SalesServer(p, sales.TakeSnapshot(w, at)).Run(context.Background(), &mcp.StdioTransport{})
}

func TestSalesSandboxDryRun(t *testing.T) {
	path, w, _ := salesWorld(t)
	at := w.Start.AddDate(0, 0, 30).Add(15 * time.Hour)
	sb, err := OpenForTask(ctx, map[string]SandboxConfig{"sales": {Name: "sales", Builtin: "sales", Packs: salesPacks}},
		TaskSpec{Task: Task{ID: "t1", Prompt: "x"}, Sandbox: "sales", Fixture: path, AsOf: at.Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	var names []string
	for _, d := range sb.Tools() {
		names = append(names, d.Name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "get_deal,get_person,get_today,propose_mutations,search_ledger,search_roster" {
		t.Fatalf("model-visible tools: %v", names)
	}
	before, _ := sb.Inspect(ctx, "dump_snapshot", nil)
	var snap sales.Snapshot
	json.Unmarshal([]byte(before.Content), &snap)
	if !snap.AsOf.Equal(at) {
		t.Fatalf("snapshot as of %s, want %s", snap.AsOf, at)
	}
	deal := snap.Deals[0].ID
	args, _ := json.Marshal(sales.Label{Mutations: []sales.Mutation{
		{Intent: "StageEvent", DealID: deal, Fields: map[string]string{"stage": "won_unsigned"}, Evidence: "中标了"},
		{Intent: "LogAction", DealID: deal, StakeholderID: "p_999", Fields: map[string]string{"action_type": "需求挖掘"}, Evidence: "见了"},
		{Intent: "CreateTodo", DealID: deal, Fields: map[string]string{"task": "送方案"}, DueDate: "2026-11-20", Evidence: "送方案"},
	}})
	r, err := sb.Call(ctx, sales.ToolName, args)
	if err != nil || r.IsError {
		t.Fatalf("%v %s", err, r.Content)
	}
	var res sales.DryRunResult
	json.Unmarshal([]byte(r.Content), &res)
	if res.Mutations[0].Tier != sales.TierAskFirst || res.Mutations[1].Error != sales.FlagUnknownEntity || res.Mutations[2].Tier != sales.TierWrite || res.Written {
		t.Fatalf("%s", r.Content)
	}
	after, _ := sb.Inspect(ctx, "dump_snapshot", nil)
	if before.Content != after.Content {
		t.Fatal("propose_mutations changed the snapshot")
	}
}

// TestContextGoldenAndExternalSwap: the context for one snapshot matches the golden file, and
// an external MCP sandbox serving the same tools produces the same context.
func TestContextGoldenAndExternalSwap(t *testing.T) {
	path, w, p := salesWorld(t)
	at := w.Start.AddDate(0, 0, 24).Add(10*time.Hour + 30*time.Minute)
	scope := sales.Scope{Kind: "deal", DealID: w.Deals[1].ID}
	contextVia := func(c SandboxConfig) string {
		t.Helper()
		sb, err := OpenForTask(ctx, map[string]SandboxConfig{"sales": c}, TaskSpec{Task: Task{ID: "t", Prompt: "x"}, Sandbox: "sales", Fixture: path, AsOf: at.Format(time.RFC3339)})
		if err != nil {
			t.Fatal(err)
		}
		defer sb.Close()
		cx, err := sales.BuildContext(ctx, SandboxCaller{sb}, p, scope)
		if err != nil {
			t.Fatal(err)
		}
		return cx.System
	}
	builtin := contextVia(SandboxConfig{Name: "sales", Builtin: "sales", Packs: salesPacks})
	golden := filepath.Join("testdata", "sales-context.golden")
	if *update {
		os.WriteFile(golden, []byte(builtin), 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, []byte(builtin)) {
		t.Fatalf("context differs from %s (run with -update after a deliberate change)", golden)
	}
	packs, _ := filepath.Abs(salesPacks)
	external := contextVia(SandboxConfig{Name: "sales", Command: []string{selfBinary(), "-test.run=^$"}, InspectTools: []string{"dump_snapshot"},
		Set: map[string]string{"HARNESS_SALES_MCP": "1", "WORLD": "{fixture}", "PACKS": packs, "AS_OF": "{as_of}"}})
	if external != builtin {
		t.Fatalf("external sandbox context differs:\n%s\n---\n%s", external, builtin)
	}
}

// TestExtractionVerifier: a correct label passes in the sandbox; a guessed one fails.
func TestExtractionVerifier(t *testing.T) {
	path, w, p := salesWorld(t)
	s := sales.NewSampler(p, w, 3, sales.ScenarioOptions{AmbiguousRate: 1})
	sc, err := s.Next()
	if err != nil {
		t.Fatal(err)
	}
	u, ev := sc.TemplateUtterance()
	l, _ := sc.LabelFor(ev)
	raw, _ := json.Marshal(ExtractionArgs{Scenario: sc.ID, Expected: sc.Expected})
	task := TaskSpec{Task: Task{ID: sc.ID, Prompt: u}, Sandbox: "sales", Fixture: path, AsOf: sc.RecordedAt.Format(time.RFC3339), Verifier: "extraction_label", VerifierArgs: raw}
	sbs := map[string]SandboxConfig{"sales": {Name: "sales", Builtin: "sales", Packs: salesPacks}}
	msgs := func(args json.RawMessage) []curation.Message {
		return []curation.Message{{Role: "system", Content: "ctx"}, {Role: "user", Content: sales.UserMessage(sc.RecordedAt, u)},
			{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c1", Name: sales.ToolName, Arguments: args}}}}
	}
	v, err := VerifyRecorded(ctx, sbs, task, msgs(l.Args()), quality.Rules{})
	if err != nil || v.Status != Pass {
		t.Fatalf("%+v %v", v, err)
	}
	guess := l
	guess.Question = nil
	v, _ = VerifyRecorded(ctx, sbs, task, msgs(guess.Args()), quality.Rules{})
	if v.Status != Fail || !strings.Contains(v.Reason, sales.FlagGuessed) {
		t.Fatalf("%+v", v)
	}
}
