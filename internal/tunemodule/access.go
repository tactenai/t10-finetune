package tunemodule

import (
	"slices"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// Permissions in the module's catalog (module/permissions/tune.yaml).
const (
	PermRead    = "tune:read"
	PermReview  = "tune:review"
	PermOperate = "tune:operate"
	PermAdmin   = "tune:admin"
)

// has reports whether the caller holds a permission; a tenant administrator holds them all.
func has(c module.Caller, perm string) bool {
	return c.TenantAdmin || slices.Contains(c.Permissions, perm)
}

// author is who a change is recorded as: the person, and the agent when one acts for them.
func author(c module.Caller, display string) curation.Author {
	a := curation.Author{Name: c.UserID, Kind: curation.Human, Display: display}
	if c.Agent != "" {
		a.Kind, a.Via = curation.Agent, c.Agent
	}
	return a
}

// canSee reports whether a person may open a project: anyone holding tune:read or
// tune:admin, and every reviewer and operator of it.
func canSee(c module.Caller, p *curation.ProjectRow) bool {
	r := RolesIn(c, p)
	return r.See || r.Admin
}
