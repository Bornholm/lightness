package http

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
)

type interactionOutcome = service.InteractionOutcome

const extensionsPage = "/admin/extensions"

func (s *Server) extensionError(w http.ResponseWriter, r *http.Request, err error) {
	var refused *service.ExtensionError
	if errors.As(err, &refused) {
		flashRedirect(w, r, "/admin/extensions", "danger", refused.Message)

		return
	}

	s.pageError(w, r, err)
}

func (s *Server) mountExtensions() {
	// The files of an extension are public: a sandboxed frame has no
	// origin, so it loads its scripts without the session cookie. They
	// are code an administrator approved, addressed by digest.
	s.mux.HandleFunc("GET /ext/{id}/{digest}/{path...}", s.handleExtensionFile)

	s.mux.Handle("POST /api/workspaces/{id}/interactions/{interaction...}", s.Authenticated(s.handleInteraction))
	s.mux.Handle("GET /api/workspaces/{id}/turns/{turn}/compaction", s.Authenticated(s.handleCompactionRequest))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/compaction", s.Authenticated(s.handleCompactionProposal))

	s.mux.Handle("GET /admin/extensions", s.Admin(s.handleExtensions))
	s.mux.Handle("POST /admin/extensions", s.Admin(s.handleExtensionInstall))
	s.mux.Handle("POST /admin/extensions/{action}", s.Admin(s.handleExtensionAction))

	s.mux.Handle("GET /admin/tools", s.Admin(s.handleServerTools))
}

func (s *Server) handleServerTools(w http.ResponseWriter, r *http.Request) {
	data := view.ServerToolsData{Page: s.Page(r, "Outils serveur", "tools")}

	if s.Conversations.Remote != nil {
		data.Plugins = s.Conversations.Remote.Plugins()
	}

	if s.Conversations.Instance != nil {
		data.Instance = s.Conversations.Instance.Tools()
	}

	render(w, r, http.StatusOK, view.ServerTools(data))
}

// extensionCSP is the policy of every file of an extension. The frame has
// no origin of its own, reaches no network, and cannot navigate or submit
// anywhere: what it does goes through the messages its host answers.
const extensionCSP = "sandbox allow-scripts; default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; font-src 'self' data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"

// extensionPreviewCSP is the policy of an extension with the capability
// preview: it may frame the preview of the workspace, which this instance
// serves, and nothing else. The frame cannot navigate out of the instance,
// which closes a way out for the data a preview shows.
const extensionPreviewCSP = extensionCSP + "; frame-src 'self'"

var extensionTypes = map[string]string{
	".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8", ".json": "application/json", ".svg": "image/svg+xml", ".png": "image/png",
	".jpg": "image/jpeg", ".webp": "image/webp", ".woff2": "font/woff2", ".wasm": "application/wasm", ".txt": "text/plain; charset=utf-8",
}

func (s *Server) handleExtensionFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("path")

	extension, data, err := s.Extensions.File(r.Context(), r.PathValue("id"), r.PathValue("digest"), name)
	if err != nil {
		http.NotFound(w, r)

		return
	}

	contentType, known := extensionTypes[path.Ext(name)]
	if !known {
		contentType = mime.TypeByExtension(path.Ext(name))
	}

	if contentType == "" {
		contentType = "application/octet-stream"
	}

	h := w.Header()
	h.Set("Content-Type", contentType)
	if slices.Contains(extension.Approved, model.CapabilityPreview) {
		h.Set("Content-Security-Policy", extensionPreviewCSP)
	} else {
		h.Set("Content-Security-Policy", extensionCSP)
	}
	// The frame is a foreign origin to its own files.
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Content-Length", strconv.Itoa(len(data)))

	_, _ = w.Write(data)
}

type interactionJSON struct {
	ID              string                  `json:"id"`
	TurnID          string                  `json:"turn_id"`
	CallID          string                  `json:"call_id"`
	Extension       string                  `json:"extension"`
	Tool            string                  `json:"tool"`
	RendererVersion string                  `json:"renderer_version"`
	Blocking        bool                    `json:"blocking"`
	Request         json.RawMessage         `json:"request"`
	Schema          json.RawMessage         `json:"schema,omitempty"`
	Response        json.RawMessage         `json:"response,omitempty"`
	Status          model.InteractionStatus `json:"status"`
	CreatedAt       string                  `json:"created_at"`
}

func raw(value json.RawMessage) json.RawMessage {
	if len(value) == 0 || string(value) == "null" {
		return nil
	}

	return value
}

func toInteractionJSON(i *model.Interaction) interactionJSON {
	return interactionJSON{
		ID: i.ID, TurnID: i.TurnID, CallID: i.CallID, Extension: i.Extension, Tool: i.Tool, RendererVersion: i.RendererVersion,
		Blocking: i.Blocking, Request: raw(i.Request), Schema: raw(i.Schema), Response: raw(i.Response), Status: i.Status,
		CreatedAt: i.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
}

// handleInteraction answers or cancels a request. The identifier of an
// interaction holds slashes, hence the trailing verb.
func (s *Server) handleInteraction(w http.ResponseWriter, r *http.Request) {
	rest := r.PathValue("interaction")
	id, verb := path.Dir(rest), path.Base(rest)

	var req struct {
		Holder   string          `json:"holder"`
		Response json.RawMessage `json:"response"`
	}
	if err := DecodeJSON(w, r, 1<<20, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	principal := PrincipalFrom(r.Context())

	var (
		outcome *interactionOutcome
		err     error
	)

	switch verb {
	case "answer":
		outcome, err = s.Conversations.AnswerInteraction(r.Context(), principal, r.PathValue("id"), id, req.Holder, req.Response)
	case "cancel":
		outcome, err = s.Conversations.CancelInteraction(r.Context(), principal, r.PathValue("id"), id, req.Holder)
	default:
		http.NotFound(w, r)

		return
	}

	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"interaction": toInteractionJSON(outcome.Interaction),
		"message":     toMessageJSON(outcome.Message),
		"turn":        toTurnJSON(outcome.Turn),
		"replayed":    outcome.Replayed,
	})
}

func (s *Server) handleCompactionRequest(w http.ResponseWriter, r *http.Request) {
	request, err := s.Conversations.Compaction(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), r.PathValue("turn"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, request)
}

func (s *Server) handleCompactionProposal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Extension string `json:"extension"`
		UpToSeq   int    `json:"up_to_seq"`
		Summary   string `json:"summary"`
	}
	if err := DecodeJSON(w, r, 1<<20, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	compaction, err := s.Conversations.ProposeCompaction(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), r.PathValue("turn"), req.Extension, req.UpToSeq, req.Summary)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusCreated, map[string]any{"strategy": compaction.Strategy, "up_to_seq": compaction.UpToSeq})
}

func (s *Server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	extensions, err := s.Extensions.List(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	states, banner, err := s.definitionStates(r, model.DefinitionExtension)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.ExtensionsData{Page: s.Page(r, "Extensions Web", "extensions"), Extensions: extensions, Winners: slotWinners(extensions), States: states, Definitions: banner}
	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.Extensions(data))
}

// slotWinners says, for each exclusive slot more than one approved
// extension asks for, which one fills it. The list comes highest priority
// first, so the first to claim a slot wins.
func slotWinners(extensions []model.Extension) []view.SlotWinner {
	type claim struct {
		winner string
		others []string
	}

	claims := map[string]*claim{}
	order := []string{}

	for _, extension := range extensions {
		if extension.Status != model.ExtensionApproved {
			continue
		}

		for _, panel := range extension.Manifest.Contributions.Panels {
			if !panel.Exclusive || panel.Slot == "" {
				continue
			}

			current, seen := claims[panel.Slot]
			if !seen {
				claims[panel.Slot] = &claim{winner: extension.ID}
				order = append(order, panel.Slot)

				continue
			}

			current.others = append(current.others, extension.ID)
		}
	}

	winners := make([]view.SlotWinner, 0, len(order))

	for _, slot := range order {
		if len(claims[slot].others) > 0 {
			winners = append(winners, view.SlotWinner{Slot: slot, Winner: claims[slot].winner, Others: claims[slot].others})
		}
	}

	return winners
}

func (s *Server) handleExtensionInstall(w http.ResponseWriter, r *http.Request) {
	const page = extensionsPage

	file, _, err := r.FormFile("package")
	if err != nil {
		flashRedirect(w, r, page, "danger", "Choisissez un paquet d'extension (.zip).")

		return
	}
	defer func() { _ = file.Close() }()

	archive, err := io.ReadAll(io.LimitReader(file, 16<<20))
	if err != nil {
		flashRedirect(w, r, page, "danger", "Le paquet n'a pas pu être lu.")

		return
	}

	// A package of the directory of definitions is replaced there.
	if manifest, err := s.Extensions.Check(archive); err == nil && s.fromDefinitions(w, r, model.DefinitionExtension, manifest.ID, page) {
		return
	}

	extension, err := s.Extensions.Install(r.Context(), archive)
	if err != nil {
		s.extensionError(w, r, err)

		return
	}

	s.audit(r, "extension.install", extension.ID+"@"+extension.Version, "ok")

	if extension.Status == model.ExtensionPending {
		flashRedirect(w, r, page, "ok", "Extension « "+extension.Manifest.Name+" » "+extension.Version+" installée. Elle attend votre approbation.")

		return
	}

	flashRedirect(w, r, page, "ok", "Extension « "+extension.Manifest.Name+" » mise à jour en "+extension.Version+". Elle ne demande aucune capacité nouvelle.")
}

func (s *Server) handleExtensionAction(w http.ResponseWriter, r *http.Request) {
	const page = extensionsPage

	id, action := r.PostFormValue("id"), r.PathValue("action")

	var (
		err  error
		done string
	)

	switch action {
	case "approve":
		err, done = s.Extensions.Approve(r.Context(), id), "Extension approuvée. Les rôles autorisés par les politiques peuvent l'utiliser."
	case "disable":
		err, done = s.Extensions.Disable(r.Context(), id), "Extension désactivée pour tous les rôles."
	case "delete":
		if s.fromDefinitions(w, r, model.DefinitionExtension, id, page) {
			return
		}

		err, done = s.Extensions.Delete(r.Context(), id), "Extension supprimée."
	case "priority":
		priority, convErr := strconv.Atoi(r.PostFormValue("priority"))
		if convErr != nil || priority < -1000 || priority > 1000 {
			flashRedirect(w, r, page, "danger", "La priorité est un nombre entre -1000 et 1000.")

			return
		}

		err, done = s.Extensions.SetPriority(r.Context(), id, priority), "Priorité enregistrée."
	default:
		http.NotFound(w, r)

		return
	}

	if err != nil {
		s.extensionError(w, r, err)

		return
	}

	s.audit(r, "extension."+action, id, "ok")
	flashRedirect(w, r, page, "ok", done)
}
