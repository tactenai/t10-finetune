// Package ops holds the bodies of the commands that build, generate, check, train and
// evaluate: typed inputs, no cobra, no prompts. The CLI calls them with its flags and the
// terminal; the t10 module's worker calls them for jobs, with an estimate a person confirmed.
// Paths are relative to the project's folder, which is the working directory in both.
package ops

import (
	"errors"
	"io"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/runs"
)

// Env is what an operation runs with.
type Env struct {
	// Store is the project's store handle, with its reviewer list.
	Store *curation.Store
	// Project is the project's name, recorded in dataset versions and runs.
	Project string
	// Out receives the operation's progress and results, as the CLI prints them.
	Out io.Writer
	// Quality reads the project's quality settings from path ("" for configs/quality.yaml).
	Quality func(path string) (quality.Config, error)
	// Client builds the model client for a role (llm, judge, agent), recording its calls in
	// the store and stopping at the spend limit.
	Client func(role string) (*llm.Client, error)
	// Confirm is asked before paid work with what it is, its estimate and its spend limit; an
	// error stops the operation before anything is spent.
	Confirm func(what string, estUSD, limitUSD float64) error
	// ConfirmRun is asked before a billed fine-tuning job; false submits nothing.
	ConfirmRun func(plan *runs.Plan) (bool, error)
	// Provider builds a fine-tuning provider by name.
	Provider func(name string) (providers.Provider, error)
	// Reviewer is the person running the operation, for what they decide (seeds they wrote).
	Reviewer func() (curation.Author, error)
	// SpendLimit overrides a run config's rollout spend limit when above 0.
	SpendLimit float64
	// RunOptions are the run paths and switches (allow sensitive data, unknown cost).
	RunOptions runs.Options
	// RegistryDir is where registry records are written.
	RegistryDir string
}

// DefaultQualityConfig is a project's quality settings file.
const DefaultQualityConfig = "configs/quality.yaml"

// ErrNoEnv is returned for an operation missing a part of its Env.
var ErrNoEnv = errors.New("operation environment incomplete")

func (e *Env) registryDir() string {
	if e.RegistryDir != "" {
		return e.RegistryDir
	}
	return artifacts.Registry.Rel()
}

func (e *Env) runOptions() runs.Options {
	o := e.RunOptions
	if o.RunsDir == "" {
		o.RunsDir = artifacts.Runs.Rel()
	}
	if o.DatasetRoot == "" {
		o.DatasetRoot = artifacts.Datasets.Rel()
	}
	o.Project = e.Project
	return o
}
