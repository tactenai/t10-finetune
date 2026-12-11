package harness

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
)

// fixtureStore builds a small curation store to copy into sandboxes.
func testFixture(t *testing.T) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.db")
	s, err := curation.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.CreateRecord(ctx, curation.Author{Name: "importer", Kind: curation.System}, curation.NewRecord{Category: "shipping",
		Messages:   []curation.Message{{Role: "user", Content: "How much is express shipping?"}, {Role: "assistant", Content: "Yes."}},
		Provenance: curation.Provenance{Origin: curation.OriginImport}})
	if err != nil {
		t.Fatal(err)
	}
	return path, r.ID
}

func TestCurationSandboxIsolatesTheFixture(t *testing.T) {
	fixture, id := testFixture(t)
	sb, err := Open(ctx, SandboxConfig{Name: "curation", Builtin: "curation", Fixture: fixture})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, d := range sb.Tools() {
		names = append(names, d.Name)
		if len(d.InputSchema) == 0 || !strings.Contains(string(d.InputSchema), `"type"`) {
			t.Errorf("%s has no input schema", d.Name)
		}
	}
	if strings.Join(names, ",") != "create_draft,get_record,list_proposals,list_records,propose_edit,suggest_guideline" {
		t.Fatalf("tools %v", names)
	}
	rec, _ := sb.Call(ctx, "get_record", json.RawMessage(fmt.Sprintf(`{"id":%q}`, id)))
	var got struct {
		Record curation.Record `json:"record"`
	}
	if err := json.Unmarshal([]byte(rec.Content), &got); err != nil || got.Record.ID != id {
		t.Fatalf("get_record: %s %v", rec.Content, err)
	}
	args, _ := json.Marshal(map[string]any{"record_id": id, "base_revision": got.Record.RevisionID, "explanation": "fuller answer",
		"messages": []curation.Message{got.Record.Messages[0], {Role: "assistant", Content: "Express costs $12.95 and takes 1-2 days."}}})
	res, err := sb.Call(ctx, "propose_edit", args)
	if err != nil || res.IsError || !strings.Contains(res.Content, `"pending"`) {
		t.Fatalf("propose_edit: %+v %v", res, err)
	}
	store, ok := CurationStore(sb)
	if !ok {
		t.Fatal("no sandbox store")
	}
	ps, _ := store.Proposals(ctx, curation.ProposalFilter{RecordID: id})
	if len(ps) != 1 || ps[0].Author.Name != "agent:mcp:sandbox" {
		t.Fatalf("sandbox proposals %+v", ps)
	}
	sb.Close()

	// The fixture is untouched, and a second sandbox starts from the same state.
	src, _ := curation.Open(fixture)
	defer src.Close()
	if ps, _ := src.Proposals(ctx, curation.ProposalFilter{}); len(ps) != 0 {
		t.Fatalf("fixture store changed: %d proposals", len(ps))
	}
	sb2, err := Open(ctx, SandboxConfig{Name: "curation", Builtin: "curation", Fixture: fixture})
	if err != nil {
		t.Fatal(err)
	}
	defer sb2.Close()
	if r, _ := sb2.Call(ctx, "list_proposals", json.RawMessage(`{}`)); strings.Contains(r.Content, "fuller answer") {
		t.Fatal("second sandbox saw the first one's proposal")
	}
}
