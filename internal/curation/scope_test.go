package curation

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

// opener opens an empty store whose root handle tests scope with For. Each backend the store
// supports adds one (the Postgres one in postgres_test.go, when TEST_DATABASE_URL is set).
type opener struct {
	name string
	// sameIDs: the backend keys records by scope, so two scopes may hold the same record ID.
	// A SQLite file is one project, and its record IDs are unique in it.
	sameIDs bool
	open    func(t *testing.T) *Store
}

var openers = []opener{{name: "sqlite", open: func(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "curation.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}}}

// eachBackend runs fn against every backend.
func eachBackend(t *testing.T, fn func(t *testing.T, o opener, s *Store)) {
	for _, o := range openers {
		t.Run(o.name, func(t *testing.T) { fn(t, o, o.open(t)) })
	}
}

// fill writes one of everything in a scope and returns the record and proposal it made.
func fill(t *testing.T, s *Store, id, text string) (*Record, *Proposal) {
	t.Helper()
	ts, err := s.PutToolSet(ctx, tool, "h", "v1", []ToolDef{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRecord(ctx, tool, NewRecord{ID: id, Messages: qa("q "+text, "a "+text), Category: text,
		Provenance: Provenance{Origin: OriginImport, SourceRef: text}})
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_ = ts
	must(s.PutSignal(ctx, Signal{RecordID: r.ID, Kind: SignalRule, Name: "rule_" + text}))
	_, err = s.AddGuideline(ctx, reviewer, GuidelineReview, "guide "+text)
	must(err)
	must(s.RecordLLMCall(ctx, "judge", "m", "v1", 1))
	b, err := s.CreateBatch(ctx, bot, "do "+text, "m", []string{r.ID})
	must(err)
	must(s.MarkBatchDone(ctx, b.ID, r.ID))
	_, err = s.SuggestGuideline(ctx, bot, GuidelineReview, "add "+text, "")
	must(err)
	_, err = s.CreateRound(ctx, reviewer, NewRound{Model: "m", TaskSet: text, Attempts: 1})
	must(err)
	must(s.PinPackVersion(ctx, "pack", 1, "hash-"+text))
	must(s.PutArtifact(ctx, ArtifactEntry{Kind: ArtifactDataset, Key: "v1", Summary: json.RawMessage(`{"name":"` + text + `"}`)}))
	p, err := s.CreateProposal(ctx, bot, ProposalInput{RecordID: r.ID, Messages: qa("q "+text, "better "+text), BatchID: b.ID})
	must(err)
	return r, p
}

func TestScopesAreIsolated(t *testing.T) {
	eachBackend(t, func(t *testing.T, o opener, root *Store) {
		a := root.For(Scope{Tenant: "ten_a", Project: "sales"})
		b := root.For(Scope{Tenant: "ten_b", Project: "sales"})
		a.SetReviewers([]string{reviewer.Name})
		b.SetReviewers([]string{reviewer.Name})
		idA, idB := "r_shared", "r_shared"
		if !o.sameIDs {
			idB = "r_other"
		}
		ra, pa := fill(t, a, idA, "alpha")
		rb, pb := fill(t, b, idB, "beta")

		// Reads see only their own scope.
		got, err := a.Get(ctx, ra.ID)
		if err != nil || got.Category != "alpha" {
			t.Fatalf("a.Get: %+v %v", got, err)
		}
		if !o.sameIDs {
			if _, err := a.Get(ctx, rb.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("a sees b's record: %v", err)
			}
		}
		if recs, _ := a.List(ctx, Filter{}); len(recs) != 1 || recs[0].Category != "alpha" {
			t.Fatalf("a.List: %d records", len(recs))
		}
		if revs, _ := a.Revisions(ctx, ra.ID); len(revs) != 1 {
			t.Fatalf("a.Revisions: %d", len(revs))
		}
		if chs, _ := a.StateChanges(ctx, ra.ID); len(chs) != 1 {
			t.Fatalf("a.StateChanges: %d", len(chs))
		}
		if sigs, _ := a.Signals(ctx, ra.ID); len(sigs) != 1 || sigs[0].Name != "rule_alpha" {
			t.Fatalf("a.Signals: %+v", sigs)
		}
		if ps, _ := a.Proposals(ctx, ProposalFilter{}); len(ps) != 1 || ps[0].ID != pa.ID {
			t.Fatalf("a.Proposals: %+v", ps)
		}
		if _, err := a.GetProposal(ctx, pb.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a sees b's proposal: %v", err)
		}
		if g, _ := a.CurrentGuideline(ctx, GuidelineReview); g == nil || g.Version != 1 || g.Body != "guide alpha" {
			t.Fatalf("a guideline: %+v", g)
		}
		if v, _ := a.LLMSpend(ctx, ""); v != 1 {
			t.Fatalf("a spend %v", v)
		}
		if ss, _ := a.GuidelineSuggestions(ctx, ""); len(ss) != 1 || ss[0].Addition != "add alpha" {
			t.Fatalf("a suggestions: %+v", ss)
		}
		if rs, _ := a.Rounds(ctx); len(rs) != 1 || rs[0].TaskSet != "alpha" {
			t.Fatalf("a rounds: %+v", rs)
		}
		if h, _ := a.PackHash(ctx, "pack", 1); h != "hash-alpha" {
			t.Fatalf("a pack hash %q", h)
		}
		if es, _ := a.Artifacts(ctx, ""); len(es) != 1 || string(es[0].Summary) != `{"name":"alpha"}` {
			t.Fatalf("a artifacts: %+v", es)
		}
		if ts, _ := a.ToolSetsForHarness(ctx, "h"); len(ts) != 1 {
			t.Fatalf("a tool sets %d", len(ts))
		}
		if c, _ := a.Counts(ctx); c.Records != 1 || c.Revisions != 1 || c.Proposals != 1 || c.Signals != 1 {
			t.Fatalf("a counts %+v", c)
		}
		if sc, _ := a.StateCounts(ctx); sc[StateDraft] != 1 {
			t.Fatalf("a state counts %+v", sc)
		}
		if p, _ := a.Project(ctx); root.Dialect() != SQLite && p != "sales" {
			t.Fatalf("a project %q", p)
		}

		// Writes from one scope can't reach the other's rows.
		if !o.sameIDs {
			if err := a.SetState(ctx, reviewer, rb.ID, StateRejected, "no"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("a.SetState on b: %v", err)
			}
			if _, err := a.AddRevision(ctx, reviewer, rb.ID, qa("x", "y"), "x"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("a.AddRevision on b: %v", err)
			}
			if err := a.RestoreFlag(ctx, reviewer, rb.ID, SignalRule, "rule_beta"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("a.RestoreFlag on b: %v", err)
			}
		}
		if _, err := a.AcceptProposal(ctx, reviewer, pb.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a.AcceptProposal on b: %v", err)
		}
		if err := a.RejectProposal(ctx, reviewer, pb.ID); err == nil {
			t.Fatal("a.RejectProposal on b succeeded")
		}
		if err := a.ClearSignals(ctx, SignalRule, ""); err != nil {
			t.Fatal(err)
		}
		if err := a.MarkDuplicate(ctx, rb.ID, ra.ID); err != nil {
			t.Fatal(err)
		}
		// b is untouched.
		gb, err := b.Get(ctx, rb.ID)
		if err != nil || gb.State != StateDraft || gb.DuplicateOf != "" || gb.Category != "beta" {
			t.Fatalf("b changed: %+v %v", gb, err)
		}
		if sigs, _ := b.Signals(ctx, rb.ID); len(sigs) != 1 {
			t.Fatalf("b signals cleared by a: %+v", sigs)
		}
		if p, _ := b.GetProposal(ctx, pb.ID); p.Status != ProposalPending {
			t.Fatalf("b proposal %s", p.Status)
		}
	})
}

func TestUnscopedHandleRefused(t *testing.T) {
	eachBackend(t, func(t *testing.T, o opener, root *Store) {
		u := root.For(Scope{})
		if _, err := u.Get(ctx, "r_x"); !errors.Is(err, ErrNoScope) {
			t.Fatalf("Get: %v", err)
		}
		if _, err := u.CreateRecord(ctx, tool, NewRecord{Messages: qa("q", "a"), Provenance: Provenance{Origin: OriginImport}}); !errors.Is(err, ErrNoScope) {
			t.Fatalf("CreateRecord: %v", err)
		}
		if _, err := u.List(ctx, Filter{}); !errors.Is(err, ErrNoScope) {
			t.Fatalf("List: %v", err)
		}
	})
}

func TestQueryWithoutScopeTokenRefused(t *testing.T) {
	s := openTemp(t)
	if _, err := s.DB().ExecContext(ctx, `UPDATE records SET state = 'approved' WHERE id = ?`, "r_x"); err == nil {
		t.Fatal("unscoped update ran")
	}
	if err := s.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM records r JOIN revisions v ON v.id = r.current_rev WHERE @scope(r)`).Scan(new(int)); err == nil {
		t.Fatal("join with one scope token ran")
	}
}
