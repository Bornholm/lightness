package http

import (
	"net/http"

	"github.com/bornholm/lightness/internal/http/view"
)

// handleAccount shows the page of the account: who is signed in, the theme,
// and the pages the bottom bar of a phone has no room for.
func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	storages, err := s.allowedStorages(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	workspaces, err := s.Workspaces.List(r.Context(), PrincipalFrom(r.Context()))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	render(w, r, http.StatusOK, view.Account(view.AccountData{
		Page: s.Page(r, "Compte", view.ActiveAccount),
		// Without a place for a workspace the first steps lead nowhere.
		Recall: s.personalAllowed(r) || len(storages)+len(workspaces) > 0,
	}))
}
