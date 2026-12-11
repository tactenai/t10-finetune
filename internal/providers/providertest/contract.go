// Package providertest is the contract every provider adapter must pass. Adapter tests call
// Run with a provider wired to a fake or mocked backend.
package providertest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"t10-finetune/internal/datasets"
	"t10-finetune/internal/providers"
)

// Options tunes the contract run for a backend.
type Options struct {
	// Advance is called between polls so a mocked backend can move the job forward.
	Advance func()
	// MaxPolls bounds the wait for a terminal state (default 50).
	MaxPolls int
}

// Run checks the behavior every adapter must have.
func Run(t *testing.T, newProvider func(t *testing.T) providers.Provider, o Options) {
	if o.MaxPolls == 0 {
		o.MaxPolls = 50
	}
	if o.Advance == nil {
		o.Advance = func() {}
	}
	ctx := context.Background()

	data := filepath.Join(t.TempDir(), "train.jsonl")
	os.WriteFile(data, []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"}]}`+"\n"), 0o644)

	setup := func(t *testing.T) (providers.Provider, providers.Capabilities, providers.JobSpec) {
		p := newProvider(t)
		caps, err := p.Capabilities(ctx)
		if err != nil {
			t.Fatalf("Capabilities: %v", err)
		}
		if len(caps.BaseModels) == 0 || len(caps.Methods) == 0 || caps.ResultType == "" || caps.ExportFormat == "" {
			t.Fatalf("capabilities incomplete: %+v", caps)
		}
		if _, err := datasets.GetExporter(caps.ExportFormat); err != nil {
			t.Fatalf("export format: %v", err)
		}
		for _, m := range caps.BaseModels {
			if !m.ToolTraining {
				continue
			}
			// Declaring tool-call training needs a format that carries tool calls and weights.
			e, err := datasets.GetExporter(caps.SessionExportFormat)
			if _, ok := e.(datasets.SessionExporter); err != nil || !ok {
				t.Fatalf("%s declares tool-call training but session export format %q can't carry sessions", m.ID, caps.SessionExportFormat)
			}
		}
		ref, err := p.UploadDataset(ctx, data, "train")
		if err != nil || ref.ID == "" {
			t.Fatalf("UploadDataset: %+v %v", ref, err)
		}
		return p, caps, providers.JobSpec{BaseModel: caps.BaseModels[0].ID, Method: caps.Methods[0], TrainFile: ref,
			Hyperparameters: providers.Hyperparameters{Epochs: 1}, Suffix: "contract", IdempotencyKey: "contract-test"}
	}

	wait := func(t *testing.T, p providers.Provider, id string) providers.Job {
		for i := 0; i < o.MaxPolls; i++ {
			j, err := p.GetJob(ctx, id)
			if err != nil {
				t.Fatalf("GetJob: %v", err)
			}
			if !j.Status.Valid() {
				t.Fatalf("status %q is not a normalized state (provider said %q)", j.Status, j.ProviderStatus)
			}
			if j.Status.Terminal() {
				return j
			}
			o.Advance()
		}
		t.Fatalf("job %s did not finish in %d polls", id, o.MaxPolls)
		return providers.Job{}
	}

	t.Run("lifecycle", func(t *testing.T) {
		p, caps, spec := setup(t)
		est, err := p.EstimateCost(ctx, spec, providers.DatasetStats{TrainExamples: 100, TrainTokens: 50_000})
		if err != nil {
			t.Fatalf("EstimateCost: %v", err)
		}
		if est.Known && est.USD <= 0 {
			t.Fatalf("known estimate with no cost: %+v", est)
		}
		job, err := p.CreateJob(ctx, spec)
		if err != nil || job.ID == "" || !job.Status.Valid() {
			t.Fatalf("CreateJob: %+v %v", job, err)
		}
		if _, err := p.FetchResult(ctx, job.ID); !errors.Is(err, providers.ErrNotFinished) && job.Status != providers.StatusSucceeded {
			t.Fatalf("FetchResult before success: %v", err)
		}
		done := wait(t, p, job.ID)
		if done.Status != providers.StatusSucceeded {
			t.Fatalf("job ended %s: %s", done.Status, done.Message)
		}
		res, err := p.FetchResult(ctx, job.ID)
		if err != nil || res.Type != caps.ResultType || (res.ModelID == "" && res.URL == "") {
			t.Fatalf("FetchResult: %+v %v", res, err)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		p, _, spec := setup(t)
		spec.IdempotencyKey = "contract-cancel"
		job, err := p.CreateJob(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		c, err := p.CancelJob(ctx, job.ID)
		if err != nil {
			t.Fatalf("CancelJob: %v", err)
		}
		if c.Status != providers.StatusCancelled {
			deadline := time.Now().Add(time.Second)
			for c.Status != providers.StatusCancelled && time.Now().Before(deadline) {
				o.Advance()
				c, _ = p.GetJob(ctx, job.ID)
			}
		}
		if c.Status != providers.StatusCancelled {
			t.Fatalf("after cancel: %s", c.Status)
		}
	})

	t.Run("failure keeps provider message", func(t *testing.T) {
		p, _, spec := setup(t)
		spec.IdempotencyKey = "contract-fail"
		spec.ProviderOptions = map[string]any{"contract_force_failure": true}
		job, err := p.CreateJob(ctx, spec)
		if err != nil {
			// An adapter may reject the option up front; that is also a failure surfaced to the user.
			return
		}
		done := wait(t, p, job.ID)
		if done.Status != providers.StatusFailed || done.Message == "" {
			t.Fatalf("forced failure ended %s with message %q", done.Status, done.Message)
		}
	})

	t.Run("unknown job", func(t *testing.T) {
		p := newProvider(t)
		if _, err := p.GetJob(ctx, "does-not-exist"); err == nil {
			t.Fatal("GetJob on an unknown id succeeded")
		}
	})
}
