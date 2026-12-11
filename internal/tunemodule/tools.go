package tunemodule

import (
	"context"
	"slices"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// tools are the module's own agent tools; its ontology adds the generated tune_* ones.
func (s *Server) tools() []module.Tool {
	return []module.Tool{{
		Name:        "tune_projects",
		Description: "List the fine-tune projects this person can open, with whether they review or operate each.",
		Action:      "tune:read",
		ReadOnly:    true,
		Schema:      module.Schema(nil, map[string]any{}),
		Run:         module.Args(s.toolProjects),
	}}
}

type projectSummary struct {
	Name     string `json:"name"`
	Template string `json:"template,omitempty"`
	Reviewer bool   `json:"reviewer"`
	Operator bool   `json:"operator"`
}

func (s *Server) toolProjects(ctx context.Context, c module.Caller, _ struct{}) (any, error) {
	ps, err := s.visibleProjects(ctx, c)
	if err != nil {
		return nil, err
	}
	out := []projectSummary{}
	for _, p := range ps {
		out = append(out, projectSummary{Name: p.Name, Template: p.Template,
			Reviewer: slices.Contains(p.Settings.Reviewers, c.UserID), Operator: slices.Contains(p.Settings.Operators, c.UserID)})
	}
	return map[string]any{"projects": out}, nil
}

// visibleProjects are the tenant's open projects the person may see.
func (s *Server) visibleProjects(ctx context.Context, c module.Caller) ([]*curation.ProjectRow, error) {
	if s.Root == nil {
		return nil, nil
	}
	all, err := s.Root.For(curation.Scope{Tenant: c.TenantID}).ProjectRows(ctx, false)
	if err != nil {
		return nil, err
	}
	var out []*curation.ProjectRow
	for _, p := range all {
		if canSee(c, p) {
			out = append(out, p)
		}
	}
	return out, nil
}
