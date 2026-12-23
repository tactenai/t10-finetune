package jobs

import (
	"cmp"
	"encoding/json"
)

// Locks say what a kind may not run beside, in one project (the store's lock is per project,
// so "quality" is quality:<project>). Kinds not here lock per target (LockFor).
var Locks = map[string]string{
	"source.import": "import", "source.generate.seeds": "generate", "source.generate.docs": "generate", "source.generate.brief": "generate", "source.distill": "generate",
	"quality.run": "quality", "quality.cross-check": "quality", "dataset.build": "dataset", "agent.bulk": "agent.bulk",
}

// LockFor is what a job may not run beside, in one project: the store refuses a second active
// job with the same key, naming it.
func LockFor(kind string, inputs json.RawMessage) string {
	if l, ok := Locks[kind]; ok {
		return l
	}
	var x struct {
		RunID    string `json:"run_id"`
		From     string `json:"from"`
		Settings string `json:"settings"`
		Config   string `json:"config"`
		World    string `json:"world"`
		Tasks    string `json:"tasks"`
	}
	json.Unmarshal(inputs, &x)
	switch kind {
	case "evaluation.run", "run.cancel", "run.resubmit":
		// Two kinds that change one run: one at a time. run.refresh only reads the provider's
		// status, and the module queues a run's evaluation from inside its refresh job, so it
		// keeps a key of its own.
		return "run:" + cmp.Or(x.RunID, x.From)
	case "source.generate.extraction":
		return "generate:" + x.World
	case "round.start":
		return "round:" + x.Tasks
	}
	return kind + ":" + cmp.Or(x.RunID, x.From, x.Settings, x.Config) // one per run, or per run settings
}
