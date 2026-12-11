package curation

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgradeFromV5MarksNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v5.db")
	s, _ := Open(path)
	r := newRec(t, s)
	DowngradeForTest(t, s, 5)
	s.Close()
	s, err := OpenProject(path, "order-management")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, _ := s.Project(ctx); got != "order-management" {
		t.Fatalf("project %q", got)
	}
	if _, err := s.Get(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
}

func TestOpenProjectRefusesOtherProject(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	s, err := OpenProject(path, "order-management")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	_, err = OpenProject(path, "sales")
	if !errors.Is(err, ErrWrongProject) || !strings.Contains(err.Error(), `"order-management"`) || !strings.Contains(err.Error(), `"sales"`) {
		t.Fatalf("got %v", err)
	}
	// The root layout opens any store without checking.
	if s, err := OpenProject(path, ""); err != nil {
		t.Fatal(err)
	} else {
		s.Close()
	}
}

func TestReviewerList(t *testing.T) {
	s := openTemp(t)
	s.SetProject(ctx, "sales")
	r := newRec(t, s)
	s.SetState(ctx, tool, r.ID, StateNeedsReview, "checked")
	s.SetReviewers([]string{"felix"})
	bob := Author{Name: "bob", Kind: Human}
	err := s.SetState(ctx, bob, r.ID, StateApproved, "")
	project, _ := s.Project(ctx) // sales, or the scope's project on Postgres
	if !errors.Is(err, ErrNotReviewer) || !strings.Contains(err.Error(), "project "+project) || !strings.Contains(err.Error(), "felix") {
		t.Fatalf("got %v", err)
	}
	if got, _ := s.Get(ctx, r.ID); got.State != StateNeedsReview {
		t.Fatalf("state changed to %s", got.State)
	}
	for name, op := range map[string]func() error{
		"edit":      func() error { _, err := s.AddRevision(ctx, bob, r.ID, qa("q", "a"), "x"); return err },
		"guideline": func() error { _, err := s.AddGuideline(ctx, bob, GuidelineReview, "be kind"); return err },
		"restore":   func() error { return s.RestoreFlag(ctx, bob, r.ID, "rule", "x") },
		"create": func() error {
			_, err := s.CreateRecord(ctx, bob, NewRecord{Messages: qa("q", "a"), Provenance: Provenance{Origin: OriginManual}})
			return err
		},
		"bulk": func() error { _, err := s.ApproveRoundRest(ctx, bob, "round_x"); return err },
	} {
		if err := op(); !errors.Is(err, ErrNotReviewer) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// System tools and listed reviewers are unaffected. An empty list allows everyone
	// locally, and no one in the module.
	if err := s.SetState(ctx, Author{Name: "felix", Kind: Human}, r.ID, StateApproved, ""); err != nil {
		t.Fatal(err)
	}
	newRec(t, s)
	s.SetReviewers(nil)
	_, err = s.AddGuideline(ctx, bob, GuidelineReview, "be kind")
	if local := s.Dialect() == SQLite; (err == nil) != local {
		t.Fatalf("empty list (local %v): %v", local, err)
	}
}

func TestUpgradeFromV6KeepsRecordsAndPinsPacks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v6.db")
	s, _ := Open(path)
	r := newRec(t, s)
	before, _ := s.Get(ctx, r.ID)
	DowngradeForTest(t, s, 6)
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	after, err := s.Get(ctx, r.ID)
	if err != nil || after.RevisionID != before.RevisionID || AllText(after.Messages) != AllText(before.Messages) {
		t.Fatalf("%+v %v", after, err)
	}
	if err := s.PinPackVersion(ctx, "c74111", 3, "aaaa"); err != nil {
		t.Fatal(err)
	}
	if err := s.PinPackVersion(ctx, "c74111", 3, "aaaa"); err != nil {
		t.Fatal(err)
	}
	err = s.PinPackVersion(ctx, "c74111", 3, "bbbb")
	if !errors.Is(err, ErrPackChanged) || !strings.Contains(err.Error(), "aaaa") || !strings.Contains(err.Error(), "version 3") {
		t.Fatalf("got %v", err)
	}
	if err := s.PinPackVersion(ctx, "c74111", 4, "bbbb"); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeToScopedRowsKeepsHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v7.db")
	s, err := OpenProject(path, "sales")
	if err != nil {
		t.Fatal(err)
	}
	r := newRec(t, s)
	if _, err := s.AddRevision(ctx, Author{Name: "felix", Kind: Human}, r.ID, qa("What is 2+2?", "4.0"), "fix"); err != nil {
		t.Fatal(err)
	}
	p, err := s.CreateProposal(ctx, Author{Name: "agent:x", Kind: Agent}, ProposalInput{RecordID: r.ID, Messages: qa("What is 2+2?", "four")})
	if err != nil {
		t.Fatal(err)
	}
	DowngradeForTest(t, s, 7)
	s.Close()

	s, err = OpenProject(path, "sales")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	revs, err := s.Revisions(ctx, r.ID)
	if err != nil || len(revs) != 2 || got.Messages[1].Content != "4.0" {
		t.Fatalf("revisions %d %v, current %q", len(revs), err, got.Messages[1].Content)
	}
	if gp, err := s.GetProposal(ctx, p.ID); err != nil || gp.Status != ProposalPending {
		t.Fatalf("proposal %+v %v", gp, err)
	}
	for _, tbl := range scopedTables {
		var bad int
		if err := s.db.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+tbl+` WHERE tenant_id <> 'local' OR project_id <> 'sales'`).Scan(&bad); err != nil || bad != 0 {
			t.Fatalf("%s: %d rows out of scope (%v)", tbl, bad, err)
		}
	}
}

func TestReviewerOfAnotherProject(t *testing.T) {
	eachBackend(t, func(t *testing.T, o opener, root *Store) {
		sales := root.For(Scope{Tenant: "ten_a", Project: "sales"})
		om := root.For(Scope{Tenant: "ten_a", Project: "order-management"})
		sales.SetReviewers([]string{"usr_2"})
		om.SetReviewers([]string{"usr_1"})
		r, err := sales.CreateRecord(ctx, tool, NewRecord{Messages: qa("q", "a"), Provenance: Provenance{Origin: OriginImport}})
		if err != nil {
			t.Fatal(err)
		}
		if err := sales.SetState(ctx, tool, r.ID, StateNeedsReview, "checked"); err != nil {
			t.Fatal(err)
		}
		mei := Author{Name: "usr_1", Kind: Human, Display: "Mei"}
		if !om.CanReview(mei) || sales.CanReview(mei) {
			t.Fatal("membership not per project")
		}
		err = sales.SetState(ctx, mei, r.ID, StateApproved, "")
		if !errors.Is(err, ErrNotReviewer) || !strings.Contains(err.Error(), "usr_2") || !strings.Contains(err.Error(), "project sales") {
			t.Fatalf("got %v", err)
		}
		if got, _ := sales.Get(ctx, r.ID); got.State != StateNeedsReview {
			t.Fatalf("state %s", got.State)
		}
		// An empty list: anyone locally, no one in the module.
		empty := root.For(Scope{Tenant: "ten_a", Project: "empty"})
		if empty.CanReview(mei) != (root.Dialect() == SQLite) {
			t.Fatalf("empty list on %s: %v", root.Dialect(), empty.CanReview(mei))
		}
		// Operators are explicit everywhere, and agents never review or operate.
		sales.SetOperators([]string{"usr_2"})
		if sales.CanOperate(mei) || !sales.CanOperate(Author{Name: "usr_2", Kind: Human}) || sales.CanOperate(Author{Name: "usr_2", Kind: Agent}) || sales.CanReview(Author{Name: "usr_2", Kind: Agent}) {
			t.Fatal("operator rules")
		}
	})
}
