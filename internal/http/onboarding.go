package http

import (
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
)

// exampleName is the name of the workspace made from the example template.
const exampleName = "Mon premier workspace"

func (s *Server) mountOnboarding() {
	s.mux.Handle("POST /onboarding/hide", s.Authenticated(s.handleOnboardingHide))
	s.mux.Handle("POST /onboarding/recall", s.Authenticated(s.handleOnboardingRecall))
	s.mux.Handle("POST /onboarding/example", s.Authenticated(s.handleOnboardingExample))
	s.mux.Handle("POST /api/onboarding/steps", s.Authenticated(s.handleOnboardingStep))
	s.mux.Handle("POST /admin/templates/example", s.Admin(s.handleTemplateExample))
}

// firstSteps builds the list « Premiers pas » of the home page. It is nil
// when there is nothing to show: the user hid it, did everything, or has no
// way to get a workspace, which the page says already.
func (s *Server) firstSteps(r *http.Request, home *view.HomeData) (*view.FirstSteps, error) {
	noStorage := len(home.Storages) == 0
	if noStorage && !home.PersonalAllowed && len(home.Workspaces) == 0 {
		return nil, nil
	}

	did, err := s.Onboarding.Steps(r.Context(), PrincipalFrom(r.Context()).User.ID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if _, hidden := did[model.OnboardingHidden]; hidden {
		return nil, nil
	}

	steps := &view.FirstSteps{}
	add := func(step view.FirstStep) {
		if step.Done {
			steps.Done++
		}

		steps.Steps = append(steps.Steps, step)
	}

	if noStorage && home.PersonalAllowed {
		add(view.FirstStep{
			Label: "Ajouter un emplacement de stockage", Done: len(home.MyStorages) > 0,
			Hint:   "Vos workspaces y rangent leurs fichiers. Votre rôle n'en propose aucun, ajoutez donc le vôtre.",
			Action: "Ajouter un emplacement", URL: "/storages",
		})
	}

	if provider, needed, linked := accountNeeded(home.Models); needed {
		add(view.FirstStep{
			Label: "Relier votre compte", Done: linked,
			Hint:   "Les modèles auxquels vous avez droit passent par votre compte chez « " + provider.ProviderName + " ».",
			Action: "Relier mon compte", URL: "/llm/" + provider.ProviderID + "/link?next=/",
		})
	}

	_, created := did[model.OnboardingWorkspace]

	// The next steps happen in a workspace: the last one used.
	workspace, open := "", ""
	if latest := latestWorkspace(home.Workspaces); latest != nil {
		workspace, open = "/w/"+latest.ID, "Ouvrir « "+latest.Name+" »"
	}

	create := view.FirstStep{
		Label: "Créer un workspace", Done: created,
		Hint: "Un workspace réunit une conversation avec l'agent, des fichiers et un terminal.",
	}

	if !noStorage || len(home.MyStorages) > 0 {
		create.Action, create.URL = "Remplir le formulaire", "#nouveau-workspace"

		if !created {
			if steps.Example, err = s.exampleOffered(r, home.Templates); err != nil {
				return nil, err
			}
		}
	}

	add(create)

	pick := view.FirstStep{
		Label: "Choisir un modèle", Hint: "Le choix se fait sous le champ de message, et vous pouvez en changer entre deux messages.",
		Action: open, URL: workspace,
	}
	if _, pick.Done = did[model.OnboardingModel]; !pick.Done && len(home.Models) == 0 {
		pick.Hint = "Votre rôle n'a accès à aucun modèle. Demandez-en un à un administrateur."
		pick.Action, pick.URL = "", ""
	}

	add(pick)

	ask := view.FirstStep{
		Label: "Poser une première question", Hint: "Demandez par exemple à l'agent d'écrire un fichier, ou d'en résumer un.",
		Action: open, URL: workspace,
	}
	_, ask.Done = did[model.OnboardingMessage]
	add(ask)

	read := view.FirstStep{
		Label: "Ouvrir un fichier", Hint: "Cliquez sur un nom dans la liste des fichiers du workspace. Le fichier s'ouvre pour le lire ou le modifier.",
		Action: open, URL: workspace,
	}
	_, read.Done = did[model.OnboardingFile]
	add(read)

	if _, recalled := did[model.OnboardingRecalled]; steps.Done == len(steps.Steps) && !recalled {
		return nil, nil
	}

	// Only the first step left says what to do.
	for i := range steps.Steps {
		if !steps.Steps[i].Done {
			steps.Steps[i].Current = true

			break
		}
	}

	return steps, nil
}

// accountNeeded tells whether every model asks for an account of the user,
// which one to link first, and whether one is linked already.
func accountNeeded(models []model.CatalogEntry) (provider model.CatalogEntry, needed, linked bool) {
	if len(models) == 0 {
		return model.CatalogEntry{}, false, false
	}

	for _, m := range models {
		if m.AuthMode != model.AuthUserToken {
			return model.CatalogEntry{}, false, false
		}

		linked = linked || m.Linked
	}

	return models[0], true, linked
}

func latestWorkspace(workspaces []model.Workspace) *model.Workspace {
	if len(workspaces) == 0 {
		return nil
	}

	latest := slices.MaxFunc(workspaces, func(a, b model.Workspace) int { return a.UpdatedAt.Compare(b.UpdatedAt) })

	return &latest
}

// exampleTemplate returns the example of the administrator, or nil when
// there is none the principal may use now.
func (s *Server) exampleTemplate(r *http.Request, allowed []model.WorkspaceTemplate) (*model.WorkspaceTemplate, error) {
	key, err := s.Onboarding.ExampleTemplate(r.Context())
	if err != nil || key == "" {
		return nil, errors.WithStack(err)
	}

	i := slices.IndexFunc(allowed, func(t model.WorkspaceTemplate) bool { return t.Key == key })
	if i < 0 {
		return nil, nil
	}

	return &allowed[i], nil
}

// exampleOffered tells whether creating the example would work for the
// principal, who has a storage.
func (s *Server) exampleOffered(r *http.Request, allowed []model.WorkspaceTemplate) (bool, error) {
	template, err := s.exampleTemplate(r, allowed)
	if err != nil || template == nil {
		return false, err
	}

	var missing *service.DependencyError

	_, err = s.Workspaces.CheckTemplate(r.Context(), PrincipalFrom(r.Context()), template)
	if errors.As(err, &missing) {
		return false, nil
	}

	return err == nil, errors.WithStack(err)
}

// handleOnboardingExample creates the example workspace with everything
// chosen for the user: its name, its storage and its model.
func (s *Server) handleOnboardingExample(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	templates, err := s.allowedTemplates(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	template, err := s.exampleTemplate(r, templates)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	if template == nil {
		flashRedirect(w, r, "/", "danger", "Aucun workspace d'exemple n'est proposé. Créez le vôtre avec le formulaire.")

		return
	}

	storages, err := s.allowedStorages(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	personal, err := s.usablePersonalStorages(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	if storages = append(storages, personal...); len(storages) == 0 {
		flashRedirect(w, r, "/", "danger", "Aucun emplacement de stockage n'est disponible.")

		return
	}

	workspaces, err := s.Workspaces.List(r.Context(), principal)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	models, err := s.LLM.Catalog(r.Context(), principal, service.Restriction(&model.Workspace{Restriction: template.Spec.Restrictions}))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	s.createAndOpen(w, r, service.CreateRequest{
		Name: freeName(workspaces, exampleName), StorageID: storages[0].ID, TemplateKey: template.Key,
		ModelID: exampleModel(models, template.Spec.DefaultModel),
	})
}

// freeName numbers a name another workspace of the user already has.
func freeName(workspaces []model.Workspace, name string) string {
	taken := func(candidate string) bool {
		return slices.ContainsFunc(workspaces, func(w model.Workspace) bool { return w.Name == candidate })
	}

	candidate := name
	for n := 2; taken(candidate); n++ {
		candidate = name + " " + strconv.Itoa(n)
	}

	return candidate
}

// exampleModel picks a model that answers right away: the one of the
// template, else the first that needs no account of the user, else the first
// whose account is linked. "" leaves the choice to the user.
func exampleModel(models []model.CatalogEntry, preferred string) string {
	own := ""

	for _, m := range models {
		if m.ModelID == preferred && m.Linked {
			return preferred
		}
	}

	for _, m := range models {
		if m.AuthMode != model.AuthUserToken {
			return m.ModelID
		}

		// The entry that asks to link an account is not a model.
		if own == "" && m.Linked && m.ModelID != model.DiscoveredID(m.ProviderID, model.DiscoveredLink) {
			own = m.ModelID
		}
	}

	return own
}

func (s *Server) handleOnboardingHide(w http.ResponseWriter, r *http.Request) {
	if err := s.Onboarding.Hide(r.Context(), PrincipalFrom(r.Context()).User.ID); err != nil {
		s.pageError(w, r, err)

		return
	}

	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleOnboardingRecall(w http.ResponseWriter, r *http.Request) {
	if err := s.Onboarding.Recall(r.Context(), PrincipalFrom(r.Context()).User.ID); err != nil {
		s.pageError(w, r, err)

		return
	}

	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// handleOnboardingStep records a step only the browser sees.
func (s *Server) handleOnboardingStep(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Step model.OnboardingStep `json:"step"`
	}
	if err := DecodeJSON(w, r, 1<<10, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	if err := s.Onboarding.Report(r.Context(), PrincipalFrom(r.Context()).User.ID, req.Step); err != nil {
		s.WriteError(w, r, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// onboardingPending lists, for the workspace application, the steps it has to
// report. Without an answer of the store it reports none: a tour that comes
// back at each page would be worse than no tour.
func (s *Server) onboardingPending(r *http.Request) string {
	did, err := s.Onboarding.Steps(r.Context(), PrincipalFrom(r.Context()).User.ID)
	if err != nil {
		slog.WarnContext(r.Context(), "could not read the first steps", slog.Any("error", err))

		return ""
	}

	return pendingSteps(did)
}

func pendingSteps(did map[model.OnboardingStep]time.Time) string {
	var pending []string

	for _, step := range []model.OnboardingStep{model.OnboardingTour, model.OnboardingFile} {
		if _, done := did[step]; !done {
			pending = append(pending, string(step))
		}
	}

	return strings.Join(pending, " ")
}

// starters are the first messages the template of a workspace suggests. They
// go with an empty conversation only.
func (s *Server) starters(r *http.Request, session *service.SessionView) []string {
	none := []string{}

	if session.Workspace.TemplateKey == "" || len(session.Messages) > 0 {
		return none
	}

	template, err := s.WorkspaceStore.GetTemplate(r.Context(), session.Workspace.TemplateKey, session.Workspace.TemplateVersion)
	if err != nil {
		// A template that was removed leaves its workspaces as they are.
		if !errors.Is(err, port.ErrNotFound) {
			slog.WarnContext(r.Context(), "could not read the template of a workspace", slog.Any("error", err))
		}

		return none
	}

	return append(none, template.Spec.Starters...)
}

// handleTemplateExample chooses the template of the example workspace, or
// none when the key is empty.
func (s *Server) handleTemplateExample(w http.ResponseWriter, r *http.Request) {
	const page = "/admin/templates"

	key := r.PostFormValue("key")
	message := "Plus aucun modèle ne sert d'exemple."

	if key != "" {
		template, err := s.WorkspaceStore.PublishedTemplate(r.Context(), key)
		if errors.Is(err, port.ErrNotFound) {
			flashRedirect(w, r, page, "danger", "Ce modèle n'existe pas.")

			return
		}

		if err != nil {
			s.pageError(w, r, err)

			return
		}

		message = "« " + template.Name + " » sert maintenant d'exemple aux nouveaux utilisateurs."
	}

	if err := s.Onboarding.SetExampleTemplate(r.Context(), key); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "template.example", key, "ok")
	flashRedirect(w, r, page, "ok", message)
}
