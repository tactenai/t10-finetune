package tunemodule

import (
	"context"
	"errors"
	"fmt"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/projectcfg"
)

// Standalone is who `make alone` signs in as (t10-modkit's stand-in for auth-server).
const (
	StandaloneTenant = "ten_alone"
	StandaloneUser   = "usr_alone"
)

// SeedStandalone gives a module running alone something to look at: project sales, with the
// standalone person as its reviewer and operator, and a few example records, one waiting for
// review; and project support, which someone else reviews. Sales is seeded last, so its record
// is the newest. It does nothing when the projects exist.
func SeedStandalone(ctx context.Context, root *curation.Store) error {
	t := root.For(curation.Scope{Tenant: StandaloneTenant})
	if _, err := t.ProjectRow(ctx, "sales"); err == nil {
		return nil
	} else if !errors.Is(err, curation.ErrNotFound) {
		return err
	}
	seed := curation.Author{Name: "tune-standalone", Kind: curation.System}
	// Project support: usr_example reviews it, not the standalone person, so the conformance
	// suite finds an action the module's own rule refuses (only listed reviewers decide).
	if _, err := t.CreateProject(ctx, seed, curation.ProjectRow{Name: "support", Template: "order-management",
		Settings: projectcfg.Settings{Reviewers: []string{"usr_example"}}}); err != nil {
		return err
	}
	sp := root.For(curation.Scope{Tenant: StandaloneTenant, Project: "support"})
	r4, err := sp.CreateRecord(ctx, seed, curation.NewRecord{ID: "r_example4", Category: "capture",
		Messages:   []curation.Message{{Role: "user", Content: "How long do refunds take?"}, {Role: "assistant", Content: "Within fourteen days."}},
		Provenance: curation.Provenance{Origin: curation.OriginSynthetic, SourceRef: "standalone example"}})
	if err != nil {
		return err
	}
	if err := sp.SetState(ctx, seed, r4.ID, curation.StateNeedsReview, "example: checked"); err != nil {
		return err
	}
	members := []string{StandaloneUser}
	if _, err := t.CreateProject(ctx, seed, curation.ProjectRow{Name: "sales", Template: "sales-extractor",
		Settings: projectcfg.Settings{Reviewers: members, Operators: members, LLM: projectcfg.LLMConfig{Model: "fast", SpendLimit: 1}}}); err != nil {
		return err
	}
	p := root.For(curation.Scope{Tenant: StandaloneTenant, Project: "sales"})
	examples := [][2]string{
		{"今天拜访了市教育局的王科长，他说下季度预算会批下来。", `{"meetings":[{"with":"王科长","org":"市教育局"}],"signals":["下季度预算"]}`},
		{"李主任让我们下周三前把报价单发过去。", `{"todos":[{"what":"发报价单","due":"下周三","for":"李主任"}]}`},
		{"和张处长电话沟通，对方暂时没有采购计划。", `{"calls":[{"with":"张处长"}],"signals":["暂无采购计划"]}`},
	}
	for i, ex := range examples {
		r, err := p.CreateRecord(ctx, seed, curation.NewRecord{ID: fmt.Sprintf("r_example%d", i+1), Category: "capture",
			Messages:   []curation.Message{{Role: "user", Content: ex[0]}, {Role: "assistant", Content: ex[1]}},
			Provenance: curation.Provenance{Origin: curation.OriginSynthetic, SourceRef: "standalone example"}})
		if err != nil {
			return err
		}
		if i == 0 {
			if err := p.SetState(ctx, seed, r.ID, curation.StateNeedsReview, "example: checked"); err != nil {
				return err
			}
		}
	}
	return nil
}
