package curation

import (
	"errors"
	"testing"

	"t10-finetune/internal/projectcfg"
)

func TestProjectRowsPerTenant(t *testing.T) {
	root, _ := OpenTestPostgres(t)
	a, b := root.For(Scope{Tenant: "ten_a"}), root.For(Scope{Tenant: "ten_b"})
	admin := Author{Name: "usr_admin", Kind: Human}
	settings := projectcfg.Settings{LLM: projectcfg.LLMConfig{Model: "smart", SpendLimit: 5}}
	if _, err := a.CreateProject(ctx, admin, ProjectRow{Name: "sales", Template: "sales-extractor", Settings: settings}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateProject(ctx, admin, ProjectRow{Name: "sales"}); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("duplicate in tenant: %v", err)
	}
	if _, err := b.CreateProject(ctx, admin, ProjectRow{Name: "sales"}); err != nil {
		t.Fatalf("same name in another tenant: %v", err)
	}
	if _, err := a.CreateProject(ctx, admin, ProjectRow{Name: "Sales Team"}); err == nil {
		t.Fatal("bad name accepted")
	}
	p, err := a.ProjectRow(ctx, "sales")
	if err != nil || p.Template != "sales-extractor" || p.Settings.LLM.Model != "smart" || len(p.Settings.Reviewers) != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	if err := a.SetProjectMembers(ctx, "sales", []string{"usr_1"}, []string{"usr_2"}); err != nil {
		t.Fatal(err)
	}
	got, err := RowSettings{Store: a, Name: "sales"}.Settings(ctx)
	if err != nil || got.Reviewers[0] != "usr_1" || got.Operators[0] != "usr_2" || got.LLM.SpendLimit != 5 {
		t.Fatalf("%+v %v", got, err)
	}
	if bp, _ := b.ProjectRow(ctx, "sales"); len(bp.Settings.Reviewers) != 0 {
		t.Fatalf("tenant b sees a's members: %+v", bp.Settings)
	}
	if err := a.ArchiveProject(ctx, "sales"); err != nil {
		t.Fatal(err)
	}
	if ps, _ := a.ProjectRows(ctx, false); len(ps) != 0 {
		t.Fatalf("archived listed: %d", len(ps))
	}
	if ps, _ := a.ProjectRows(ctx, true); len(ps) != 1 || !ps[0].Archived {
		t.Fatalf("with archived: %+v", ps)
	}
	if err := a.SetProjectMembers(ctx, "nope", nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing project: %v", err)
	}
}

func TestProjectRowsRefusedLocally(t *testing.T) {
	s, err := Open(t.TempDir() + "/c.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ProjectRows(ctx, false); !errors.Is(err, ErrLocalProjects) {
		t.Fatalf("got %v", err)
	}
}
