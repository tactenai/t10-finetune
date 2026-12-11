// Package harness runs a model as an agent: it offers the model a sandbox's tools, executes
// the calls the model makes against the sandbox, and records the complete session. Rollout
// evaluation, self-training rounds and "regenerate from a step" all use it.
//
// A sandbox is an MCP server running on fixture data, never on live data: the built-in
// curation sandbox serves the curation tools over a copy of a fixture store, and any other
// harness plugs in as an MCP stdio command with a reset command that restores its fixtures.
package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"

	"t10-finetune/internal/curation"
)

// ToolResult is what a tool returned, as the model will see it.
type ToolResult struct {
	Content string
	IsError bool
}

// Sandbox is one fresh, disposable environment for a single run.
type Sandbox interface {
	// Tools lists the tools offered to the model.
	Tools() []curation.ToolDef
	// Call runs one of the offered tools.
	Call(ctx context.Context, name string, args json.RawMessage) (ToolResult, error)
	// Inspect runs any tool the sandbox serves, including read-only inspection tools that are
	// hidden from the model; verifiers use it to read the end state.
	Inspect(ctx context.Context, name string, args json.RawMessage) (ToolResult, error)
	// Close stops the sandbox and discards its state.
	Close() error
}

// SandboxConfig defines a sandbox in configs/sandboxes.yaml. Either Builtin or Command is set.
type SandboxConfig struct {
	Name string `yaml:"name"`
	// Builtin names a sandbox implemented in ft: "curation" (the curation MCP tools over a
	// copy of Fixture, a curation store) or "sales" (the sales read tools and a dry-run
	// propose_mutations over a snapshot of Fixture, a synthetic world file, as of AsOf).
	Builtin string `yaml:"builtin,omitempty"`
	Fixture string `yaml:"fixture,omitempty"`
	// Packs is the directory of company packs (sales sandbox).
	Packs string `yaml:"packs,omitempty"`
	// AsOf is the snapshot time a task sets (TaskSpec.as_of); external commands get it as
	// "{as_of}" in Command and Reset.
	AsOf string `yaml:"-"`
	// Command starts an MCP server on stdio. "{workdir}" is replaced by a fresh empty
	// directory for this run (removed afterwards).
	Command []string `yaml:"command,omitempty"`
	// Reset runs before Command, in the work dir, to restore fixture data.
	Reset []string `yaml:"reset,omitempty"`
	// Env lists environment variables passed through to the sandbox. Only PATH, HOME, TMPDIR,
	// LANG, LC_ALL and TZ pass otherwise. ft's own credentials can never be passed.
	Env []string `yaml:"env,omitempty"`
	// Set gives fixed environment values.
	Set map[string]string `yaml:"set,omitempty"`
	// InspectTools are served tools hidden from the model, for verifiers.
	InspectTools []string `yaml:"inspect_tools,omitempty"`
	// StartTimeout bounds startup (default 30s).
	StartTimeout time.Duration `yaml:"start_timeout,omitempty"`
}

// baseEnv always passes: what most programs need to start, and nothing secret.
var baseEnv = []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "TZ"}

// neverPass reports whether an environment variable belongs to ft itself (model and River
// credentials, the reviewer's identity) and so must never reach a sandbox.
func neverPass(name string) bool {
	return name == "RIVER_API_KEY" || strings.HasPrefix(name, "FT_")
}

// Validate lists every problem in the config.
func (c SandboxConfig) Validate() error {
	var errs []string
	if c.Name == "" {
		errs = append(errs, "name is required")
	}
	switch {
	case c.Builtin != "" && len(c.Command) > 0:
		errs = append(errs, "set builtin or command, not both")
	case c.Builtin == "" && len(c.Command) == 0:
		errs = append(errs, "set builtin or command")
	case c.Builtin != "" && c.Builtin != "curation" && c.Builtin != "sales":
		errs = append(errs, fmt.Sprintf("unknown builtin %q (curation or sales)", c.Builtin))
	case c.Builtin == "sales" && c.Packs == "":
		errs = append(errs, "the sales sandbox needs packs (the pack directory)")
	case c.Builtin == "curation" && c.Fixture == "":
		errs = append(errs, "the curation sandbox needs a fixture store")
	}
	for _, e := range c.Env {
		if neverPass(e) {
			errs = append(errs, fmt.Sprintf("env %s: ft's own credentials and settings are never passed to a sandbox", e))
		}
	}
	for k := range c.Set {
		if neverPass(k) {
			errs = append(errs, fmt.Sprintf("set %s: ft's own credentials and settings are never passed to a sandbox", k))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("sandbox %q: %s", c.Name, strings.Join(errs, "; "))
	}
	return nil
}

// SandboxFile is configs/sandboxes.yaml.
type SandboxFile struct {
	Sandboxes []SandboxConfig `yaml:"sandboxes"`
}

// LoadSandboxes reads sandbox definitions; paths in them are relative to the file's directory's
// parent project root, i.e. as written (ft runs from the project root).
func LoadSandboxes(path string) (map[string]SandboxConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f SandboxFile
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	out := map[string]SandboxConfig{}
	var errs []string
	for _, c := range f.Sandboxes {
		if err := c.Validate(); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if _, dup := out[c.Name]; dup {
			errs = append(errs, fmt.Sprintf("sandbox %q is defined twice", c.Name))
		}
		out[c.Name] = c
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s: %s", path, strings.Join(errs, "; "))
	}
	return out, nil
}

// Open starts a fresh sandbox.
func Open(ctx context.Context, c SandboxConfig) (Sandbox, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if c.Builtin == "curation" {
		return openCuration(ctx, c)
	}
	if c.Builtin == "sales" {
		return openSales(ctx, c)
	}
	return openCommand(ctx, c)
}

// sandboxEnv builds the child environment from the allow-list.
func sandboxEnv(c SandboxConfig, workdir string) []string {
	allowed := append(append([]string{}, baseEnv...), c.Env...)
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains(allowed, k) && !neverPass(k) {
			env = append(env, kv)
		}
	}
	for k, v := range c.Set {
		if !neverPass(k) {
			env = append(env, k+"="+expand([]string{v}, workdir, c.AsOf, c.Fixture)[0])
		}
	}
	return env
}

// expand fills "{workdir}", "{as_of}" (the task's snapshot time) and "{fixture}" (the task's
// fixture, absolute) in a command.
func expand(args []string, workdir, asOf, fixture string) []string {
	if fixture != "" {
		fixture = abs(fixture)
	}
	r := strings.NewReplacer("{workdir}", workdir, "{as_of}", asOf, "{fixture}", fixture)
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = r.Replace(a)
	}
	return out
}

// mcpSandbox is a sandbox reached through an MCP client session.
type mcpSandbox struct {
	session *mcp.ClientSession
	tools   []curation.ToolDef
	served  map[string]bool
	cleanup []func() error
}

func newMCPSandbox(ctx context.Context, t mcp.Transport, inspect []string, cleanup ...func() error) (*mcpSandbox, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "ft-harness", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, t, nil)
	if err != nil {
		for _, f := range cleanup {
			f()
		}
		return nil, fmt.Errorf("connecting to sandbox: %w", err)
	}
	sb := &mcpSandbox{session: session, served: map[string]bool{}, cleanup: cleanup}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			sb.Close()
			return nil, fmt.Errorf("listing sandbox tools: %w", err)
		}
		sb.served[tool.Name] = true
		if slices.Contains(inspect, tool.Name) {
			continue
		}
		schema, _ := json.Marshal(tool.InputSchema)
		sb.tools = append(sb.tools, curation.ToolDef{Name: tool.Name, Description: tool.Description, InputSchema: schema})
	}
	for _, name := range inspect {
		if !sb.served[name] {
			sb.Close()
			return nil, fmt.Errorf("inspect tool %q is not served by the sandbox", name)
		}
	}
	return sb, nil
}

func (s *mcpSandbox) Tools() []curation.ToolDef { return s.tools }

func (s *mcpSandbox) Call(ctx context.Context, name string, args json.RawMessage) (ToolResult, error) {
	if !slices.ContainsFunc(s.tools, func(d curation.ToolDef) bool { return d.Name == name }) {
		return ToolResult{Content: fmt.Sprintf("unknown tool %q", name), IsError: true}, nil
	}
	return s.Inspect(ctx, name, args)
}

func (s *mcpSandbox) Inspect(ctx context.Context, name string, args json.RawMessage) (ToolResult, error) {
	var in map[string]any
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return ToolResult{Content: "arguments are not a JSON object: " + err.Error(), IsError: true}, nil
		}
	}
	res, err := s.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: in})
	if err != nil {
		if ctx.Err() != nil {
			return ToolResult{}, ctx.Err()
		}
		// Protocol-level failures (for example arguments the server rejects) are shown to the
		// model as tool errors, the way a harness would surface them.
		return ToolResult{Content: err.Error(), IsError: true}, nil
	}
	return ToolResult{Content: resultText(res), IsError: res.IsError}, nil
}

// resultText is the structured result as JSON when present, else the text content.
func resultText(r *mcp.CallToolResult) string {
	if r.StructuredContent != nil {
		if b, err := json.Marshal(r.StructuredContent); err == nil {
			return string(b)
		}
	}
	var parts []string
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (s *mcpSandbox) Close() error {
	var errs []error
	if s.session != nil {
		errs = append(errs, s.session.Close())
	}
	for _, f := range s.cleanup {
		errs = append(errs, f())
	}
	return errors.Join(errs...)
}

// openCommand starts an external MCP server in a fresh work dir after running Reset.
func openCommand(ctx context.Context, c SandboxConfig) (Sandbox, error) {
	workdir, err := os.MkdirTemp("", "ft-sandbox-")
	if err != nil {
		return nil, err
	}
	cleanup := func() error { return os.RemoveAll(workdir) }
	env := sandboxEnv(c, workdir)
	timeout := c.StartTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if len(c.Reset) > 0 {
		rctx, cancel := context.WithTimeout(ctx, timeout)
		args := expand(c.Reset, workdir, c.AsOf, c.Fixture)
		reset := exec.CommandContext(rctx, args[0], args[1:]...)
		reset.Dir, reset.Env = workdir, env
		out, err := reset.CombinedOutput()
		cancel()
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("sandbox %s reset: %v: %s", c.Name, err, strings.TrimSpace(string(out)))
		}
	}
	args := expand(c.Command, workdir, c.AsOf, c.Fixture)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir, cmd.Env = workdir, env
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	sb, err := newMCPSandbox(cctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: 2 * time.Second}, c.InspectTools, cleanup)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", c.Name, err)
	}
	return sb, nil
}

// abs resolves p against the working directory (sandbox paths are relative to the project).
func abs(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}
