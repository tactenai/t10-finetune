package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/sales"
)

// openSales serves a world snapshot over in-process MCP: the read tools, a dry-run
// propose_mutations and the dump_snapshot inspect tool. Nothing a model does changes it.
func openSales(ctx context.Context, c SandboxConfig) (Sandbox, error) {
	w, p, err := loadWorldAndPack(c.Fixture, c.Packs)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", c.Name, err)
	}
	asOf := w.Start.AddDate(0, 0, w.Days)
	if c.AsOf != "" {
		if asOf, err = time.Parse(time.RFC3339, c.AsOf); err != nil {
			return nil, fmt.Errorf("sandbox %s: as_of: %w", c.Name, err)
		}
	}
	snap := sales.TakeSnapshot(w, asOf)
	server := SalesServer(p, snap)
	serverT, clientT := mcp.NewInMemoryTransports()
	sctx, stop := context.WithCancel(context.Background())
	ss, err := server.Connect(sctx, serverT, nil)
	if err != nil {
		stop()
		return nil, err
	}
	inspect := c.InspectTools
	if len(inspect) == 0 {
		inspect = sales.InspectTools
	}
	sb, err := newMCPSandbox(ctx, clientT, inspect, func() error { ss.Close(); stop(); return nil })
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", c.Name, err)
	}
	return &salesSandbox{mcpSandbox: sb, Pack: p, Snapshot: snap}, nil
}

// salesSandbox exposes its pack and snapshot to verifiers.
type salesSandbox struct {
	*mcpSandbox
	Pack     *sales.Pack
	Snapshot *sales.Snapshot
}

// SalesServer is the MCP server for a snapshot: the sandbox tool contract of docs/sales.md.
func SalesServer(p *sales.Pack, snap *sales.Snapshot) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "ft-sales-sandbox", Version: "0.1.0",
		Title: fmt.Sprintf("sales sandbox · %s as of %s", snap.World, snap.AsOf.Format(time.RFC3339))}, nil)
	for _, def := range sales.SandboxToolDefs(p) {
		def := def
		var schema map[string]any
		json.Unmarshal(def.InputSchema, &schema)
		s.AddTool(&mcp.Tool{Name: def.Name, Description: def.Description, InputSchema: schema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			v, err := sales.HandleTool(p, snap, def.Name, req.Params.Arguments)
			if err != nil {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
			}
			b, _ := json.Marshal(v)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil
		})
	}
	return s
}

// loadWorldAndPack reads a world file and the pack version it was made with.
func loadWorldAndPack(worldPath, packDir string) (*sales.World, *sales.Pack, error) {
	b, err := os.ReadFile(abs(worldPath))
	if err != nil {
		return nil, nil, fmt.Errorf("world: %w", err)
	}
	w, err := sales.DecodeWorld(b)
	if err != nil {
		return nil, nil, fmt.Errorf("world %s: %w", worldPath, err)
	}
	packs, err := sales.LoadPacks(abs(packDir))
	if err != nil {
		return nil, nil, err
	}
	p, ok := packs[w.Pack]
	if !ok {
		return nil, nil, fmt.Errorf("world %s uses pack %s, which is not in %s", w.ID, w.Pack, packDir)
	}
	if p.Version != w.PackVersion {
		return nil, nil, fmt.Errorf("world %s was made with %s version %d; %s has version %d", w.ID, w.Pack, w.PackVersion, filepath.Join(packDir), p.Version)
	}
	return w, p, nil
}

// SandboxCaller adapts a sandbox to sales.ToolCaller (context assembly through the tools).
type SandboxCaller struct{ Sandbox Sandbox }

// CallTool implements sales.ToolCaller.
func (c SandboxCaller) CallTool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	r, err := c.Sandbox.Call(ctx, name, args)
	if err != nil {
		return "", err
	}
	if r.IsError {
		return "", fmt.Errorf("%s: %s", name, r.Content)
	}
	return r.Content, nil
}

// ExtractionArgs are the verifier_args of an extraction task: the scenario's expected label.
type ExtractionArgs struct {
	Scenario string         `json:"scenario"`
	Scope    sales.Scope    `json:"scope"`
	Expected sales.Expected `json:"expected"`
	// TeacherLabelled tasks have no expected label: structure checks only.
	TeacherLabelled bool `json:"teacher_labelled,omitempty"`
}

// ExtractionLabelChecks runs the label checks on a recorded extraction session. snapshot is
// how the roster looked at recorded_at; skipEquality is set when a reviewer edited the label.
func ExtractionLabelChecks(p *sales.Pack, snap *sales.Snapshot, msgs []curation.Message, args ExtractionArgs, skipEquality bool, lim sales.CheckInput) []sales.Problem {
	var user string
	var call *curation.ToolCall
	calls := 0
	for i := range msgs {
		m := &msgs[i]
		if m.Role == "user" && user == "" {
			user = m.Content
		}
		for j := range m.ToolCalls {
			if m.ToolCalls[j].Name == sales.ToolName {
				calls++
				call = &m.ToolCalls[j]
			}
		}
	}
	if call == nil || calls != 1 {
		return []sales.Problem{{Flag: sales.FlagSchema, Mutation: -1, Detail: fmt.Sprintf("an extraction record has exactly one %s call; this one has %d", sales.ToolName, calls)}}
	}
	at, utt, err := sales.ParseUserMessage(user)
	if err != nil {
		return []sales.Problem{{Flag: sales.FlagSchema, Mutation: -1, Detail: err.Error()}}
	}
	in := lim
	in.Pack, in.Snapshot, in.Utterance, in.RecordedAt, in.Args, in.SkipEquality = p, snap, utt, at, call.Arguments, skipEquality
	if !args.TeacherLabelled {
		exp := args.Expected
		in.Expected = &exp
	}
	return sales.CheckLabel(in)
}

func init() {
	// extraction_label {scenario, expected}: the session's single propose_mutations call
	// passes every label check against the snapshot at recorded_at and, for scenario-first
	// records, equals the expected label.
	RegisterVerifier("extraction_label", func(ctx context.Context, env VerifyEnv, raw json.RawMessage) Verdict {
		sb, ok := env.Sandbox.(*salesSandbox)
		if !ok {
			// External sales sandboxes are checked by `ft quality run`, which loads the pack.
			return Verdict{Unverified, "this verifier runs in the built-in sales sandbox"}
		}
		var args ExtractionArgs
		if err := json.Unmarshal(raw, &args); err != nil {
			return Verdict{Unverified, "verifier_args: " + err.Error()}
		}
		if env.Outcome == nil {
			return Verdict{Unverified, "no session"}
		}
		probs := ExtractionLabelChecks(sb.Pack, sb.Snapshot, env.Outcome.Messages, args, false, sales.CheckInput{})
		if len(probs) == 0 {
			return Verdict{Pass, "the label passes every check"}
		}
		return fail("%s", problemsText(probs))
	})
}

func problemsText(ps []sales.Problem) string {
	s := ""
	for i, p := range ps {
		if i > 0 {
			s += "; "
		}
		s += p.String()
	}
	return s
}
