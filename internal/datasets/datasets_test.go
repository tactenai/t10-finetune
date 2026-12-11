package datasets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
)

var (
	ctx      = context.Background()
	alice    = curation.Author{Name: "alice", Kind: curation.Human}
	importer = curation.Author{Name: "importer", Kind: curation.System}
)

func store(t *testing.T) *curation.Store {
	t.Helper()
	s, err := curation.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func approved(t *testing.T, s *curation.Store, q, a string) *curation.Record {
	t.Helper()
	r, err := s.CreateRecord(ctx, importer, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: a}},
		Category: "returns", Provenance: curation.Provenance{Origin: curation.OriginImport}})
	if err != nil {
		t.Fatal(err)
	}
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, r.ID, curation.StateNeedsReview, "passed automatic checks")
	if err := s.SetState(ctx, alice, r.ID, curation.StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBuildOnlyApprovedAndReportsExcluded(t *testing.T) {
	s := store(t)
	for i := 0; i < 20; i++ {
		approved(t, s, fmt.Sprintf("question %d", i), fmt.Sprintf("answer %d", i))
	}
	s.CreateRecord(ctx, importer, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: "draft"}}, Provenance: curation.Provenance{Origin: curation.OriginImport}})
	rej, _ := s.CreateRecord(ctx, importer, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: "bad"}, {Role: "assistant", Content: "x"}}, Provenance: curation.Provenance{Origin: curation.OriginImport}})
	s.SetState(ctx, alice, rej.ID, curation.StateRejected, "wrong")
	v, err := Build(ctx, s, BuildOptions{OutDir: t.TempDir(), Seed: 7})
	if err != nil {
		t.Fatal(err)
	}
	m := v.Manifest
	if m.Counts[Train]+m.Counts[Val]+m.Counts[Test] != 20 || m.Excluded["state:draft"] != 1 || m.Excluded["state:rejected"] != 1 {
		t.Fatalf("manifest %+v", m)
	}
	recs, _ := v.Records(Train)
	if len(recs) == 0 || recs[0].Metadata.RevisionID == 0 || recs[0].Metadata.Provenance.Origin != curation.OriginImport {
		t.Fatalf("record %+v", recs[0])
	}
}

func TestBuildIsDeterministicAndFrozen(t *testing.T) {
	s := store(t)
	var ids []string
	for i := 0; i < 10; i++ {
		ids = append(ids, approved(t, s, fmt.Sprintf("q%d", i), fmt.Sprintf("a%d", i)).ID)
	}
	out := t.TempDir()
	v1, err := Build(ctx, s, BuildOptions{OutDir: out, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	v2, err := Build(ctx, s, BuildOptions{OutDir: out, Seed: 1})
	if err != nil || v2.Manifest.Version != v1.Manifest.Version {
		t.Fatalf("same input, different hash: %s vs %s (%v)", v1.Manifest.Version, v2.Manifest.Version, err)
	}
	before, _ := os.ReadFile(filepath.Join(v1.Dir, "train.jsonl"))
	// Edit an approved record after the build.
	s.AddRevision(ctx, alice, ids[0], []curation.Message{{Role: "user", Content: "q0"}, {Role: "assistant", Content: "edited"}}, "")
	v3, err := Build(ctx, s, BuildOptions{OutDir: out, Seed: 1})
	if err != nil || v3.Manifest.Version == v1.Manifest.Version {
		t.Fatalf("edit did not produce a new version: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(v1.Dir, "train.jsonl"))
	if !bytes.Equal(before, after) {
		t.Fatal("built version changed after a later edit")
	}
	if v4, _ := Build(ctx, s, BuildOptions{OutDir: out, Seed: 2}); v4.Manifest.Version == v3.Manifest.Version {
		t.Fatal("seed not part of the version")
	}
}

func TestSplitsStableWhenDataGrows(t *testing.T) {
	r := DefaultRatios
	before := map[string]string{}
	for i := 0; i < 500; i++ {
		id := fmt.Sprintf("r_%04d", i)
		before[id] = SplitOf(id, 42, r)
	}
	counts := map[string]int{}
	for i := 0; i < 1000; i++ { // more records added
		id := fmt.Sprintf("r_%04d", i)
		sp := SplitOf(id, 42, r)
		if old, ok := before[id]; ok && old != sp {
			t.Fatalf("%s moved from %s to %s", id, old, sp)
		}
		counts[sp]++
	}
	if counts[Train] < 720 || counts[Train] > 880 || counts[Test] < 60 || counts[Test] > 140 {
		t.Fatalf("split sizes off: %v", counts)
	}
}

func TestCrossSplitLeakReported(t *testing.T) {
	s := store(t)
	// Many copies of one question make it near-certain two land in different splits (ids are
	// random; with 60 copies the chance all share a split is about one in a million).
	for i := 0; i < 60; i++ {
		approved(t, s, "How long do refunds take?", fmt.Sprintf("Within 14 days (v%d).", i))
	}
	v, err := Build(ctx, s, BuildOptions{OutDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	issues, _ := v.Validate(ValidateOptions{})
	leak := false
	for _, is := range issues {
		if strings.Contains(is.Problem, "cross-split leak") {
			leak = true
		}
	}
	if len(v.Manifest.Leaks) == 0 || !leak {
		t.Fatalf("leak not reported: %+v", issues)
	}
}

func writeVersion(t *testing.T, recs map[string][]Record) *Version {
	t.Helper()
	dir := t.TempDir()
	for _, sp := range Splits {
		var b bytes.Buffer
		for _, r := range recs[sp] {
			line, _ := json.Marshal(r)
			b.Write(append(line, '\n'))
		}
		os.WriteFile(filepath.Join(dir, sp+".jsonl"), b.Bytes(), 0o644)
	}
	m, _ := json.Marshal(Manifest{Version: "test"})
	os.WriteFile(filepath.Join(dir, "manifest.json"), m, 0o644)
	v, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func msg(role, c string) curation.Message { return curation.Message{Role: role, Content: c} }

func TestValidateRejectsBadRecordsAndOverLength(t *testing.T) {
	v := writeVersion(t, map[string][]Record{
		Train: {
			{ID: "ok", Messages: []curation.Message{msg("user", "hi"), msg("assistant", "hello")}},
			{ID: "long", Messages: []curation.Message{msg("user", "q"), msg("assistant", strings.Repeat("word ", 400))}},
			{ID: "noanswer", Messages: []curation.Message{msg("user", "q")}},
			{ID: "badrole", Messages: []curation.Message{msg("bot", "q"), msg("assistant", "a")}},
		},
		Val: {{ID: "ok", Messages: []curation.Message{msg("user", "hi"), msg("assistant", "hello")}}},
	})
	issues, err := v.Validate(ValidateOptions{MaxTokens: 256})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, is := range issues {
		got[is.RecordID+"/"+is.Split] = is.Problem
	}
	for _, want := range []string{"long/train", "noanswer/train", "badrole/train", "ok/val"} {
		if got[want] == "" {
			t.Errorf("no issue for %s: %v", want, got)
		}
	}
	if _, bad := got["ok/train"]; bad {
		t.Errorf("valid record flagged: %v", got["ok/train"])
	}
}

func TestPreUploadScanBlocksSecrets(t *testing.T) {
	v := writeVersion(t, map[string][]Record{
		Train: {{ID: "leak", Messages: []curation.Message{msg("user", "my key is sk-proj-abcdefghijklmnopqrstuvwx1234"), msg("assistant", "Don't share keys.")}}},
		Test:  {{ID: "testonly", Messages: []curation.Message{msg("user", "email bob@example.com"), msg("assistant", "ok")}}},
	})
	f, err := v.CheckUpload(false)
	if !errors.Is(err, ErrSensitive) || len(f) != 1 || f[0].RecordID != "leak" {
		t.Fatalf("findings %+v err %v", f, err)
	}
	if _, err := v.CheckUpload(true); err != nil {
		t.Fatalf("explicit confirmation should allow: %v", err)
	}
}

func TestExportExcludesTestSplit(t *testing.T) {
	v := writeVersion(t, map[string][]Record{
		Train: {{ID: "t1", Messages: []curation.Message{msg("user", "train q"), msg("assistant", "a")}}},
		Val:   {{ID: "v1", Messages: []curation.Message{msg("user", "val q"), msg("assistant", "a")}}},
		Test:  {{ID: "x1", Messages: []curation.Message{msg("user", "TEST QUESTION"), msg("assistant", "a")}}},
	})
	e, err := GetExporter("openai-chat")
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	res, err := v.Export(e, out)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 2 || res.Files[Test] != "" {
		t.Fatalf("files %+v", res.Files)
	}
	entries, _ := os.ReadDir(out)
	for _, en := range entries {
		b, _ := os.ReadFile(filepath.Join(out, en.Name()))
		if strings.Contains(string(b), "TEST QUESTION") {
			t.Fatalf("%s contains a test record", en.Name())
		}
	}
	b, _ := os.ReadFile(res.Files[Train])
	var line struct{ Messages []curation.Message }
	if err := json.Unmarshal(bytes.TrimSpace(b), &line); err != nil || len(line.Messages) != 2 {
		t.Fatalf("bad export line %s", b)
	}
}

func TestUpgradeFromV3KeepsDatasetHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	s, err := curation.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		approved(t, s, fmt.Sprintf("question %d", i), fmt.Sprintf("answer %d", i))
	}
	before, err := Build(ctx, s, BuildOptions{OutDir: t.TempDir(), Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	curation.DowngradeForTest(t, s, 3)
	s.Close()
	s, err = curation.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	after, err := Build(ctx, s, BuildOptions{OutDir: t.TempDir(), Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	if before.Manifest.Version != after.Manifest.Version {
		t.Fatalf("dataset hash changed by the upgrade: %s -> %s", before.Manifest.Version, after.Manifest.Version)
	}
}

func TestSecretInToolResultBlocksExport(t *testing.T) {
	s := store(t)
	ts, _ := s.PutToolSet(ctx, importer, "h", "", []curation.ToolDef{{Name: "read_env"}})
	for i := 0; i < 20; i++ {
		approved(t, s, fmt.Sprintf("clean question %d", i), "clean answer")
	}
	// One approved session leaks a key in a tool result, another in a call's arguments.
	leaks := []string{"", ""}
	for i, where := range []string{"result", "arguments"} {
		args, result := `{"name":"HOME"}`, `/home/app`
		if where == "result" {
			result = `OPENAI_API_KEY=sk-proj-abcdefghijklmnopqrstuvwxyz123456`
		} else {
			args = `{"token":"ghp_abcdefghijklmnopqrstuvwxyz0123456789"}`
		}
		r, err := s.CreateRecord(ctx, importer, curation.NewRecord{ToolSet: ts.Hash, Provenance: curation.Provenance{Origin: curation.OriginImport}, Messages: []curation.Message{
			{Role: "user", Content: fmt.Sprintf("What is in the environment? (%d)", i)},
			{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c1", Name: "read_env", Arguments: json.RawMessage(args)}}},
			{Role: "tool", ToolCallID: "c1", Content: result},
			{Role: "assistant", Content: "Here is what I found."},
		}})
		if err != nil {
			t.Fatal(err)
		}
		s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, r.ID, curation.StateNeedsReview, "passed automatic checks")
		if err := s.SetState(ctx, alice, r.ID, curation.StateApproved, ""); err != nil {
			t.Fatal(err)
		}
		leaks[i] = r.ID
	}
	v, err := Build(ctx, s, BuildOptions{OutDir: t.TempDir(), Ratios: Ratios{Train: 1}})
	if err != nil {
		t.Fatal(err)
	}
	found, err := v.ScanForUpload()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range found {
		got[f.RecordID] = true
	}
	if !got[leaks[0]] || !got[leaks[1]] || len(got) != 2 {
		t.Fatalf("findings %+v, want %v", found, leaks)
	}
	if _, err := v.CheckUpload(false); !errors.Is(err, ErrSensitive) {
		t.Fatalf("export not blocked: %v", err)
	}
}

func sessionVersion(t *testing.T) *Version {
	t.Helper()
	s := store(t)
	ts, _ := s.PutToolSet(ctx, importer, "curation-mcp", "v1", []curation.ToolDef{
		{Name: "get_record", Description: "Get a record.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)}})
	off := false
	r, err := s.CreateRecord(ctx, importer, curation.NewRecord{ToolSet: ts.Hash, Provenance: curation.Provenance{Origin: curation.OriginImport}, Messages: []curation.Message{
		{Role: "user", Content: "What state is r_1 in?"},
		{Role: "assistant", Content: "Let me check twice.", Train: &off, ToolCalls: []curation.ToolCall{{ID: "c1", Name: "get_record", Arguments: json.RawMessage(`{"id":"r_1"}`)}}},
		{Role: "tool", ToolCallID: "c1", Content: `{"state":"draft"}`},
		{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c2", Name: "get_record", Arguments: json.RawMessage(`{"id":"r_1"}`)}}},
		{Role: "tool", ToolCallID: "c2", Content: `{"state":"draft"}`},
		{Role: "assistant", Content: "r_1 is a draft."},
	}})
	if err != nil {
		t.Fatal(err)
	}
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, r.ID, curation.StateNeedsReview, "checked")
	if err := s.SetState(ctx, alice, r.ID, curation.StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	approved(t, s, "How long do refunds take?", "Within 14 days.")
	v, err := Build(ctx, s, BuildOptions{OutDir: t.TempDir(), Ratios: Ratios{Train: 1}})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestExportOpenAIChatToolsGolden(t *testing.T) {
	v := sessionVersion(t)
	if sets, _ := v.ToolSets(); len(sets) != 1 {
		t.Fatalf("version tool sets: %v", sets)
	}
	res, err := v.Export(OpenAIChatTools{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(res.Files[Train])
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	sort.Strings(lines)
	golden := "testdata/openai-chat-tools.golden.jsonl"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		os.WriteFile(golden, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(lines, "\n")+"\n" != string(want) {
		t.Fatalf("export differs from %s:\n%s", golden, strings.Join(lines, "\n"))
	}
}

func TestExportRefusesSessionsWithoutToolSupport(t *testing.T) {
	v := sessionVersion(t)
	_, err := v.Export(OpenAIChat{}, t.TempDir())
	if !errors.Is(err, ErrNoToolSupport) || !strings.Contains(err.Error(), "openai-chat can't export the 1 agent sessions") {
		t.Fatalf("got %v", err)
	}
}

func TestPreferencePairs(t *testing.T) {
	s := store(t)
	bot := curation.Author{Name: "agent:mcp:bot", Kind: curation.Agent}
	bob := curation.Author{Name: "bob", Kind: curation.Human}
	r := approved(t, s, "How long do refunds take?", "A while.")
	base := r.RevisionID
	q := curation.Message{Role: "user", Content: "How long do refunds take?"}
	prop := func(answer, why string) *curation.Proposal {
		p, err := s.CreateProposal(ctx, bot, curation.ProposalInput{RecordID: r.ID, BaseRev: base, Messages: []curation.Message{q, {Role: "assistant", Content: answer}}, Explanation: why})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	good, bad1, bad2 := prop("Within 14 days of receiving the return.", "cites the policy"), prop("Soon!", "shorter"), prop("Ask your bank.", "deflect")
	s.RejectProposal(ctx, bob, bad1.ID)
	s.RejectProposal(ctx, alice, bad2.ID)
	if _, err := s.AcceptProposal(ctx, alice, good.ID); err != nil {
		t.Fatal(err)
	}
	// Accepting created a revision, so the record is back in review; re-approve it.
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, r.ID, curation.StateNeedsReview, "checked")
	if err := s.SetState(ctx, alice, r.ID, curation.StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	// A rejected proposal against the newer revision is not paired with the accepted one.
	cur, _ := s.Get(ctx, r.ID)
	late, _ := s.CreateProposal(ctx, bot, curation.ProposalInput{RecordID: r.ID, BaseRev: cur.RevisionID, Messages: []curation.Message{q, {Role: "assistant", Content: "Two weeks."}}})
	s.RejectProposal(ctx, bob, late.ID)

	pairs, err := PreferencePairs(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(pairs) != 2 {
		t.Fatalf("%d pairs: %+v", len(pairs), pairs)
	}
	for _, p := range pairs {
		if len(p.Prompt) != 1 || p.Prompt[0].Content != q.Content || p.Chosen[0].Content != "Within 14 days of receiving the return." ||
			p.Meta.ChosenProposal != good.ID || p.Meta.AcceptedBy != "alice" || p.Meta.RejectedProposal == late.ID || p.Meta.BaseRevision != base {
			t.Fatalf("%+v", p)
		}
	}
	if pairs[0].Meta.RejectedBy == pairs[1].Meta.RejectedBy {
		t.Fatal("reviewers not recorded per pair")
	}
	// Only approved records give pairs.
	s.SetState(ctx, alice, r.ID, curation.StateRejected, "retired")
	if pairs, _ := PreferencePairs(ctx, s); len(pairs) != 0 {
		t.Fatalf("pairs from a rejected record: %d", len(pairs))
	}
}

func TestBuildRecordsProjectAndRefusesAnotherProjectsVersion(t *testing.T) {
	s := store(t)
	for i := 0; i < 5; i++ {
		approved(t, s, fmt.Sprintf("question %d", i), fmt.Sprintf("answer %d", i))
	}
	out := t.TempDir()
	v, err := Build(ctx, s, BuildOptions{OutDir: out, Project: "order-management"})
	if err != nil || v.Manifest.Project != "order-management" {
		t.Fatalf("%+v %v", v, err)
	}
	if err := v.Verify(); err != nil {
		t.Fatal(err)
	}
	// The same content built in another project would reuse that project's version.
	if _, err := Build(ctx, s, BuildOptions{OutDir: out, Project: "sales"}); err == nil || !strings.Contains(err.Error(), `made in project "order-management"`) {
		t.Fatalf("got %v", err)
	}
	if _, err := Build(ctx, s, BuildOptions{OutDir: out, Project: "order-management"}); err != nil {
		t.Fatal(err)
	}
}

func TestFrozenVersionRefusesWrites(t *testing.T) {
	dir := t.TempDir()
	if err := WriteInto(dir, "train.jsonl", []byte("{}\n")); err != nil {
		t.Fatalf("unbuilt folder: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{}"), 0o444)
	err := WriteInto(dir, "extra.jsonl", []byte("{}\n"))
	if !errors.Is(err, ErrFrozen) || !strings.Contains(err.Error(), filepath.Base(dir)) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "extra.jsonl")); err == nil {
		t.Fatal("file written into a frozen version")
	}
}
