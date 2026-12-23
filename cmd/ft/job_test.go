package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/jobs"
	"t10-finetune/internal/ops"
)

func salesStore(t *testing.T, root string) *curation.Store {
	t.Helper()
	st, err := curation.OpenProject(filepath.Join(root, "projects", "sales", "data", "curation.db"), "sales")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// A job command is refused while another job changes the same thing, naming that job and who
// started it; commands' jobs show in `ft job list` and `ft job show`.
func TestCLIJobsRecordedAndRefused(t *testing.T) {
	root := newScratchWorkspace(t)
	t.Setenv("FT_REVIEWER", "felix")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	st := salesStore(t, root)

	in := json.RawMessage(`{"run_id":"r_20261207_a"}`)
	first, err := st.StartJob(context.Background(), "evaluation.run", jobs.LockFor("evaluation.run", in), in, curation.Author{Name: "alice", Kind: curation.Human}, "cli:elsewhere:1")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FT_REVIEWER", "bob")
	_, err = ftOut(t, "--project", "sales", "eval", "run", "r_20261207_a")
	if !errors.Is(err, curation.ErrJobConflict) || !strings.Contains(err.Error(), first.ID) || !strings.Contains(err.Error(), "started by alice") || !strings.Contains(err.Error(), "ft job cancel") {
		t.Fatalf("second eval run: %v", err)
	}

	// A command's own job: recorded with who ran it, its state and its log.
	out := ft(t, "--project", "sales", "quality", "run", "--fake", "--yes", "--no-judge")
	list := ft(t, "--project", "sales", "job", "list")
	var qid string
	for _, line := range strings.Split(list, "\n") {
		if f := strings.Fields(line); len(f) > 3 && f[1] == "quality.run" {
			qid = f[0]
			if f[2] != "succeeded" || f[3] != "bob" {
				t.Fatalf("quality job listed as %q", line)
			}
		}
	}
	if qid == "" || !strings.Contains(list, first.ID) {
		t.Fatalf("job list:\n%s", list)
	}
	show := ft(t, "--project", "sales", "job", "show", qid)
	if !strings.Contains(show, "state: succeeded") || !strings.Contains(show, "started by: bob") || !strings.Contains(show, "run by: cli:") || !strings.Contains(show, strings.TrimSpace(out)) {
		t.Fatalf("job show:\n%s\n(the command printed:\n%s)", show, out)
	}
}

// `ft job cancel` stops a running CLI job at its next item; what it made is kept.
func TestJobCancelStopsCLIJob(t *testing.T) {
	root := newScratchWorkspace(t)
	t.Setenv("FT_REVIEWER", "felix")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	old := cliJobHeartbeat
	cliJobHeartbeat = 10 * time.Millisecond
	defer func() { cliJobHeartbeat = old }()

	st := salesStore(t, root)
	var printed bytes.Buffer
	a := &app{cfg: &Config{Reviewer: "felix"}, store: st, out: &printed}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	made := 0
	errc := make(chan error, 1)
	go func() {
		errc <- a.asJob(cmd, "source.distill", ops.DistillInput{}, func(ctx context.Context, e *ops.Env) (any, error) {
			for i := 1; i <= 10000; i++ {
				if ctx.Err() != nil {
					fmt.Fprintf(e.Out, "stopped after %d\n", made)
					return map[string]int{"made": made}, ctx.Err()
				}
				made++
				fmt.Fprintf(e.Out, "made %d\n", i)
				e.Progress(i, 10000)
				time.Sleep(2 * time.Millisecond)
			}
			return nil, nil
		})
	}()
	var id string
	for end := time.Now().Add(5 * time.Second); id == "" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if js, _ := st.Jobs(context.Background(), 5); len(js) > 0 && js[0].State == curation.JobRunning && strings.Contains(js[0].Log, "made 3") {
			id = js[0].ID
		}
	}
	if id == "" {
		t.Fatal("the CLI job didn't start")
	}
	if out := ft(t, "--project", "sales", "job", "cancel", id); !strings.Contains(out, "asked job "+id) {
		t.Fatalf("cancel said %q", out)
	}
	var err error
	select {
	case err = <-errc:
	case <-time.After(5 * time.Second):
		t.Fatal("the CLI job didn't stop")
	}
	if err == nil || !strings.Contains(err.Error(), "was cancelled") {
		t.Fatalf("command returned %v", err)
	}
	j, _ := st.Job(context.Background(), id)
	if j.State != curation.JobCancelled || made >= 10000 || !strings.Contains(j.Log, fmt.Sprintf("stopped after %d", made)) || !strings.Contains(printed.String(), fmt.Sprintf("stopped after %d", made)) {
		t.Fatalf("job %s after %d made; log %q", j.State, made, j.Log)
	}
	if !strings.Contains(j.Worker, "cli:") || j.StartedBy != "felix" {
		t.Fatalf("worker %q, started by %q", j.Worker, j.StartedBy)
	}
}
