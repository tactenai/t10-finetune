package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/catalog"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/registry"
)

// scratchProject makes a scratch workspace with one project from template tmpl, changes
// into the project directory and returns it.
func scratchProject(t *testing.T, tmpl string) string {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	t.Chdir(root)
	t.Setenv("FT_PROJECT", "")
	ft(t, "project", "new", "demo", "--template", tmpl)
	dir := filepath.Join(root, "projects", "demo")
	t.Chdir(dir)
	return dir
}

// ft runs one CLI command in-process and returns its output.
func ft(t *testing.T, args ...string) string {
	t.Helper()
	defer keepCwd(t)()
	var out bytes.Buffer
	cmd := newRootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(""))
	c, err := cmd.ExecuteContextC(context.Background())
	if c != nil {
		indexArtifacts(c) // as main does
	}
	if err != nil {
		t.Fatalf("ft %s: %v\n%s", strings.Join(args, " "), err, out.String())
	}
	return out.String()
}

func ids(t *testing.T, state curation.State) []string {
	t.Helper()
	s, err := curation.Open("data/curation.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recs, err := s.List(context.Background(), curation.Filter{States: []curation.State{state}})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		out = append(out, r.ID)
	}
	return out
}

// TestEndToEnd runs the whole pipeline with the offline model and fake provider:
// import + generate -> quality -> scripted review (approvals and an accepted agent proposal)
// -> build -> submit -> eval -> gate -> registry.
func TestEndToEnd(t *testing.T) {
	work := scratchProject(t, "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(work, "fake-provider"))

	// Sourcing.
	ft(t, "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")
	ft(t, "source", "import", "data/examples/transcripts.txt", "--category", "support")
	ft(t, "source", "generate", "seeds", "--seed-file", "data/examples/seeds.jsonl", "--category", "returns", "-n", "30", "--fake", "--yes")
	ft(t, "source", "generate", "docs", "data/examples/refund-policy.md", "--per-passage", "3", "--category", "returns", "--fake", "--yes")
	ft(t, "source", "distill", "--fake", "--yes")

	// Quality pass.
	out := ft(t, "quality", "run", "--fake", "--yes")
	if !strings.Contains(out, "records matching evaluation data: 1") {
		t.Fatalf("expected the leaked transcript to be caught:\n%s", out)
	}
	queue := ids(t, curation.StateNeedsReview)
	if len(queue) < 20 {
		t.Fatalf("only %d records queued", len(queue))
	}

	// Review: an agent proposal accepted by the reviewer, one rejection, the rest approved.
	ft(t, "agent", "propose", queue[0], "add a short polite closing", "--fake")
	s, _ := curation.Open("data/curation.db")
	ps, _ := s.Proposals(context.Background(), curation.ProposalFilter{RecordID: queue[0]})
	s.Close()
	if len(ps) != 1 {
		t.Fatalf("%d proposals", len(ps))
	}
	ft(t, "review", "accept-proposal", fmt.Sprint(ps[0].ID))
	ft(t, "review", "reject", queue[1], "--reason", "answer not supported by policy")
	ft(t, "review", "approve", queue[0])
	ft(t, append([]string{"review", "approve"}, queue[2:]...)...)

	// Dataset, run, evaluation.
	// Splits follow the records' random IDs: a larger test split than the default is never empty.
	out = ft(t, "data", "build", "--train", "0.6", "--val", "0.1", "--test", "0.3")
	if !strings.Contains(out, "state:rejected 1") {
		t.Fatalf("rejected record not left out:\n%s", out)
	}
	ft(t, "run", "submit", "configs/example-fake.yaml", "--yes")
	again := ft(t, "run", "submit", "configs/example-fake.yaml", "--yes")
	if !strings.Contains(again, "already exists") {
		t.Fatalf("double submit started a job:\n%s", again)
	}
	runID := strings.Fields(ft(t, "run", "list"))[0]
	out = ft(t, "run", "status", runID, "--watch", "--interval", "1ms")
	if !strings.Contains(out, "succeeded") {
		t.Fatalf("run did not succeed:\n%s", out)
	}
	out = ft(t, "eval", "run", runID, "--fake", "--yes")
	if !strings.Contains(out, "gate: promote") {
		t.Fatalf("gate:\n%s", out)
	}

	// Registry and lineage.
	rec, err := registry.Find("registry", runID)
	if err != nil || rec.Decision != "promote" || rec.ModelID == "" || rec.JobID == "" {
		t.Fatalf("registry record %+v %v", rec, err)
	}
	out = ft(t, "registry", "lineage", rec.ModelID)
	if !strings.Contains(out, "approved by: alice") || !strings.Contains(out, rec.JobID) {
		t.Fatalf("lineage:\n%s", out)
	}
	if out := ft(t, "registry", "promoted"); !strings.Contains(out, runID) {
		t.Fatalf("promoted:\n%s", out)
	}
	ft(t, "registry", "check")

	// The accepted agent edit is in the trained data, authored by the agent and accepted by alice.
	s, _ = curation.Open("data/curation.db")
	defer s.Close()
	revs, _ := s.Revisions(context.Background(), queue[0])
	last := revs[len(revs)-1]
	if last.Author.Kind != curation.Agent || last.AcceptedBy != "alice" {
		t.Fatalf("agent revision %+v", last)
	}

	// The artifact index followed every command that wrote files.
	s2, err := curation.OpenProject("data/curation.db", project.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	kinds := map[string]int{}
	entries, _ := s2.Artifacts(context.Background(), "")
	for _, e := range entries {
		kinds[e.Kind]++
	}
	if kinds[curation.ArtifactDataset] != 1 || kinds[curation.ArtifactRun] != 1 || kinds[curation.ArtifactEvaluation] != 1 || kinds[curation.ArtifactModel] != 1 {
		t.Fatalf("index: %v", kinds)
	}
	if out := ft(t, "data", "reindex", "--check"); !strings.Contains(out, "index matches the files") {
		t.Fatalf("check:\n%s", out)
	}
	// A lost index row is found by the check and restored by reindex.
	ds, _ := s2.Artifacts(context.Background(), curation.ArtifactDataset)
	s2.DeleteArtifact(context.Background(), curation.ArtifactDataset, ds[0].Key)
	x := catalog.Index{Store: s2, Files: artifacts.Local{}}
	if ms, _ := x.Check(context.Background()); len(ms) != 1 || ms[0].Problem != "no index entry" {
		t.Fatalf("check after delete: %v", ms)
	}
	if out := ft(t, "data", "reindex"); !strings.Contains(out, "index rebuilt (1 fixed)") {
		t.Fatalf("reindex:\n%s", out)
	}
	if ms, _ := x.Check(context.Background()); len(ms) != 0 {
		t.Fatalf("after reindex: %v", ms)
	}
}

// TestDocumentedSessionImport runs the session-import commands exactly as docs/sourcing.md
// shows them, against the example files.
func TestDocumentedSessionImport(t *testing.T) {
	repo, _ := filepath.Abs("../..")
	doc, err := os.ReadFile(filepath.Join(repo, "docs", "sourcing.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(doc), "<!-- session-import-commands -->\n```sh\n")
	if !ok {
		t.Fatal("command block not found in docs/sourcing.md")
	}
	block, _, _ = strings.Cut(block, "```")
	scratchProject(t, "order-management")
	var outs []string
	for _, line := range strings.Split(strings.ReplaceAll(block, "\\\n", ""), "\n") {
		args := strings.Fields(line)
		if len(args) == 0 {
			continue
		}
		if args[0] != "bin/ft" {
			t.Fatalf("unexpected command %q", line)
		}
		outs = append(outs, ft(t, args[1:]...))
	}
	if len(outs) != 2 || !strings.Contains(outs[0], "3 records imported, 1 rows skipped") || !strings.Contains(outs[0], "line 4:") ||
		!strings.Contains(outs[1], "1 records imported, 0 rows skipped") || !strings.Contains(outs[1], "tool sets: ts_") {
		t.Fatalf("outputs:\n%s", strings.Join(outs, "\n---\n"))
	}
}

func TestPublishingChangedToolsFlagsApprovedSessions(t *testing.T) {
	scratchProject(t, "blank")
	t.Setenv("FT_REVIEWER", "alice")
	s, err := curation.Open("data/curation.db")
	if err != nil {
		t.Fatal(err)
	}
	sys, alice := curation.Author{Name: "importer", Kind: curation.System}, curation.Author{Name: "alice", Kind: curation.Human}
	v1, _ := s.PutToolSet(context.Background(), sys, "curation-mcp", "v1", []curation.ToolDef{{Name: "get_record"}})
	r, err := s.CreateRecord(context.Background(), sys, curation.NewRecord{ToolSet: v1.Hash, Provenance: curation.Provenance{Origin: curation.OriginImport}, Messages: []curation.Message{
		{Role: "user", Content: "What state is r_1 in?"},
		{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c1", Name: "get_record", Arguments: json.RawMessage(`{"id":"r_1"}`)}}},
		{Role: "tool", ToolCallID: "c1", Content: `{"state":"draft"}`},
		{Role: "assistant", Content: "It's a draft."},
	}})
	if err != nil {
		t.Fatal(err)
	}
	s.SetState(context.Background(), sys, r.ID, curation.StateNeedsReview, "checked")
	if err := s.SetState(context.Background(), alice, r.ID, curation.StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if out := ft(t, "data", "build"); strings.Contains(out, "outdated tool set") {
		t.Fatalf("warned before the tools changed:\n%s", out)
	}
	// The harness renames get_record to read_record and publishes its new tools.
	os.WriteFile("tools-v2.json", []byte(`{"tools":[{"name":"read_record","inputSchema":{"type":"object"}}]}`), 0o644)
	out := ft(t, "source", "tools", "tools-v2.json", "--harness", "curation-mcp", "--harness-version", "v2")
	if !strings.Contains(out, "1 approved sessions were made with older curation-mcp tools") {
		t.Fatalf("publish output:\n%s", out)
	}
	if out := ft(t, "data", "build"); !strings.Contains(out, "1 approved sessions use an outdated tool set") {
		t.Fatalf("build output:\n%s", out)
	}
	s, _ = curation.Open("data/curation.db")
	defer s.Close()
	if got, _ := s.Get(context.Background(), r.ID); got.State != curation.StateApproved {
		t.Fatal("publishing tools changed the session's state")
	}
}

// TestSessionRunPreviewMatchesDocs submits a run on a dataset with sessions and checks the
// preview line has the shape docs/runs.md shows.
func TestSessionRunPreviewMatchesDocs(t *testing.T) {
	repo, _ := filepath.Abs("../..")
	doc, _ := os.ReadFile(filepath.Join(repo, "docs", "runs.md"))
	_, block, ok := strings.Cut(string(doc), "<!-- session-preview -->\n```\n")
	if !ok {
		t.Fatal("preview sample not found in docs/runs.md")
	}
	sample, _, _ := strings.Cut(block, "\n")
	work := scratchProject(t, "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(work, "fake-provider"))
	s, _ := curation.Open("data/curation.db")
	sys, alice := curation.Author{Name: "importer", Kind: curation.System}, curation.Author{Name: "alice", Kind: curation.Human}
	ts, _ := s.PutToolSet(context.Background(), sys, "h", "", []curation.ToolDef{{Name: "get_record"}})
	off := false
	for i := 0; i < 30; i++ {
		msgs := []curation.Message{{Role: "user", Content: fmt.Sprintf("question %d", i)}, {Role: "assistant", Content: "answer " + fmt.Sprint(i)}}
		set := ""
		if i%5 == 0 {
			set = ts.Hash
			msgs = []curation.Message{{Role: "user", Content: fmt.Sprintf("look up r_%d", i)},
				{Role: "assistant", Content: "first try", Train: &off, ToolCalls: []curation.ToolCall{{ID: "a", Name: "get_record", Arguments: json.RawMessage(`{"id":"x"}`)}}},
				{Role: "tool", ToolCallID: "a", Content: "not found", IsError: true},
				{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "b", Name: "get_record", Arguments: json.RawMessage(fmt.Sprintf(`{"id":"r_%d"}`, i))}}},
				{Role: "tool", ToolCallID: "b", Content: `{"state":"draft"}`},
				{Role: "assistant", Content: "It's a draft."}}
		}
		r, err := s.CreateRecord(context.Background(), sys, curation.NewRecord{Messages: msgs, ToolSet: set, Provenance: curation.Provenance{Origin: curation.OriginImport}})
		if err != nil {
			t.Fatal(err)
		}
		s.SetState(context.Background(), sys, r.ID, curation.StateNeedsReview, "checked")
		s.SetState(context.Background(), alice, r.ID, curation.StateApproved, "")
	}
	s.Close()
	ft(t, "data", "build", "--train", "1", "--val", "0", "--test", "0")
	out := ft(t, "run", "submit", "configs/example-fake.yaml", "--yes")
	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "agent sessions:") {
			line = l
		}
	}
	digits := regexp.MustCompile(`\d+`)
	if line == "" || digits.ReplaceAllString(line, "#") != digits.ReplaceAllString(sample, "#") {
		t.Fatalf("preview line\n  %q\ndoesn't match the documented\n  %q\n%s", line, sample, out)
	}
	if !strings.Contains(line, "6 agent sessions: 12 assistant turns trained on, 6 masked") {
		t.Fatalf("counts: %s", line)
	}
}

// TestRolloutEvalOnFakeRun trains on sessions with the fake provider and evaluates the run
// as an agent with the documented command.
func TestRolloutEvalOnFakeRun(t *testing.T) {
	work := scratchProject(t, "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	t.Setenv("FT_FAKE_PROVIDER_DIR", filepath.Join(work, "fake-provider"))
	ft(t, "source", "import", "data/examples/sessions/openai-sessions.jsonl", "--format", "openai-tools",
		"--tools", "data/examples/sessions/curation-tools.json", "--harness", "curation-mcp")
	ft(t, "source", "import", "data/examples/faq.csv", "--user-field", "question", "--assistant-field", "answer", "--category-field", "topic")
	ft(t, "quality", "run", "--fake", "--yes")
	for _, id := range ids(t, curation.StateNeedsReview) {
		ft(t, "review", "approve", id)
	}
	ft(t, "data", "build", "--train", "1", "--val", "0", "--test", "0")
	ft(t, "run", "submit", "configs/example-fake-agent.yaml", "--yes")
	runID := strings.Fields(ft(t, "run", "list"))[0]
	ft(t, "run", "status", runID, "--watch", "--interval", "1ms")
	out := ft(t, "eval", "run", runID, "--fake", "--yes")
	for _, want := range []string{"rollouts: 5 held-out tasks × 1 attempts", "base ", "tuned ", "gate: reject", "task success: tuned"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	rolls, _ := filepath.Glob(filepath.Join("runs", runID, "eval", "rollouts", "*.json"))
	if len(rolls) != 10 {
		t.Fatalf("%d rollouts saved", len(rolls))
	}
	if again := ft(t, "eval", "recompute", runID, "--fake"); !strings.Contains(again, "rollouts: 5 held-out tasks") || !strings.Contains(again, "gate: reject") {
		t.Fatalf("recompute:\n%s", again)
	}
}

func TestRoundStartWithFakeModel(t *testing.T) {
	scratchProject(t, "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	out := ft(t, "round", "start", "--tasks", "data/tasks/curation-train.jsonl", "--fake", "--attempts", "2")
	if !strings.Contains(out, "8 sessions from dry-run") || !strings.Contains(out, "(done)") {
		t.Fatalf("%s", out)
	}
	if list := ft(t, "round", "list"); !strings.Contains(list, "dry-run") || !strings.Contains(list, "curation-train.jsonl@") {
		t.Fatalf("%s", list)
	}
	id := strings.Fields(ft(t, "round", "list"))[0]
	show := ft(t, "round", "show", id)
	// The dry-run agent solves nothing, so nothing is verified, queued or sampled.
	if !strings.Contains(show, "sessions: 8 (needs_review 0, draft 8") || !strings.Contains(show, "audit: 0 sampled") || !strings.Contains(show, "bulk approval allowed") {
		t.Fatalf("%s", show)
	}
	if out := ft(t, "round", "approve", id); !strings.Contains(out, "approved 0 sessions") || !strings.Contains(out, "skipped 8: not in the review queue (draft)") {
		t.Fatalf("%s", out)
	}
	if _, err := os.Stat("data/curation.db"); err != nil {
		t.Fatal(err)
	}
	// Held-out tasks are never used for rounds.
	if err := ftErr(t, "round", "start", "--tasks", "data/tasks/curation-test.jsonl", "--fake"); err == nil || !strings.Contains(err.Error(), "no training tasks") {
		t.Fatalf("held-out task set accepted: %v", err)
	}
}

func ftErr(t *testing.T, args ...string) error {
	t.Helper()
	defer keepCwd(t)()
	var out bytes.Buffer
	cmd := newRootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(""))
	return cmd.ExecuteContext(context.Background())
}

// TestDocumentedRoundCommands runs the round commands exactly as docs/sessions.md shows them.
func TestDocumentedRoundCommands(t *testing.T) {
	repo, _ := filepath.Abs("../..")
	doc, _ := os.ReadFile(filepath.Join(repo, "docs", "sessions.md"))
	_, block, ok := strings.Cut(string(doc), "<!-- round-commands -->\n```sh\n")
	if !ok {
		t.Fatal("round commands not found in docs/sessions.md")
	}
	block, _, _ = strings.Cut(block, "```")
	scratchProject(t, "order-management")
	t.Setenv("FT_REVIEWER", "alice")
	var outs []string
	for _, line := range strings.Split(strings.TrimSpace(block), "\n") {
		args := strings.Fields(line)
		if args[0] != "bin/ft" {
			t.Fatalf("unexpected command %q", line)
		}
		outs = append(outs, ft(t, args[1:]...))
	}
	if !strings.Contains(outs[0], "8 sessions from dry-run") || !strings.Contains(outs[1], "round_") {
		t.Fatalf("%s", strings.Join(outs, "\n---\n"))
	}
}

// keepCwd restores the working directory after an in-process command, which changes into
// the selected project's directory as the real binary does.
func keepCwd(t *testing.T) func() {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Chdir(wd); err != nil {
			t.Fatal(err)
		}
	}
}

// TestGenerateFromBrief makes drafts in a new project from a description alone.
func TestGenerateFromBrief(t *testing.T) {
	work := scratchProject(t, "blank")
	topics := filepath.Join(work, "topics.txt")
	if err := os.WriteFile(topics, []byte("late delivery\n\nwrong address\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := ft(t, "source", "generate", "brief", "--brief", "A returns assistant", "-n", "3", "--fake", "--yes")
	if !strings.Contains(out, "created 3 draft records") || !strings.Contains(out, "spent $") {
		t.Fatalf("output:\n%s", out)
	}
	if got := ids(t, curation.StateDraft); len(got) != 3 {
		t.Fatalf("%d drafts", len(got))
	}
	out = ft(t, "source", "generate", "brief", "--brief", "A returns assistant", "--topics-file", topics, "-n", "4", "--fake", "--yes")
	if !strings.Contains(out, "across 2 topics") || len(ids(t, curation.StateDraft)) != 7 {
		t.Fatalf("output:\n%s", out)
	}
}
