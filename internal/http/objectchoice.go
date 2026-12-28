package http

import (
	"net/http"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
)

// The objects a user leaves to the agent of a workspace, next to the message.

type objectChoiceJSON struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Used       bool   `json:"used"`
	Personal   bool   `json:"personal,omitempty"`
	Restricted bool   `json:"restricted,omitempty"`
}

type objectKindJSON struct {
	Label   string             `json:"label"`
	Objects []objectChoiceJSON `json:"objects"`
}

// objectsJSON lists the objects a user chooses from. Held names those the agent
// no longer uses, but whose content still keeps the conversation to some
// models.
type objectsJSON struct {
	Kinds []objectKindJSON `json:"kinds"`
	Held  []string         `json:"held"`
}

func toObjectsJSON(view *service.ObjectsView) objectsJSON {
	out := objectsJSON{Kinds: []objectKindJSON{}, Held: []string{}}

	for _, kind := range view.Kinds {
		choices := make([]objectChoiceJSON, 0, len(kind.Objects))
		for _, object := range kind.Objects {
			choices = append(choices, objectChoiceJSON{ID: object.ID, Name: object.Name, Used: object.Used, Personal: object.Personal, Restricted: object.Restricted})
		}
		out.Kinds = append(out.Kinds, objectKindJSON{Label: kind.Kind.Plural, Objects: choices})
	}
	for _, object := range view.Rule.Objects {
		if object.Held {
			out.Held = append(out.Held, object.Name)
		}
	}

	return out
}

func (s *Server) writeObjects(w http.ResponseWriter, r *http.Request, id string) {
	workspace, view, err := s.Conversations.WorkspaceObjects(r.Context(), PrincipalFrom(r.Context()), id)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	models := view.Models
	if models == nil {
		models = []model.CatalogEntry{}
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"workspace": s.describeWorkspace(r.Context(), workspace), "objects": toObjectsJSON(view), "models": models,
	})
}

func (s *Server) handleWorkspaceObjects(w http.ResponseWriter, r *http.Request) {
	s.writeObjects(w, r, r.PathValue("id"))
}

// handleWorkspaceObjectChoice turns one object on or off.
func (s *Server) handleWorkspaceObjectChoice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Used bool `json:"used"`
	}
	if err := DecodeJSON(w, r, 4<<10, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	id, object := r.PathValue("id"), r.PathValue("object")

	used := []string{}
	if req.Used {
		used = append(used, object)
	}

	if _, _, err := s.Conversations.ChooseObjects(r.Context(), PrincipalFrom(r.Context()), id, []string{object}, used); err != nil {
		s.WriteError(w, r, err)

		return
	}

	s.writeObjects(w, r, id)
}

func (s *Server) handleWorkspaceObjectsForm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	_ = r.ParseForm()

	before, after, err := s.Conversations.ChooseObjects(r.Context(), PrincipalFrom(r.Context()), id, r.PostForm["shown"], r.PostForm["used"])
	if err != nil {
		message, ok := userMessage(err)
		if !ok {
			s.pageError(w, r, err)

			return
		}

		flashRedirect(w, r, "/w/"+id+"/settings", "danger", message)

		return
	}

	text := "C'est enregistré. L'agent en tient compte dès votre prochain message."
	switch {
	case before.ModelID == after.ModelID:
	case after.ModelID == "":
		text = "C'est enregistré. Le modèle choisi ne peut pas lire tout ce que la conversation utilise : choisissez-en un autre avant votre prochain message."
	default:
		text = "C'est enregistré. Le modèle a changé : un seul peut lire tout ce que la conversation utilise."
	}

	flashRedirect(w, r, "/w/"+id+"/settings", "ok", text)
}

// modelMessage says why a model is refused.
func modelMessage(err *service.ModelNotAllowedError) string {
	if err.Decision.Reason == service.DecisionObjects {
		return "Ce modèle ne peut pas lire « " + strings.Join(err.Objects, " », « ") + " », que la conversation utilise. Choisissez-en un autre."
	}

	return "Ce modèle n'est plus disponible pour vous. Choisissez-en un autre."
}
