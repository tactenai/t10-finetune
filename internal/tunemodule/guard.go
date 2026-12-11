package tunemodule

import (
	"errors"
	"net/http"
	"slices"

	"github.com/xiant10/t10-modkit/httpjson"
	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// Need is what a route needs of the person in the project it names.
type Need int

const (
	NeedSee     Need = iota // tune:read, or any membership of the project
	NeedReview              // tune:review and the project's reviewer list
	NeedOperate             // tune:operate and the project's operator list
	NeedAdmin               // tune:admin (projects and their members)
)

// Roles are what a person may do in one project.
type Roles struct {
	See     bool `json:"see"`
	Review  bool `json:"review"`
	Operate bool `json:"operate"`
	Admin   bool `json:"admin"`
}

// RolesIn works out a person's roles in a project: catalog permissions, and for reviewing and
// operating, membership of the project's lists as well. A tenant administrator holds every
// permission but still reviews or operates only where listed.
func RolesIn(c module.Caller, p *curation.ProjectRow) Roles {
	reviewer := slices.Contains(p.Settings.Reviewers, c.UserID)
	operator := slices.Contains(p.Settings.Operators, c.UserID)
	return Roles{
		See:     has(c, PermRead) || reviewer || operator,
		Review:  has(c, PermReview) && reviewer,
		Operate: has(c, PermOperate) && operator,
		Admin:   has(c, PermAdmin),
	}
}

func (r Roles) allows(n Need) bool {
	switch n {
	case NeedSee:
		return r.See || r.Admin
	case NeedReview:
		return r.Review
	case NeedOperate:
		return r.Operate
	case NeedAdmin:
		return r.Admin
	}
	return false
}

// Req is a request the guard let through: the person, the project, a store handle scoped to
// it with its reviewer and operator lists, and the person's roles there.
type Req struct {
	Caller  module.Caller
	Project *curation.ProjectRow
	Store   *curation.Store
	Roles   Roles
	Author  curation.Author
}

// person is the signed-in person, from a bearer token or the session cookie. An agent's
// delegated token is refused with 401 person_token_required, as on the ontology's routes:
// people decide here; agents work through the tools.
func (s *Server) person(w http.ResponseWriter, r *http.Request) (module.Caller, bool) {
	hdr := r.Header.Get("Authorization")
	if hdr == "" {
		return s.Person(w, r) // the web app's session cookie
	}
	c, err := s.Access.Person(r.Context(), hdr)
	if errors.Is(err, module.ErrForbidden) {
		if _, aerr := s.Access.Agent(r.Context(), hdr, PermRead); aerr == nil {
			httpjson.Error(w, http.StatusUnauthorized, "person_token_required", "a person decides here; agents use the tune_* tools")
			return module.Caller{}, false
		}
	}
	if err != nil {
		module.Refuse(w, err)
		return module.Caller{}, false
	}
	return c, true
}

// personPage is the person on a page: a browser that isn't signed in goes to sign-in (as
// PersonPage does); a bearer token is checked as on the API, so an agent's is refused.
func (s *Server) personPage(w http.ResponseWriter, r *http.Request) (module.Caller, bool) {
	if r.Header.Get("Authorization") != "" {
		return s.person(w, r)
	}
	return s.PersonPage(w, r)
}

// project resolves {project} for the person and checks they may do what the route needs. A
// project they can't see is answered as not found, exactly as one that doesn't exist.
func (s *Server) project(w http.ResponseWriter, r *http.Request, need Need) (*Req, bool) {
	c, ok := s.person(w, r)
	if !ok {
		return nil, false
	}
	if t := r.PathValue("tenant"); t != "" && t != c.TenantID {
		httpjson.Error(w, http.StatusNotFound, "not_found", "")
		return nil, false
	}
	name := r.PathValue("project")
	p, err := s.Root.For(curation.Scope{Tenant: c.TenantID}).ProjectRow(r.Context(), name)
	if err != nil || p.Archived {
		if err == nil || errors.Is(err, curation.ErrNotFound) {
			httpjson.Error(w, http.StatusNotFound, "not_found", "no project "+name)
		} else {
			httpjson.Error(w, http.StatusInternalServerError, "internal", err.Error())
		}
		return nil, false
	}
	roles := RolesIn(c, p)
	if !roles.See && !roles.Admin {
		httpjson.Error(w, http.StatusNotFound, "not_found", "no project "+name)
		return nil, false
	}
	if !roles.allows(need) {
		httpjson.Error(w, http.StatusForbidden, "forbidden", needMessage(need, p))
		return nil, false
	}
	st := s.Root.For(curation.Scope{Tenant: c.TenantID, Project: p.Name})
	st.SetReviewers(p.Settings.Reviewers)
	st.SetOperators(p.Settings.Operators)
	a := author(c, "")
	return &Req{Caller: c, Project: p, Store: st, Roles: roles, Author: a}, true
}

func needMessage(n Need, p *curation.ProjectRow) string {
	switch n {
	case NeedReview:
		return "reviewing needs tune:review and a place on project " + p.Name + "'s reviewer list"
	case NeedOperate:
		return "this needs tune:operate and a place on project " + p.Name + "'s operator list"
	case NeedAdmin:
		return "this needs tune:admin"
	}
	return ""
}

// storeError answers a curation error with the status it means.
func storeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, curation.ErrNotFound):
		httpjson.Error(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, curation.ErrNotReviewer), errors.Is(err, curation.ErrHumanOnly):
		httpjson.Error(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, curation.ErrNotReviewable), errors.Is(err, curation.ErrFlagged), errors.Is(err, curation.ErrContaminated),
		errors.Is(err, curation.ErrNotPending), errors.Is(err, curation.ErrStaleProposal), errors.Is(err, curation.ErrProjectExists):
		httpjson.Error(w, http.StatusConflict, "wrong_state", err.Error())
	case errors.Is(err, curation.ErrReasonRequired), errors.Is(err, curation.ErrInvalidState), errors.Is(err, curation.ErrInvalidMessages):
		httpjson.Error(w, http.StatusBadRequest, "invalid_request", err.Error())
	default:
		httpjson.Error(w, http.StatusInternalServerError, "internal", err.Error())
	}
}
