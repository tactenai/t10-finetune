package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"t10-finetune/internal/curation"
)

var ctx = context.Background()

// TestMain doubles as a stub MCP server when the test binary is started as a sandbox.
func TestMain(m *testing.M) {
	if os.Getenv("HARNESS_STUB_MCP") == "1" {
		runStubServer()
		return
	}
	if os.Getenv("HARNESS_SALES_MCP") == "1" {
		runExternalSalesServer()
		return
	}
	os.Exit(m.Run())
}

type empty struct{}

type namesOut struct {
	Names []string `json:"names"`
}

type stateOut struct {
	State string `json:"state"`
	Dir   string `json:"dir"`
}

func runStubServer() {
	s := mcp.NewServer(&mcp.Implementation{Name: "stub", Version: "0"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "env", Description: "Environment variable names."}, func(ctx context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, namesOut, error) {
		var names []string
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, namesOut{names}, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "read_state", Description: "Read the fixture state."}, func(ctx context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, stateOut, error) {
		b, _ := os.ReadFile("state.txt")
		wd, _ := os.Getwd()
		return nil, stateOut{strings.TrimSpace(string(b)), wd}, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "dump", Description: "Inspection only."}, func(ctx context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, stateOut, error) {
		return nil, stateOut{State: "dumped"}, nil
	})
	s.Run(context.Background(), &mcp.StdioTransport{})
}

func stubConfig() SandboxConfig {
	return SandboxConfig{
		Name:         "stub",
		Command:      []string{selfBinary(), "-test.run=^$"},
		Reset:        []string{"sh", "-c", "echo fixture-v1 > state.txt"},
		Env:          []string{"ALLOWED_VAR"},
		Set:          map[string]string{"HARNESS_STUB_MCP": "1", "DATA_DIR": "{workdir}/data"},
		InspectTools: []string{"dump"},
	}
}

func TestCommandSandboxEnvAllowList(t *testing.T) {
	t.Setenv("RIVER_API_KEY", "rv_secret")
	t.Setenv("FT_LLM_API_KEY", "sk-secret")
	t.Setenv("FT_REVIEWER", "felix")
	t.Setenv("OTHER_VAR", "not listed")
	t.Setenv("ALLOWED_VAR", "listed")
	sb, err := Open(ctx, stubConfig())
	if err != nil {
		t.Fatal(err)
	}
	res, err := sb.Call(ctx, "env", json.RawMessage(`{}`))
	if err != nil || res.IsError {
		t.Fatalf("%+v %v", res, err)
	}
	var out namesOut
	json.Unmarshal([]byte(res.Content), &out)
	has := map[string]bool{}
	for _, n := range out.Names {
		has[n] = true
	}
	for _, leaked := range []string{"RIVER_API_KEY", "FT_LLM_API_KEY", "FT_REVIEWER", "OTHER_VAR"} {
		if has[leaked] {
			t.Errorf("%s reached the sandbox", leaked)
		}
	}
	for _, want := range []string{"ALLOWED_VAR", "PATH", "HARNESS_STUB_MCP", "DATA_DIR"} {
		if !has[want] {
			t.Errorf("%s missing in the sandbox", want)
		}
	}

	// Reset ran in a fresh work dir; inspect tools are hidden from the model.
	st, _ := sb.Call(ctx, "read_state", nil)
	var state stateOut
	json.Unmarshal([]byte(st.Content), &state)
	if state.State != "fixture-v1" {
		t.Fatalf("reset not applied: %+v", state)
	}
	names := []string{}
	for _, d := range sb.Tools() {
		names = append(names, d.Name)
	}
	if strings.Join(names, ",") != "env,read_state" {
		t.Fatalf("model tools %v", names)
	}
	if r, _ := sb.Call(ctx, "dump", nil); !r.IsError {
		t.Fatal("model could call an inspection tool")
	}
	if r, _ := sb.Inspect(ctx, "dump", nil); r.IsError || !strings.Contains(r.Content, "dumped") {
		t.Fatalf("inspect: %+v", r)
	}
	if err := sb.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state.Dir); !os.IsNotExist(err) {
		t.Fatalf("work dir %s not removed", state.Dir)
	}
}

func TestSandboxConfigRefusesOwnCredentials(t *testing.T) {
	c := stubConfig()
	c.Env = []string{"RIVER_API_KEY", "FT_LLM_API_KEY"}
	c.Set["FT_REVIEWER"] = "x"
	err := c.Validate()
	if err == nil || strings.Count(err.Error(), "never passed") != 3 {
		t.Fatalf("got %v", err)
	}
}

func TestLoadSandboxesListsEveryProblem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sandboxes.yaml")
	os.WriteFile(path, []byte(`sandboxes:
  - name: a
  - name: b
    builtin: curation
  - name: c
    builtin: other
    command: [x]
`), 0o644)
	_, err := LoadSandboxes(path)
	for _, want := range []string{"set builtin or command", "needs a fixture", "not both"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestShippedSandboxConfigs(t *testing.T) {
	// configs/sandboxes.yaml loads, and its curation sandbox opens on the shipped fixture.
	cfgs, err := LoadSandboxes("../../templates/order-management/configs/sandboxes.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := cfgs["curation"]
	c.Fixture = "../../templates/order-management/" + c.Fixture
	sb, err := Open(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	store, _ := CurationStore(sb)
	recs, _ := store.List(ctx, curation.Filter{})
	if len(recs) != 10 {
		t.Fatalf("fixture has %d records", len(recs))
	}
	// The sample in docs/sessions.md is a valid sandbox definition.
	doc, err := os.ReadFile("../../docs/sessions.md")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(doc), "<!-- sandbox-example -->\n```yaml\n")
	if !ok {
		t.Fatal("sandbox example not found")
	}
	block, _, _ = strings.Cut(block, "```")
	path := filepath.Join(t.TempDir(), "s.yaml")
	os.WriteFile(path, []byte(block), 0o644)
	if got, err := LoadSandboxes(path); err != nil || got["my-harness"].Reset == nil {
		t.Fatalf("doc example: %v %v", got, err)
	}
}

// selfBinary is this test binary's absolute path, so a sandbox started in another folder
// finds it (the t10 image runs tests as ./.t10.test).
func selfBinary() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return os.Args[0]
}
