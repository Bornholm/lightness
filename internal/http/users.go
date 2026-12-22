package http

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
)

const usersPage = "/admin/users"

func (s *Server) mountUsers() {
	s.mux.Handle("GET "+usersPage, s.Admin(s.handleUsers))
	s.mux.Handle("POST "+usersPage+"/first-steps", s.Admin(s.handleUserFirstSteps))
	s.mux.Handle("POST "+usersPage+"/{action}", s.Admin(s.handleUserAction))
}

// handleUsers lists everyone who signed in at least once, with what the
// rules give them now and what they did with their workspaces.
func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.Access.Users(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	query := strings.TrimSpace(r.URL.Query().Get("q"))
	needle := strings.ToLower(query)
	self := PrincipalFrom(r.Context()).User.ID

	data := view.UsersData{Page: s.Page(r, "Utilisateurs", "users"), Query: query, Total: len(users)}
	data.FlashKind, data.Flash = flash(r)

	for _, user := range users {
		if user.User.Blocked() {
			data.Blocked++
		}

		if needle != "" && !strings.Contains(strings.ToLower(user.User.Email+"\n"+user.User.DisplayName), needle) {
			continue
		}

		data.Users = append(data.Users, view.UserRow{UserView: user, Self: user.User.ID == self})
	}

	render(w, r, http.StatusOK, view.Users(data))
}

func (s *Server) handleUserAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if action != "block" && action != "unblock" {
		http.NotFound(w, r)

		return
	}

	back := usersBack(r)
	id := r.PostFormValue("id")

	user, err := s.Access.SetBlocked(r.Context(), PrincipalFrom(r.Context()), id, action == "block")

	var refused *service.UserError

	switch {
	case errors.As(err, &refused):
		flashRedirect(w, r, back, "danger", refused.Message)

		return
	case errors.Is(err, port.ErrNotFound):
		flashRedirect(w, r, back, "danger", "Ce compte n'existe pas.")

		return
	case err != nil:
		s.pageError(w, r, err)

		return
	}

	// The audit log names accounts by their identifier, as for the actor.
	s.audit(r, "user."+action, user.ID, "ok")

	name := accountName(user)

	if action == "block" {
		flashRedirect(w, r, back, "ok", "Le compte "+name+" est bloqué. Ses sessions sont fermées.")

		return
	}

	flashRedirect(w, r, back, "ok", "Le compte "+name+" est débloqué.")
}

// usersBack is the list of the users, as it was filtered.
func usersBack(r *http.Request) string {
	if query := r.PostFormValue("q"); query != "" {
		return usersPage + "?q=" + url.QueryEscape(query)
	}

	return usersPage
}

func accountName(user *model.User) string {
	if user.Email != "" {
		return user.Email
	}

	return user.DisplayName
}

// handleUserFirstSteps makes a user start over: the list of the first steps
// and the tour of the workspace come back as on their first sign-in.
func (s *Server) handleUserFirstSteps(w http.ResponseWriter, r *http.Request) {
	user, err := s.Access.Identities.GetUser(r.Context(), r.PostFormValue("id"))
	if errors.Is(err, port.ErrNotFound) {
		flashRedirect(w, r, usersBack(r), "danger", "Ce compte n'existe pas.")

		return
	}

	if err != nil {
		s.pageError(w, r, err)

		return
	}

	if err := s.Onboarding.Reset(r.Context(), user.ID); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "user.first_steps_reset", user.ID, "ok")
	flashRedirect(w, r, usersBack(r), "ok", "« Premiers pas » et la visite reviendront pour "+accountName(user)+".")
}
