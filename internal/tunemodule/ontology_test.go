package tunemodule

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// The pack's ontology.json is what the code declares; UPDATE_ONTOLOGY=1 writes it again
// (`make ontology`), so a change to the core is a reviewed diff.
func TestOntologyIsPinned(t *testing.T) {
	s := New(nil, nil, module.Fake{Caller: admin}, "")
	got, err := json.MarshalIndent(s.Ontology.Core(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("..", "..", "module", "ontology.json")
	if os.Getenv("UPDATE_ONTOLOGY") != "" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil || string(want) != string(got) {
		t.Fatalf("%s isn't the ontology the code declares; write it again with `make ontology` (UPDATE_ONTOLOGY=1 go test ./internal/tunemodule -run TestOntologyIsPinned)", path)
	}
	if err := s.Ontology.Check(); err != nil {
		t.Fatal(err)
	}
}

// tool calls an agent tool over MCP and returns its text and whether it is an error.
func tool(t *testing.T, h http.Handler, token, name string, args any) (string, bool) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	code, body := call(t, h, "POST", "/mcp", token, string(b))
	if code != 200 {
		t.Fatalf("%s: %d %s", name, code, body)
	}
	var r struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
			IsError bool                    `json:"isError"`
		} `json:"result"`
		Error *struct{ Message string } `json:"error"`
	}
	json.Unmarshal([]byte(body), &r)
	if r.Error != nil {
		return r.Error.Message, true
	}
	var out strings.Builder
	for _, c := range r.Result.Content {
		out.WriteString(c.Text)
	}
	return out.String(), r.Result.IsError
}

// payload is the JSON inside a tool answer's <module_record> marker.
func payload(t *testing.T, text string) map[string]any {
	t.Helper()
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	var m map[string]any
	if i < 0 || json.Unmarshal([]byte(text[i:j+1]), &m) != nil {
		t.Fatalf("no JSON in %q", text)
	}
	return m
}

func TestAgentDescribeOffersOnlyAgentActions(t *testing.T) {
	f := newFixture(t)
	text, isErr := tool(t, f.h, "agent", "tune_describe", map[string]any{})
	if isErr {
		t.Fatal(text)
	}
	for _, want := range []string{"record.create_draft", "guideline.suggest", "record.propose_edit"} {
		if !strings.Contains(text, want) {
			t.Errorf("describe lacks %s", want)
		}
	}
	for _, never := range []string{"record.approve", "record.reject", "record.edit", "edit.accept", "dataset.build", "run.submit", "evaluation.run"} {
		if strings.Contains(text, `"`+never+`"`) {
			t.Errorf("describe offers %s to an agent", never)
		}
	}
}

func TestAgentDraftsARecordAndUndoesIt(t *testing.T) {
	f := newFixture(t)
	text, isErr := tool(t, f.h, "agent", "tune_act", map[string]any{"action": "record.create_draft", "object": "tune:project:sales", "revision": 1,
		"params": map[string]any{"user": "退货要多久？", "assistant": "十四天内。", "category": "returns"}, "request_id": "req-draft-1"})
	if isErr {
		t.Fatal(text)
	}
	ans := payload(t, text)
	u, _ := ans["undo"].(map[string]any)
	undoID, _ := u["id"].(string)
	p := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"})
	drafts, _ := p.List(t.Context(), curation.Filter{States: []curation.State{curation.StateDraft}})
	if len(drafts) != 1 || drafts[0].Provenance.Origin != curation.OriginVariant {
		t.Fatalf("drafts %+v (answer %s)", drafts, text)
	}
	revs, _ := p.Revisions(t.Context(), drafts[0].ID)
	if a := revs[0].Author; a.Name != admin.UserID || a.Kind != curation.Agent || a.Via == "" {
		t.Fatalf("author %+v", a)
	}
	if undoID == "" {
		t.Fatalf("no undo id in %s", text)
	}
	if text, isErr := tool(t, f.h, "agent", "tune_withdraw", map[string]any{"undo_id": undoID}); isErr {
		t.Fatal(text)
	}
	if _, err := p.Get(t.Context(), drafts[0].ID); err == nil {
		t.Fatal("draft still there after undo")
	}
}

func TestAgentProposesAnEditForAReviewer(t *testing.T) {
	f := newFixture(t)
	ref := "tune:record:sales." + f.rec
	text, isErr := tool(t, f.h, "agent", "tune_propose", map[string]any{"action": "record.propose_edit", "object": ref,
		"params": map[string]any{"answer": "A better answer.", "explanation": "clearer"}})
	if isErr {
		t.Fatal(text)
	}
	draft, _ := payload(t, text)["proposal"].(string)
	p := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"})
	if ps, _ := p.Proposals(t.Context(), curation.ProposalFilter{}); len(ps) != 0 {
		t.Fatal("a draft became a proposal before the person confirmed it")
	}
	// The person confirms the draft; it becomes a pending proposal for the reviewers, by the
	// agent for the person, and the record doesn't change.
	if code, body := call(t, f.h, "POST", "/v1/proposals/"+draft+"/confirm", "person", `{}`); code != 200 {
		t.Fatalf("confirm %d %s", code, body)
	}
	ps, _ := p.Proposals(t.Context(), curation.ProposalFilter{})
	if len(ps) != 1 || ps[0].Status != curation.ProposalPending || ps[0].Author.Kind != curation.Agent || ps[0].Explanation != "clearer" {
		t.Fatalf("proposals %+v", ps)
	}
	if r, _ := p.Get(t.Context(), f.rec); r.Messages[1].Content != "a" {
		t.Fatal("record changed")
	}
}

func TestGrantWithoutProposeRefused(t *testing.T) {
	f := newFixture(t)
	h := New(f.root, nil, module.Fake{Caller: admin, Actions: []string{"tune:read"}}, "").Handler()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "tune_propose",
		"arguments": map[string]any{"action": "record.propose_edit", "object": "tune:record:sales." + f.rec, "params": map[string]any{"answer": "x"}}}})
	if code, body := call(t, h, "POST", "/mcp", "agent", string(b)); code != 403 {
		t.Fatalf("a grant without tune:propose: %d %s", code, body)
	}
	if text, isErr := tool(t, h, "agent", "tune_search", map[string]any{"type": "record"}); isErr {
		t.Fatalf("the same grant reads: %s", text)
	}
}

func TestAgentSearchesAndReadsRecords(t *testing.T) {
	f := newFixture(t)
	p := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"})
	p.SetReviewers([]string{"usr_admin"})
	if _, err := p.AddGuideline(t.Context(), curation.Author{Name: "usr_admin", Kind: curation.Human}, curation.GuidelineReview, "- 回答要简短"); err != nil {
		t.Fatal(err)
	}
	sys := curation.Author{Name: "importer", Kind: curation.System}
	r, _ := p.CreateRecord(t.Context(), sys, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: "退货要多久"}, {Role: "assistant", Content: "十四天"}},
		Provenance: curation.Provenance{Origin: curation.OriginImport}})
	p.SetState(t.Context(), sys, r.ID, curation.StateNeedsReview, "checked")
	text, isErr := tool(t, f.h, "agent", "tune_search", map[string]any{"type": "record", "q": "退货",
		"filter": map[string]any{"property": "state", "op": "eq", "value": "needs_review"}})
	if isErr || !strings.Contains(text, "sales."+r.ID) || strings.Contains(text, "sales."+f.rec) || !strings.Contains(text, `"total":1`) {
		t.Fatalf("search: %s", text)
	}
	text, isErr = tool(t, f.h, "agent", "tune_get", map[string]any{"ref": "tune:record:sales." + r.ID})
	if isErr || !strings.Contains(text, "回答要简短") || !strings.Contains(text, "messages") {
		t.Fatalf("get: %s", text)
	}
	// Someone who can't see the project gets nothing.
	other := New(f.root, nil, module.Fake{Caller: module.Caller{TenantID: admin.TenantID, UserID: "usr_z", Permissions: []string{}}}, "").Handler()
	if text, _ := tool(t, other, "agent", "tune_search", map[string]any{"type": "record"}); strings.Contains(text, r.ID) {
		t.Fatalf("stranger's search: %s", text)
	}
}

func TestApproveTwiceIsWrongState(t *testing.T) {
	f := newFixture(t)
	h := New(f.root, nil, module.Fake{Caller: module.Caller{TenantID: admin.TenantID, UserID: "usr_r", Permissions: []string{"tune:read", "tune:review"}}}, "").Handler()
	r, _ := f.root.For(curation.Scope{Tenant: admin.TenantID, Project: "sales"}).Get(t.Context(), f.rec)
	rev := strconv.FormatInt(r.RevisionID<<20, 10) // no proposals yet
	apply := `{"object":"tune:record:sales.` + f.rec + `","revision":` + rev + `,"params":{}}`
	if code, body := call(t, h, "POST", "/v1/actions/record.approve/apply", "person", apply); code != 200 {
		t.Fatalf("approve %d %s", code, body)
	}
	code, body := call(t, h, "POST", "/v1/actions/record.approve/apply", "person", apply)
	if code != 409 || !strings.Contains(body, "wrong_state") {
		t.Fatalf("approve twice %d %s", code, body)
	}
	// A tenant admin who isn't on the reviewer list is refused by the module's rule.
	if code, body := call(t, f.h, "POST", "/v1/actions/record.reject/apply", "person", `{"object":"tune:record:sales.`+f.rec+`","revision":`+rev+`,"params":{"reason":"no"}}`); code != 403 {
		t.Fatalf("admin not listed: %d %s", code, body)
	}
}
