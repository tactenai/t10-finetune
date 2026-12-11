package tunemodule

import (
	"net/http"

	"github.com/xiant10/t10-modkit/httpjson"
	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// access is GET /v1/access: what every module answers (the person, their tenant and the
// module's permissions they hold), and the projects they can open with their roles in each.
func (s *Server) access(w http.ResponseWriter, r *http.Request) {
	c, ok := s.person(w, r)
	if !ok {
		return
	}
	type projectRoles struct {
		Name string `json:"name"`
		Roles
	}
	projects := []projectRoles{}
	if s.Root != nil {
		all, err := s.Root.For(curation.Scope{Tenant: c.TenantID}).ProjectRows(r.Context(), false)
		if err != nil {
			httpjson.Error(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		for _, p := range all {
			if ro := RolesIn(c, p); ro.See || ro.Admin {
				projects = append(projects, projectRoles{p.Name, ro})
			}
		}
	}
	module.Reply(w, 200, map[string]any{"tenant_id": c.TenantID, "user_id": c.UserID, "tenant_admin": c.TenantAdmin,
		"permissions": c.Permissions, "projects": projects})
}

// projectInfo is GET /v1/projects/{project}.
func (s *Server) projectInfo(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedSee)
	if !ok {
		return
	}
	counts, err := q.Store.StateCounts(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	module.Reply(w, 200, map[string]any{"name": q.Project.Name, "template": q.Project.Template, "roles": q.Roles,
		"reviewers": q.Project.Settings.Reviewers, "operators": q.Project.Settings.Operators, "counts": counts})
}

// setState is POST /v1/projects/{project}/records/{id}/state, {"to": state, "reason": text}:
// a reviewer's decision on a record.
func (s *Server) setState(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedReview)
	if !ok {
		return
	}
	var in struct {
		To     curation.State `json:"to"`
		Reason string         `json:"reason"`
	}
	if !httpjson.Decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	if err := q.Store.SetState(r.Context(), q.Author, id, in.To, in.Reason); err != nil {
		storeError(w, err)
		return
	}
	rec, err := q.Store.Get(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	module.Reply(w, 200, map[string]any{"id": rec.ID, "state": rec.State})
}
