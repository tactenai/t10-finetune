package reviewapp

import (
	"fmt"
	"net/http"
	"strings"
)

// opsOnly lets only the project's operators through to h: the actions that write files,
// build datasets, change the registry or start jobs. Anyone else gets 403 saying where
// operators are listed. Reviewers keep their review actions and the read-only pages.
func (s *Server) opsOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if who := s.author(r); !s.Store.CanOperate(who) {
			ops := strings.Join(s.Store.Operators(), ", ")
			if ops == "" {
				ops = "none yet"
			}
			refuse(w, http.StatusForbidden, "Only operators can do this",
				fmt.Sprintf("%s can review this project but isn't one of its operators, so nothing was changed. Operators are listed in %s (operators: [name, …]); this project's operators: %s.",
					who.Name, s.opsHint(), ops))
			return
		}
		h(w, r)
	}
}

// opsHint is where a project's operators are set.
func (s *Server) opsHint() string {
	if s.ReadOnlyHint == "ft.yaml" {
		return "the project's ft.yaml"
	}
	return s.ReadOnlyHint
}
