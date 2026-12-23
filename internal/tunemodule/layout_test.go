package tunemodule

import (
	"encoding/json"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
)

func TestCurrentTab(t *testing.T) {
	base := "/t/ten_acme/p/my%20project"
	for path, want := range map[string]string{
		base:                            base,
		base + "/start/dataset.build":   base + "/jobs",
		base + "/jobs/job_1":            base + "/jobs",
		base + "/uploads/abc":           base + "/uploads",
		base + "/run-settings/x":        base + "/run-settings",
		base + "/compare":               base + "/compare",
		base + "/review/queue":          "",
		base + "/evaluations/run-1":     "",
		"/t/ten_acme/p/my%20projectile": "",
	} {
		if got := currentTab(base, path); got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
}

func TestGapSince(t *testing.T) {
	m := datasets.Manifest{Revisions: map[string]int64{"a": 1, "b": 1, "c": 1},
		// Two approved records left out on purpose; drafts don't count.
		Excluded: map[string]int{"duplicate": 1, "contaminated": 1, "state:draft": 12}}
	same := map[string]int64{"a": 1, "b": 1, "c": 1, "dup": 1, "overlap": 1}
	if g := gapSince(m, same); g.any() {
		t.Fatalf("nothing changed: %+v", g)
	}
	changed := map[string]int64{"a": 2, "b": 1, "dup": 1, "overlap": 1, "new1": 1, "new2": 1}
	if g := gapSince(m, changed); g != (versionGap{New: 2, Edited: 1, Removed: 1}) {
		t.Fatalf("%+v", g)
	}
	if g := gapSince(m, nil); g.any() {
		t.Fatal("unknown approvals give a gap")
	}
}

// Progress is the last whole line, however the output is cut into writes.
func TestProgressIsAWholeLine(t *testing.T) {
	l := &jobLog{}
	for _, p := range []string{"run run-1: pending (provider: queued", ", job ft-2", ")\n", "  next "} {
		l.Write([]byte(p))
	}
	if l.Last() != "run run-1: pending (provider: queued, job ft-2)" {
		t.Fatalf("%q", l.Last())
	}
}

func TestMadeLinks(t *testing.T) {
	v := module.View{Lang: "en"}
	ok := func(kind, result string) *curation.Job {
		return &curation.Job{Kind: kind, State: curation.JobSucceeded, Result: json.RawMessage(result)}
	}
	base := "/t/ten_acme/p/my%20p"
	for _, c := range []struct {
		j    *curation.Job
		href string
	}{
		{ok("source.generate.brief", `{}`), base + "/review/queue?state=draft"},
		{ok("quality.run", `{}`), base + "/review/queue"},
		{ok("dataset.build", `{"version":"abc123"}`), base + "/start/run.submit?dataset=abc123"},
		{ok("run.submit", `{"run_id":"run-1"}`), base + "/runs/run-1"},
		{ok("evaluation.run", `{"run_id":"run-1"}`), base + "/evaluations/run-1"},
		{&curation.Job{Kind: "evaluation.run", State: curation.JobFailed, Result: json.RawMessage(`{"run_id":"run-1"}`)}, ""},
	} {
		m := made(v, "ten_acme", "my p", c.j)
		switch {
		case c.href == "" && m != nil:
			t.Errorf("%s: %+v", c.j.Kind, m)
		case c.href != "" && (m == nil || m.Href != c.href):
			t.Errorf("%s: %+v, want %s", c.j.Kind, m, c.href)
		}
	}
}
