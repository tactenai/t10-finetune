package harness

import (
	"context"
	"fmt"

	"t10-finetune/internal/curation"
)

// Regenerator continues sessions from a step for the review app's "regenerate from step".
type Regenerator struct {
	Model     Model
	Sandboxes map[string]SandboxConfig
	// Sandbox is used for sessions whose task (or harness) names no sandbox.
	Sandbox string
	Tasks   map[string]TaskSpec // by id, to find a session's sandbox and fixture
	Limits  Limits
}

// Regenerate returns the session with every step from step n replaced by a new
// continuation, and the model that wrote it. The record itself is not changed.
func (g *Regenerator) Regenerate(ctx context.Context, rec *curation.Record, n int) ([]curation.Message, string, float64, error) {
	i, step := -1, 0
	for k, m := range rec.Messages {
		if m.Role == "assistant" {
			step++
			if step == n {
				i = k
				break
			}
		}
	}
	if i < 0 {
		return nil, "", 0, fmt.Errorf("there is no step %d", n)
	}
	spec := TaskSpec{Task: Task{ID: rec.ID}, Sandbox: g.Sandbox}
	if t, ok := g.Tasks[rec.Provenance.TaskID]; ok {
		spec = t
	}
	sb, err := OpenForTask(ctx, g.Sandboxes, spec)
	if err != nil {
		return nil, "", 0, err
	}
	defer sb.Close()
	o, err := Continue(ctx, g.Model, sb, rec.Messages[:i], g.Limits)
	if err != nil {
		return nil, "", 0, err
	}
	if o.Steps == 0 {
		return nil, "", 0, fmt.Errorf("the model wrote nothing (%s: %s)", o.StopReason, o.StopDetail)
	}
	return o.Messages, o.Model, o.CostUSD, nil
}
