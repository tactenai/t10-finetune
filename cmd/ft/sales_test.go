package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/harness"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/reviewapp"
	"t10-finetune/internal/sales"
	"t10-finetune/internal/sourcing"
)

// salesProject makes a scratch workspace with a sales project (reviewers: felix) and changes
// into the project directory.
func salesProject(t *testing.T) (root, dir string) {
	t.Helper()
	root = newScratchWorkspace(t)
	t.Setenv("FT_REVIEWER", "felix")
	ft(t, "project", "new", "sales", "--template", "sales-extractor")
	dir = filepath.Join(root, "projects", "sales")
	path := filepath.Join(dir, "ft.yaml")
	b, _ := os.ReadFile(path)
	os.WriteFile(path, []byte(strings.Replace(string(b), "reviewers: []", "reviewers: [felix]", 1)), 0o644)
	t.Chdir(dir)
	return root, dir
}

func openSalesStore(t *testing.T) *curation.Store {
	t.Helper()
	s, err := curation.OpenProject("data/curation.db", "sales")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func recordsWhere(t *testing.T, f func(*curation.Record) bool) []*curation.Record {
	t.Helper()
	s := openSalesStore(t)
	defer s.Close()
	all, _ := s.List(context.Background(), curation.Filter{})
	var out []*curation.Record
	for _, r := range all {
		if f(r) {
			out = append(out, r)
		}
	}
	return out
}

func TestSalesCommands(t *testing.T) {
	salesProject(t)
	out := ft(t, "sales", "intents")
	if n := strings.Count(out, "\n"); n != 13 || !strings.Contains(out, "StageEvent         ask_first") || !strings.Contains(out, "DraftCollabTicket  always_confirm") {
		t.Fatalf("%d lines:\n%s", n, out)
	}
	out = ft(t, "sales", "pack", "check", "configs/packs/c74111.yaml", "configs/packs/meddicc-demo.yaml")
	if !strings.Contains(out, "pack c74111 version 3") || !strings.Contains(out, "12 dimensions, 2 markers (12 criteria), 8 action types") || !strings.Contains(out, "held out of training: star-5 指导目标报价") {
		t.Fatalf("%s", out)
	}
	os.WriteFile("bad.yaml", []byte("pack:\n  id: x\n  version: 1\n  tiers: {StageEvent: write}\n"), 0o644)
	if out, err := ftOut(t, "sales", "pack", "check", "bad.yaml"); err == nil || !strings.Contains(out, "`tiers` is not a pack setting") {
		t.Fatalf("%v %s", err, out)
	}
	for _, pack := range []string{"c74111", "meddicc-demo"} {
		for _, split := range []string{"train", "eval"} {
			out := ft(t, "sales", "world", "--pack", pack, "--seed", "3", "--split", split)
			id := split + "-" + pack + "-3"
			if !strings.Contains(out, "wrote projects/sales/data/worlds/"+id+".json") || !strings.Contains(out, "same_call_name") {
				t.Fatalf("%s", out)
			}
		}
	}
	first, _ := os.ReadFile("data/worlds/train-c74111-3.json")
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "3")
	again, _ := os.ReadFile("data/worlds/train-c74111-3.json")
	if string(first) != string(again) {
		t.Fatal("same seed wrote a different world")
	}
}

// TestPackEditedUnderSameVersion: once records use version 3, a changed pack file with the
// same version is refused.
func TestPackEditedUnderSameVersion(t *testing.T) {
	salesProject(t)
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	ft(t, "source", "generate", "extraction", "--world", "train-c74111-1", "-n", "2", "--fake")
	b, _ := os.ReadFile("configs/packs/c74111.yaml")
	os.WriteFile("configs/packs/c74111.yaml", []byte(strings.Replace(string(b), "知道部门的痛点", "知道科室的痛点", 1)), 0o644)
	out, err := ftOut(t, "sales", "pack", "check", "configs/packs/c74111.yaml")
	if err == nil || !strings.Contains(out, "records were made under version 3 with hash") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := ftOut(t, "quality", "run", "--fake", "--yes"); !errors.Is(err, curation.ErrPackChanged) {
		t.Fatalf("quality run: %v", err)
	}
}

// TestTeacherReplyWithForeignEvidenceIsSkipped: a teacher that changes the meaning (its
// evidence isn't in its own sentence) produces no record.
func TestTeacherReplyWithForeignEvidenceIsSkipped(t *testing.T) {
	salesProject(t)
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	t.Setenv("FT_LLM_BASE_URL", "")
	qc, _ := loadQualityConfig(defaultQualityConfig)
	env := harness.NewSalesEnv(qc)
	w, _ := env.World("train-c74111-1")
	p, _ := env.Pack("c74111", 3)
	sbs, _ := harness.LoadSandboxes(qc.Sandboxes)
	s := openSalesStore(t)
	defer s.Close()
	g := salesGenerator(s, p, w, env, sbs["sales"])
	g.Client = fakeTeacher(func(scs []string) string {
		var ds []sales.Draft
		for _, id := range scs {
			ds = append(ds, sales.Draft{ID: id, Utterance: "今天见了个客户。", Evidence: []string{"预算批了"}})
		}
		b, _ := json.Marshal(ds)
		return string(b)
	})
	g.Batch = 3
	rep, err := g.Scenarios(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Created) != 0 || rep.Skipped != 3 {
		t.Fatalf("%+v", rep)
	}
}

func TestTeacherLabelledRecords(t *testing.T) {
	salesProject(t)
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	out := ft(t, "source", "generate", "extraction", "--world", "train-c74111-1", "-n", "3", "--mode", "teacher-labelled", "--fake")
	if !strings.Contains(out, "created 3 draft records") {
		t.Fatalf("%s", out)
	}
	recs := recordsWhere(t, func(r *curation.Record) bool { return r.Provenance.Labeler == "teacher:template" })
	if len(recs) != 3 || recs[0].Provenance.TaskID != "" || !strings.HasSuffix(recs[0].Category, "/teacher") {
		t.Fatalf("%d %+v", len(recs), recs[0].Provenance)
	}
	ft(t, "quality", "run", "--fake", "--yes")
	if n := len(recordsWhere(t, func(r *curation.Record) bool { return r.State == curation.StateNeedsReview })); n != 3 {
		t.Fatalf("%d teacher-labelled records passed the structure checks", n)
	}
}

// TestLabelFailuresBlockApproval: a label that names an unknown person is flagged and can't
// be approved.
func TestLabelFailuresBlockApproval(t *testing.T) {
	salesProject(t)
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	ft(t, "source", "generate", "extraction", "--world", "train-c74111-1", "-n", "6", "--fake")
	rec := recordsWhere(t, func(r *curation.Record) bool {
		return strings.HasPrefix(r.Category, "LogAction/") && strings.HasSuffix(r.Category, "/clear")
	})
	if len(rec) == 0 {
		rec = recordsWhere(t, func(r *curation.Record) bool { return r.Provenance.Labeler == "code" })
	}
	r := rec[0]
	msgs := withArgs(t, r.Messages, func(l *sales.Label) {
		if len(l.Mutations) == 0 {
			l.Mutations = []sales.Mutation{{Intent: "LogAction", Evidence: "x"}}
		}
		l.Mutations[0].StakeholderID = "p_999"
	})
	s := openSalesStore(t)
	if _, err := s.AddRevision(context.Background(), curation.Author{Name: "script", Kind: curation.System}, r.ID, msgs, "test"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	ft(t, "quality", "run", "--fake", "--yes")
	s = openSalesStore(t)
	sigs, _ := s.Signals(context.Background(), r.ID)
	s.Close()
	names := map[string]bool{}
	for _, g := range sigs {
		names[g.Name] = true
	}
	if !names[sales.FlagUnknownEntity] {
		t.Fatalf("signals %+v", sigs)
	}
	if _, err := ftOut(t, "review", "approve", r.ID); err == nil {
		t.Fatal("a flagged label was approved")
	}
}

func withArgs(t *testing.T, msgs []curation.Message, f func(*sales.Label)) []curation.Message {
	t.Helper()
	out := make([]curation.Message, len(msgs))
	copy(out, msgs)
	for i := range out {
		if len(out[i].ToolCalls) == 1 {
			var l sales.Label
			json.Unmarshal(out[i].ToolCalls[0].Arguments, &l)
			f(&l)
			calls := append([]curation.ToolCall{}, out[i].ToolCalls...)
			calls[0].Arguments = l.Args()
			out[i].ToolCalls = calls
		}
	}
	return out
}

// TestCoverageAndChineseNearDup: the report shows sales coverage cells, and a lightly
// reworded Chinese utterance is caught as a near-duplicate.
func TestCoverageAndChineseNearDup(t *testing.T) {
	salesProject(t)
	out := ft(t, "quality", "report")
	if !regexp.MustCompile(`FactChange/c74111/ambiguous\s+0 / 0\s+target 20\s+<< below target`).MatchString(out) {
		t.Fatalf("%s", out)
	}
	a := quality.MinHash("今天去郑州市大数据局见了张主任，聊了聊他们的需求，说回去商量一下")
	b := quality.MinHash("今天去郑州市大数据局见了张主任，聊了聊他们的需求，说回去再商量一下")
	c := quality.MinHash("安阳市人民医院那个单子说今年没预算了")
	if quality.Similarity(a, b) < 0.8 || quality.Similarity(a, c) > 0.3 {
		t.Fatalf("near-dup %.2f, unrelated %.2f", quality.Similarity(a, b), quality.Similarity(a, c))
	}
}

// fakeTeacher is a teacher model whose reply is built from the scenario ids in the prompt.
func fakeTeacher(reply func(ids []string) string) *llmClient {
	return &llmClient{Model: &fakeModel{reply: reply}}
}

func salesGenerator(s *curation.Store, p *sales.Pack, w *sales.World, env *harness.SalesEnv, sb harness.SandboxConfig) *sourcingExtraction {
	return &sourcingExtraction{Store: s, Pack: p, World: w, WorldPath: env.WorldPath(w.ID), Sandbox: sb, TasksPath: filepath.Join("data", "tasks", w.ID+".jsonl")}
}

// TestSalesDataPipeline runs the whole sales data pipeline offline in a scratch workspace.
func TestSalesDataPipeline(t *testing.T) {
	salesProject(t)
	ctx := context.Background()
	// Worlds for both packs, train and eval.
	for _, w := range [][2]string{{"c74111", "train"}, {"c74111", "eval"}, {"meddicc-demo", "train"}, {"meddicc-demo", "eval"}} {
		ft(t, "sales", "world", "--pack", w[0], "--seed", "1", "--split", w[1])
	}
	// Generate with the offline teacher.
	out := ft(t, "source", "generate", "extraction", "--world", "train-c74111-1", "-n", "40", "--fake")
	if !strings.Contains(out, "created 40 draft records, skipped 0") {
		t.Fatalf("%s", out)
	}
	ft(t, "source", "generate", "extraction", "--world", "eval-c74111-1", "-n", "8", "--fake")
	ft(t, "source", "generate", "extraction", "--world", "train-meddicc-demo-1", "-n", "4", "--fake")

	// A record whose label says CloseTask while the sentence says a meeting happened: the
	// blind cross-check disagrees and puts it first in the queue.
	odd := addMislabelled(t)

	out = ft(t, "quality", "run", "--fake", "--yes")
	if !strings.Contains(out, "sessions verified against their tasks: 52 passed, 0 failed") || !strings.Contains(out, "records flagged by rules: 0") {
		s := openSalesStore(t)
		all, _ := s.List(context.Background(), curation.Filter{})
		for _, r := range all {
			sigs, _ := s.Signals(context.Background(), r.ID)
			for _, g := range sigs {
				if g.Kind == "rule" {
					t.Logf("%s %s %s %s", r.ID, g.Name, g.Detail, r.Messages[1].Content)
				}
			}
		}
		s.Close()
		t.Fatalf("%s", out)
	}
	out = ft(t, "quality", "cross-check", "--sales", "--fake")
	if !strings.Contains(out, "disagree") {
		t.Fatalf("%s", out)
	}
	s := openSalesStore(t)
	q, _ := reviewapp.Queue(ctx, s, reviewapp.QueueOptions{LowScore: 3})
	s.Close()
	// Flagged records come first; the mislabelled one is among them.
	seenPlain, oddAt := false, -1
	for i, it := range q {
		flagged := len(it.Status.Priority) > 0
		if flagged && seenPlain {
			t.Fatalf("a cross-check disagreement at position %d comes after unflagged records", i)
		}
		seenPlain = seenPlain || !flagged
		if it.Record.ID == odd {
			oddAt = i
			if !strings.Contains(it.Reason, "intents: label CloseTask, blind LogAction") {
				t.Fatalf("reason %q", it.Reason)
			}
		}
	}
	if oddAt < 0 || len(q[oddAt].Status.Priority) == 0 {
		t.Fatalf("mislabelled record not flagged (position %d)", oddAt)
	}
	if !seenPlain {
		t.Fatal("every record was flagged: agreeing records must not be")
	}

	// Review through the app: an unknown stakeholder edit is refused; a valid edit is saved;
	// bob (not on the reviewer list) cannot approve.
	var target *curation.Record
	withReviewApp(t, func(h http.Handler) {
		target = recordsWhere(t, func(r *curation.Record) bool {
			return r.State == curation.StateNeedsReview && strings.HasPrefix(r.Category, "LogAction/c74111/clear")
		})[0]
		before := target.RevisionID
		page := get(t, h, "/p/sales/records/"+target.ID)
		if !strings.Contains(page, `id="extraction"`) || !strings.Contains(page, `<mark class="ev"`) || !strings.Contains(page, "write") {
			t.Fatalf("no extraction view")
		}
		bad := withArgs(t, target.Messages, func(l *sales.Label) { l.Mutations[0].StakeholderID = "p_999" })
		loc := post(t, h, fmt.Sprintf("/p/sales/records/%s/steps/1/calls/0", target.ID), url.Values{"args": {string(bad[2].ToolCalls[0].Arguments)}})
		if !strings.Contains(loc, "unknown_entity") {
			t.Fatalf("edit not refused: %s", loc)
		}
		if r := recordsWhere(t, func(r *curation.Record) bool { return r.ID == target.ID })[0]; r.RevisionID != before {
			t.Fatal("a refused edit changed the record")
		}
		good := withArgs(t, target.Messages, func(l *sales.Label) {
			if l.Mutations[0].Fields["action_type"] == "关系加强" {
				l.Mutations[0].Fields["action_type"] = "需求挖掘"
			} else {
				l.Mutations[0].Fields["action_type"] = "关系加强"
			}
		})
		loc = post(t, h, fmt.Sprintf("/p/sales/records/%s/steps/1/calls/0", target.ID), url.Values{"args": {string(good[2].ToolCalls[0].Arguments)}})
		if !strings.Contains(loc, "flash=Saved") {
			t.Fatalf("valid edit: %s", loc)
		}
	})
	t.Setenv("FT_REVIEWER", "bob")
	if _, err := ftOut(t, "review", "approve", target.ID); !errors.Is(err, curation.ErrNotReviewer) {
		t.Fatalf("bob approved: %v", err)
	}
	t.Setenv("FT_REVIEWER", "felix")

	// Approve everything waiting (train, eval and held-out pack records).
	ft(t, "quality", "run", "--fake", "--yes")
	var ids []string
	for _, r := range recordsWhere(t, func(r *curation.Record) bool { return r.State == curation.StateNeedsReview && r.ID != odd }) {
		ids = append(ids, r.ID)
	}
	ft(t, append([]string{"review", "approve"}, ids...)...)
	ft(t, "review", "reject", odd, "--reason", "the sentence says a meeting, not a closed task")

	// Gold: eval-world records only; a train record is refused.
	trainRec := recordsWhere(t, func(r *curation.Record) bool {
		return r.Provenance.World == "train-c74111-1" && r.State == curation.StateApproved
	})[0]
	if _, err := ftOut(t, "data", "gold", "export", "--record", trainRec.ID); err == nil || !strings.Contains(err.Error(), "comes from training world train-c74111-1") {
		t.Fatalf("train record in gold: %v", err)
	}
	out = ft(t, "data", "gold", "export")
	if !strings.Contains(out, "data/gold/c74111-3.jsonl: 8 gold items") {
		t.Fatalf("%s", out)
	}
	g1, _ := os.ReadFile("data/gold/c74111-3.jsonl")
	ft(t, "data", "gold", "export")
	g2, _ := os.ReadFile("data/gold/c74111-3.jsonl")
	if string(g1) != string(g2) {
		t.Fatal("gold export is not deterministic")
	}
	ft(t, "data", "gold", "check", "data/gold/c74111-3.jsonl")

	// A training record that copies a gold utterance is flagged eval_overlap and refused.
	copied := copyGoldUtterance(t, trainRec)
	ft(t, "quality", "run", "--fake", "--yes")
	s = openSalesStore(t)
	sigs, _ := s.Signals(ctx, copied)
	s.Close()
	if !hasSignal(sigs, curation.SignalContaminated, sales.FlagEvalOverlap) {
		t.Fatalf("copied utterance not flagged: %+v", sigs)
	}
	if _, err := ftOut(t, "data", "build"); err == nil || !strings.Contains(err.Error(), copied) || !strings.Contains(err.Error(), "overlaps evaluation data") {
		t.Fatalf("build with a gold copy: %v", err)
	}
	ft(t, "review", "reject", copied, "--reason", "copies a gold item")

	// The build leaves out eval-world and held-out-pack records and reports them.
	out = ft(t, "data", "build", "--train", "1", "--val", "0", "--test", "0")
	if !strings.Contains(out, "eval_world 8") || !strings.Contains(out, "held_out_pack 4") {
		t.Fatalf("%s", out)
	}
	ver := strings.Fields(out)[2]
	out = ft(t, "data", "export", ver, "--format", "openai-chat-tools")
	if !strings.Contains(out, "train") {
		t.Fatalf("%s", out)
	}
	exported, _ := filepath.Glob(filepath.Join("data", "exports", ver, "train*.jsonl"))
	if len(exported) == 0 {
		t.Fatal("no export")
	}
	f, _ := os.Open(exported[0])
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	sc.Scan()
	var line struct {
		Messages []map[string]any `json:"messages"`
		Tools    []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if len(line.Messages) != 3 || line.Messages[2]["tool_calls"] == nil || len(line.Tools) != 1 || !strings.Contains(fmt.Sprint(line.Tools[0]), sales.ToolName) {
		t.Fatalf("export line: %s", sc.Text())
	}
}

// addMislabelled stores a code-labelled record whose sentence and label disagree.
func addMislabelled(t *testing.T) string {
	t.Helper()
	qc, _ := loadQualityConfig(defaultQualityConfig)
	env := harness.NewSalesEnv(qc)
	s := openSalesStore(t)
	defer s.Close()
	base := recordsWhere(t, func(r *curation.Record) bool { return r.Provenance.World == "train-c74111-1" })[0]
	_, snap, err := env.Snapshot(base)
	if err != nil {
		t.Fatal(err)
	}
	var per sales.PersonView
	var deal string
	for _, p := range snap.People {
		if len(snap.Mentions(p.CallName)) == 1 && len(p.Deals) == 1 {
			per = p
			for d := range p.Deals {
				deal = d
			}
			break
		}
	}
	utt := "今天见了" + per.CallName + "，聊得挺好"
	at, _, _ := sales.ParseUserMessage(base.Messages[1].Content)
	label := sales.Label{Mutations: []sales.Mutation{{Intent: "CloseTask", DealID: deal, StakeholderID: per.ID, Fields: map[string]string{"task_status": "done"}, Evidence: utt}}}
	pv := base.Provenance
	pv.TaskID, pv.Scenario = "", ""
	r, err := s.CreateRecord(context.Background(), curation.Author{Name: "test", Kind: curation.System}, curation.NewRecord{ToolSet: base.ToolSet, Category: "CloseTask/c74111/clear", Provenance: pv,
		Messages: []curation.Message{base.Messages[0], {Role: "user", Content: sales.UserMessage(at, utt)},
			{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "call_1", Name: sales.ToolName, Arguments: label.Args()}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// copyGoldUtterance adds an approved training record whose utterance is a gold item's.
func copyGoldUtterance(t *testing.T, like *curation.Record) string {
	t.Helper()
	items, err := sales.LoadGold("data/gold/c74111-3.jsonl")
	if err != nil || len(items) == 0 {
		t.Fatalf("%v", err)
	}
	var longest sales.GoldItem
	for _, it := range items {
		if len([]rune(it.Utterance)) > len([]rune(longest.Utterance)) {
			longest = it
		}
	}
	s := openSalesStore(t)
	defer s.Close()
	at, _, _ := sales.ParseUserMessage(like.Messages[1].Content)
	msgs := []curation.Message{like.Messages[0], {Role: "user", Content: sales.UserMessage(at, longest.Utterance)}, like.Messages[2]}
	pv := like.Provenance
	pv.TaskID = ""
	r, err := s.CreateRecord(context.Background(), curation.Author{Name: "test", Kind: curation.System}, curation.NewRecord{ToolSet: like.ToolSet, Category: like.Category, Provenance: pv, Messages: msgs})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, r.ID, curation.StateNeedsReview, "test")
	if err := s.SetState(ctx, curation.Author{Name: "felix", Kind: curation.Human}, r.ID, curation.StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func hasSignal(sigs []curation.Signal, kind, name string) bool {
	for _, g := range sigs {
		if g.Kind == kind && g.Name == name {
			return true
		}
	}
	return false
}

// withReviewApp runs fn against the review app as `ft review serve` builds it, while serving.
func withReviewApp(t *testing.T, fn func(h http.Handler)) {
	t.Helper()
	old, oldListen := serveReview, listenReview
	serveReview = func(ln net.Listener, handler http.Handler) error {
		ln.Close()
		fn(asLocalPage(handler, ln.Addr()))
		return nil
	}
	listenReview = func(network, _ string) (net.Listener, error) { return net.Listen(network, "127.0.0.1:0") }
	defer func() { serveReview, listenReview = old, oldListen }()
	ft(t, "review", "serve", "--no-agent")
}

// asLocalPage sends each request as the app's own page in a local browser would: to the
// listener's loopback address, with this process's CSRF token.
func asLocalPage(h http.Handler, addr net.Addr) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = addr.String()
		r.Header.Set("X-CSRF-Token", reviewapp.CSRFToken())
		h.ServeHTTP(w, r)
	})
}

func get(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if rec.Code != 200 {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func post(t *testing.T, h http.Handler, path string, form url.Values) string {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	loc, _ := url.QueryUnescape(rec.Header().Get("Location"))
	return loc
}

type sourcingExtraction = sourcing.ExtractionGenerator

// fakeModel answers with reply(scenario ids found in the prompt).
type fakeModel struct{ reply func(ids []string) string }

func (fakeModel) Name() string { return "fake-teacher" }

func (f *fakeModel) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	var ids []string
	for _, line := range strings.Split(req.Messages[len(req.Messages)-1].Content, "\n") {
		if rest, ok := strings.CutPrefix(line, "场景 "); ok {
			id, _, _ := strings.Cut(rest, "（")
			ids = append(ids, id)
		}
	}
	return llm.Response{Text: f.reply(ids)}, nil
}

// TestDocumentedSalesCommands runs docs/sales.md's commands, checks its world summary sample
// against real output, and validates its label example against the C74111 tool schema.
func TestDocumentedSalesCommands(t *testing.T) {
	repo, _ := filepath.Abs("../..")
	doc := filepath.Join(repo, "docs", "sales.md")
	root := newScratchWorkspace(t)
	t.Setenv("FT_REVIEWER", "felix")
	run := func(block [][]string) []string {
		var outs []string
		for _, line := range block {
			switch {
			case line[0] == "cd":
				t.Chdir(filepath.Join(root, line[1]))
			case strings.HasSuffix(line[0], "bin/ft"):
				outs = append(outs, ft(t, line[1:]...))
			default:
				t.Fatalf("unexpected line %q", line)
			}
		}
		return outs
	}
	outs := run(docBlock(t, doc, "<!-- sales-commands -->"))
	text, _ := os.ReadFile(doc)
	_, sample, _ := strings.Cut(string(text), "world train-c74111-1 (hash")
	sample, _, _ = strings.Cut(sample, "```")
	for _, line := range strings.Split(strings.TrimSpace("world train-c74111-1 (hash"+sample), "\n") {
		if !strings.Contains(outs[3], strings.TrimSpace(line)) {
			t.Fatalf("docs show %q; the command printed:\n%s", line, outs[3])
		}
	}
	if !strings.Contains(outs[5], "created 20 draft records") || !strings.Contains(outs[6], "created 5 draft records") {
		t.Fatalf("%s\n%s", outs[5], outs[6])
	}
	var ids []string
	for _, r := range recordsWhere(t, func(r *curation.Record) bool { return r.State == curation.StateNeedsReview }) {
		ids = append(ids, r.ID)
	}
	ft(t, append([]string{"review", "approve"}, ids...)...)
	outs = run(docBlock(t, doc, "<!-- gold-commands -->"))
	if !strings.Contains(outs[0], "data/gold/c74111-3.jsonl: 5 gold items") || !strings.Contains(outs[1], "5 gold items pass the label checks") {
		t.Fatalf("%s", strings.Join(outs, "\n---\n"))
	}

	_, ex, _ := strings.Cut(string(text), "<!-- label-example -->\n```json\n")
	ex, _, _ = strings.Cut(ex, "```")
	p, err := sales.LoadPack("configs/packs/c74111.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := sales.ValidateArgs(p, json.RawMessage(ex)); err != nil {
		t.Fatalf("docs label example: %v", err)
	}
}

// TestDocumentedExtractionReview checks that the UI labels docs/review.md names in the
// extraction steps are on the record page.
func TestDocumentedExtractionReview(t *testing.T) {
	repo, _ := filepath.Abs("../..")
	doc, _ := os.ReadFile(filepath.Join(repo, "docs", "review.md"))
	_, steps, ok := strings.Cut(string(doc), "<!-- extraction-review-steps -->")
	if !ok {
		t.Fatal("steps not found in docs/review.md")
	}
	steps, _, _ = strings.Cut(steps, "\n\n")
	salesProject(t)
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	ft(t, "source", "generate", "extraction", "--world", "train-c74111-1", "-n", "12", "--fake")
	ft(t, "quality", "run", "--fake", "--yes")
	two := recordsWhere(t, func(r *curation.Record) bool {
		var l sales.Label
		json.Unmarshal(r.Messages[2].ToolCalls[0].Arguments, &l)
		return len(l.Mutations) == 2
	})
	amb := recordsWhere(t, func(r *curation.Record) bool { return strings.HasSuffix(r.Category, "/ambiguous") })
	if len(two) == 0 || len(amb) == 0 {
		t.Fatalf("%d two-mutation and %d ambiguous records", len(two), len(amb))
	}
	withReviewApp(t, func(h http.Handler) {
		page := get(t, h, "/p/sales/records/"+two[0].ID)
		for _, m := range regexp.MustCompile(`\*\*([^*]+)\*\*`).FindAllStringSubmatch(steps, -1) {
			label := m[1]
			if label == "Asks:" || label == "evidence" {
				continue
			}
			if !strings.Contains(page, label) {
				t.Errorf("docs name %q, which is not on the page", label)
			}
		}
		if strings.Count(page, `<mark class="ev"`) != 2 {
			t.Error("two evidence spans not highlighted")
		}
		page = get(t, h, "/p/sales/records/"+amb[0].ID)
		if !strings.Contains(page, "<b>Asks:</b>") || !strings.Contains(page, "ambiguous_person") {
			t.Error("ambiguous record shows no question")
		}
	})
}

// TestBuildRefusesExcludedCriterion: an approved record whose label uses a criterion held out
// of training makes the build fail, naming it.
func TestBuildRefusesExcludedCriterion(t *testing.T) {
	salesProject(t)
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "1")
	ft(t, "source", "generate", "extraction", "--world", "train-c74111-1", "-n", "6", "--fake")
	ft(t, "quality", "run", "--fake", "--yes")
	var ids []string
	for _, r := range recordsWhere(t, func(r *curation.Record) bool { return r.State == curation.StateNeedsReview }) {
		ids = append(ids, r.ID)
	}
	ft(t, append([]string{"review", "approve"}, ids...)...)
	ft(t, "data", "build", "--train", "1", "--val", "0", "--test", "0")
	// A record approved before the criterion was used (bypassing the checks, as an import would).
	base := recordsWhere(t, func(r *curation.Record) bool { return r.State == curation.StateApproved })[0]
	msgs := withArgs(t, base.Messages, func(l *sales.Label) {
		l.Mutations = append(l.Mutations, sales.Mutation{Intent: "UpdateDimension", DealID: "deal_042", Fields: map[string]string{"dimension": "P3", "dimension_state": "half", "criterion": "star-5"}, Evidence: "x"})
	})
	s := openSalesStore(t)
	ctx := context.Background()
	r, err := s.CreateRecord(ctx, curation.Author{Name: "import", Kind: curation.System}, curation.NewRecord{Messages: msgs, ToolSet: base.ToolSet, Category: base.Category, Provenance: base.Provenance})
	if err != nil {
		t.Fatal(err)
	}
	s.SetState(ctx, curation.Author{Name: "quality", Kind: curation.System}, r.ID, curation.StateNeedsReview, "test")
	if err := s.SetState(ctx, curation.Author{Name: "felix", Kind: curation.Human}, r.ID, curation.StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	s.Close()
	_, err = ftOut(t, "data", "build", "--train", "1", "--val", "0", "--test", "0")
	if err == nil || !strings.Contains(err.Error(), r.ID) || !strings.Contains(err.Error(), "star-5 指导目标报价") || !strings.Contains(err.Error(), sales.FlagExcluded) {
		t.Fatalf("got %v", err)
	}
}

// TestExpertGoldUnknownEntity: an expert-written gold item naming a person who isn't in the
// referenced snapshot fails the gold check, naming the item.
func TestExpertGoldUnknownEntity(t *testing.T) {
	salesProject(t)
	ft(t, "sales", "world", "--pack", "c74111", "--seed", "2", "--split", "eval")
	qc, _ := loadQualityConfig(defaultQualityConfig)
	env := harness.NewSalesEnv(qc)
	w, _ := env.World("eval-c74111-2")
	at := w.Start.AddDate(0, 0, 30).Add(10 * 3600e9)
	snap := sales.TakeSnapshot(w, at)
	p := snap.People[0]
	var deal string
	for d := range p.Deals {
		deal = d
	}
	item := func(id, who string) sales.GoldItem {
		u := "今天见了" + p.CallName + "，聊了聊他们的需求"
		return sales.GoldItem{ID: id, Pack: "c74111", PackVersion: 3, World: w.ID, AsOf: at.Format("2006-01-02T15:04:05Z07:00"), RecordedAt: at.Format("2006-01-02T15:04:05Z07:00"),
			Utterance: u, Source: "expert", Expected: sales.Label{Mutations: []sales.Mutation{{Intent: "LogAction", DealID: deal, StakeholderID: who, Fields: map[string]string{"action_type": "需求挖掘"}, Evidence: u}}}}
	}
	os.MkdirAll("data/gold", 0o755)
	os.WriteFile("data/gold/expert.jsonl", sales.EncodeGold([]sales.GoldItem{item("g-ok", p.ID), item("g-bad", "p_999")}), 0o644)
	_, err := ftOut(t, "data", "gold", "check", "data/gold/expert.jsonl")
	if err == nil || !strings.Contains(err.Error(), "item g-bad: unknown_entity") || strings.Contains(err.Error(), "item g-ok") {
		t.Fatalf("got %v", err)
	}
}
