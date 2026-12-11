package river

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness/parse"
	"t10-finetune/internal/providers"
)

// DefaultGateFile records which River base models passed the tool-call gate. The adapter
// declares tool-call training only for models listed here (see ToolTrainingModels).
const DefaultGateFile = "configs/providers/river-toolcalls.yaml"

// GateResult is one model's passing tool-call gate run.
type GateResult struct {
	Model         string `yaml:"model"`
	RiverClient   string `yaml:"river_client"` // river-client version the gate ran with
	Parser        string `yaml:"parser"`       // tool-call parser family used for sampled calls
	TrainedTokens int    `yaml:"trained_tokens"`
	TotalTokens   int    `yaml:"total_tokens"`
	CheckedAt     string `yaml:"checked_at"`
}

// GateFile is the committed record of gate results.
type GateFile struct {
	Models []GateResult `yaml:"models"`
}

// gateSession is the fixed session the gate trains on: a tool call, its result, a masked
// retry, and a final answer.
func gateSession() ChatRequest {
	off := false
	return ChatRequest{
		Tools: []map[string]any{curation.ToolDef{Name: "get_record", Description: "Get a curation record by id.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)}.OpenAI()},
		Messages: []curation.Message{
			{Role: "user", Content: "Look up record r_1 and tell me its state."},
			{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "call_1", Name: "get_record", Arguments: json.RawMessage(`{"id":"r_1"}`)}}},
			{Role: "tool", ToolCallID: "call_1", Content: `{"id":"r_1","state":"draft"}`},
			{Role: "assistant", Content: "Checking once more.", Train: &off, ToolCalls: []curation.ToolCall{{ID: "call_2", Name: "get_record", Arguments: json.RawMessage(`{"id":"r_1"}`)}}},
			{Role: "tool", ToolCallID: "call_2", Content: `{"id":"r_1","state":"draft"}`},
			{Role: "assistant", Content: "Record r_1 is a draft."},
		},
	}
}

// RunToolCallGate checks that River can train and sample a base model with tool calls:
//  1. the renderer accepts tool definitions and tool results, has a tokenizer, and is
//     prefix-stable, so per-turn weights are exact;
//  2. weights are 1 only on kept assistant turns (the masked retry and the tool results get 0);
//  3. one LoRA forward_backward step on the session succeeds;
//  4. a sampled completion contains a tool call the model's parser can read.
//
// Steps 3 and 4 call River (and cost a little). It returns the result to record on success.
func RunToolCallGate(ctx context.Context, p *Provider, model string) (GateResult, error) {
	parser, err := parse.For(model)
	if err != nil {
		return GateResult{}, fmt.Errorf("step 4 needs a tool-call parser: %w", err)
	}
	sess := gateSession()
	ws, err := p.Weights(ctx, model, []ChatRequest{sess})
	if err != nil {
		return GateResult{}, fmt.Errorf("step 1 (render and tokenize): %w", err)
	}
	if err := checkGateWeights(ws[0]); err != nil {
		return GateResult{}, fmt.Errorf("step 2 (weights): %w", err)
	}
	step, err := p.toolgateStep(ctx, model, sess)
	if err != nil {
		return GateResult{}, fmt.Errorf("step 3 (forward_backward): %w", err)
	}
	prompt := ChatRequest{Tools: sess.Tools, Messages: sess.Messages[:1]}
	texts, err := (&Sampler{P: p, BaseModel: model}).ChatTexts(ctx, []ChatRequest{prompt}, 0, 256)
	if err != nil {
		return GateResult{}, fmt.Errorf("step 4 (sample): %w", err)
	}
	_, calls, err := parser.Parse(texts[0])
	if err != nil {
		return GateResult{}, fmt.Errorf("step 4 (parse sampled call): %w", err)
	}
	if len(calls) == 0 || calls[0].Name != "get_record" {
		return GateResult{}, fmt.Errorf("step 4: the model did not call get_record; it wrote %q", texts[0])
	}
	return GateResult{Model: model, RiverClient: step.RiverClient, Parser: parser.Name(),
		TrainedTokens: step.TrainedTokens, TotalTokens: step.TotalTokens, CheckedAt: time.Now().UTC().Format("2006-01-02")}, nil
}

func checkGateWeights(w SessionWeights) error {
	if len(w.Spans) != 3 {
		return fmt.Errorf("found %d assistant turns, want 3", len(w.Spans))
	}
	if !w.Spans[0].Trained || w.Spans[1].Trained || !w.Spans[2].Trained {
		return errors.New("train flags not applied to the right turns")
	}
	for i, s := range w.Spans {
		if s.End <= s.Start {
			return fmt.Errorf("assistant turn %d has no tokens", i+1)
		}
	}
	trained := 0
	for k, x := range w.Weights {
		in := false
		for _, s := range w.Spans {
			if s.Trained && k >= s.Start && k < s.End {
				in = true
			}
		}
		if (x != 0) != in {
			return fmt.Errorf("token %d has weight %v outside a kept assistant turn", k, x)
		}
		if x != 0 {
			trained++
		}
	}
	if trained == 0 {
		return errors.New("no token is trained")
	}
	return nil
}

type gateStep struct {
	Loss          *float64 `json:"loss"`
	TrainedTokens int      `json:"trained_tokens"`
	TotalTokens   int      `json:"total_tokens"`
	RiverClient   string   `json:"river_client"`
}

func (p *Provider) toolgateStep(ctx context.Context, model string, sess ChatRequest) (gateStep, error) {
	dir, err := os.MkdirTemp("", "river-gate-")
	if err != nil {
		return gateStep{}, err
	}
	defer os.RemoveAll(dir)
	worker := filepath.Join(dir, "worker.py")
	if err := os.WriteFile(worker, workerSource, 0o644); err != nil {
		return gateStep{}, err
	}
	b, _ := json.Marshal(sess)
	args := append(append([]string{}, p.Python[1:]...), worker, "toolgate", "--base-model", model)
	cmd := exec.CommandContext(ctx, p.Python[0], args...)
	cmd.Env = workerEnv(p.Env)
	cmd.Stdin = bytes.NewReader(b)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return gateStep{}, errors.New(lastLines(errb.String(), 1))
	}
	var st gateStep
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		return gateStep{}, fmt.Errorf("reading gate output: %w", err)
	}
	return st, nil
}

// LoadGateFile reads the gate record; a missing file means no model has passed.
func LoadGateFile(path string) (GateFile, error) {
	var g GateFile
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return g, err
	}
	err = yaml.Unmarshal(b, &g)
	return g, err
}

// RecordGate adds or replaces a model's result in the gate file.
func RecordGate(path string, r GateResult) error {
	g, err := LoadGateFile(path)
	if err != nil {
		return err
	}
	kept := g.Models[:0]
	for _, m := range g.Models {
		if m.Model != r.Model {
			kept = append(kept, m)
		}
	}
	g.Models = append(kept, r)
	sort.Slice(g.Models, func(i, j int) bool { return g.Models[i].Model < g.Models[j].Model })
	b, err := yaml.Marshal(g)
	if err != nil {
		return err
	}
	head := "# River base models that passed the tool-call gate (TestLiveToolCalls).\n" +
		"# Session datasets can only be trained on models listed here, with a river-client of\n" +
		"# the same major version. Re-run the gate after upgrading river-client.\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append([]byte(head), b...), 0o644)
}

// majorVersion returns the part of a version before the first dot.
func majorVersion(v string) string {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexByte(v, '.'); i >= 0 {
		return v[:i]
	}
	return v
}

// GateFilePath is where the adapter reads gate results: FT_RIVER_TOOLCALLS or DefaultGateFile.
func GateFilePath() string {
	if p := os.Getenv("FT_RIVER_TOOLCALLS"); p != "" {
		return p
	}
	return DefaultGateFile
}

// ClientVersion asks the worker's Python for the installed river-client version ("" if it
// can't be determined).
func (p *Provider) ClientVersion(ctx context.Context) string {
	p.versionOnce.Do(func() {
		dir, err := os.MkdirTemp("", "river-version-")
		if err != nil {
			return
		}
		defer os.RemoveAll(dir)
		worker := filepath.Join(dir, "worker.py")
		if os.WriteFile(worker, workerSource, 0o644) != nil {
			return
		}
		args := append(append([]string{}, p.Python[1:]...), worker, "version")
		cmd := exec.CommandContext(ctx, p.Python[0], args...)
		cmd.Env = workerEnv(p.Env)
		out, err := cmd.Output()
		if err == nil {
			p.clientVersion = strings.TrimSpace(string(out))
		}
	})
	return p.clientVersion
}

// ToolTrainingModels lists base models that passed the gate with a river-client of the same
// major version as the one installed.
func (p *Provider) ToolTrainingModels(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	g, err := LoadGateFile(GateFilePath())
	if err != nil || len(g.Models) == 0 {
		return out
	}
	installed := p.ClientVersion(ctx)
	if installed == "" {
		return out
	}
	for _, m := range g.Models {
		if majorVersion(m.RiverClient) == majorVersion(installed) {
			out[m.Model] = true
		}
	}
	return out
}

func (p *Provider) modelsWithGate(ctx context.Context) []providers.BaseModel {
	ok := p.ToolTrainingModels(ctx)
	out := make([]providers.BaseModel, len(BaseModels))
	for i, m := range BaseModels {
		m.ToolTraining = ok[m.ID]
		out[i] = m
	}
	return out
}

// preRunCheck renders the first agent session in a training file with the base model's
// template and parses each assistant turn's tool calls back out with the model's parser.
// If they don't come back as written, the tuned model would emit calls the harness can't
// read, so the job must not start. Chat-only files pass without a check.
func (p *Provider) preRunCheck(ctx context.Context, model, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var first []byte
	var row struct {
		Tools    []json.RawMessage `json:"tools"`
		Messages []struct {
			Role      string `json:"role"`
			ToolCalls []struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
				Function  *struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	for _, line := range bytes.Split(b, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &row) != nil {
			continue
		}
		hasCalls := false
		for _, m := range row.Messages {
			hasCalls = hasCalls || len(m.ToolCalls) > 0
		}
		if hasCalls {
			first = line
			break
		}
	}
	if first == nil {
		return nil
	}
	parser, err := parse.For(model)
	if err != nil {
		return fmt.Errorf("pre-run check: %w", err)
	}
	ws, err := p.weightsRaw(ctx, model, [][]byte{first})
	if err != nil {
		return fmt.Errorf("pre-run check: %w", err)
	}
	w := ws[0]
	for k, sp := range w.Spans {
		m := row.Messages[sp.Message]
		if len(m.ToolCalls) == 0 || k >= len(w.Turns) {
			continue
		}
		_, got, err := parser.Parse(w.Turns[k])
		if err == nil && len(got) != len(m.ToolCalls) {
			err = fmt.Errorf("found %d calls, the session has %d", len(got), len(m.ToolCalls))
		}
		for j := 0; err == nil && j < len(got); j++ {
			name, args := m.ToolCalls[j].Name, []byte(m.ToolCalls[j].Arguments)
			if f := m.ToolCalls[j].Function; f != nil {
				name, args = f.Name, []byte(f.Arguments)
			}
			if got[j].Name != name || !sameJSON(got[j].Arguments, args) {
				err = fmt.Errorf("call %d came back as %s %s, the session has %s %s", j+1, got[j].Name, got[j].Arguments, name, args)
			}
		}
		if err != nil {
			return fmt.Errorf("pre-run check: %s's chat template writes the tool calls of assistant turn %d in a way the %s parser doesn't read back (%v), so the tuned model's calls couldn't be parsed", model, k+1, parser.Name(), err)
		}
	}
	return nil
}

func sameJSON(a, b []byte) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	ja, _ := json.Marshal(va)
	jb, _ := json.Marshal(vb)
	return string(ja) == string(jb)
}
