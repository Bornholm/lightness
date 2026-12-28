package http

import (
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	llmadapter "github.com/bornholm/lightness/internal/adapter/llm"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

// LLM catalog: a list of providers, and the one chosen in tabs.

const llmPage = "/admin/llm"

// llmURL is the page of a provider, on a tab.
func llmURL(providerID, tab string) string {
	values := url.Values{}
	if providerID != "" {
		values.Set("provider", providerID)
	}

	if tab != "" && tab != view.TabModels {
		values.Set("tab", tab)
	}

	if len(values) == 0 {
		return llmPage
	}

	return llmPage + "?" + values.Encode()
}

func (s *Server) handleLLM(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principal := PrincipalFrom(ctx)
	query := r.URL.Query()

	providers, err := s.LLMStore.ListProviders(ctx)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	models, err := s.LLMStore.ListModels(ctx)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.LLMData{
		Page:  s.Page(r, "Fournisseurs LLM", "llm"),
		Kinds: llmadapter.Kinds,
		// A typed key is sealed.
		CanSeal: s.canSeal(ctx),
		Tab:     view.LLMTab(query.Get("tab")),
		Filter:  query.Get("filter"),
		New:     query.Get("provider") == "new" || len(providers) == 0,
	}
	data.FlashKind, data.Flash = flash(r)

	for i := range providers {
		p := &providers[i]
		row := view.ProviderRow{Provider: *p}

		for _, m := range models {
			if m.ProviderID == p.ID && m.Enabled {
				row.Enabled++
			}
		}

		var failure error
		if s.LLM != nil {
			failure = s.LLM.Failure(principal, p)
		}

		var reauth *service.ReauthRequiredError

		switch err := failure; {
		case !p.Enabled:
			row.Status = "off"
		case err != nil && !errors.As(err, &reauth):
			row.Status, row.Note = "error", discoveryNote(err)
		default:
			row.Status = "ok"
		}

		data.Providers = append(data.Providers, row)
	}

	if data.New {
		data.Selected = &model.LLMProvider{Enabled: true, Kind: llmadapter.Kinds[0], AuthMode: model.AuthAPIKey}
		data.Tab = view.TabConnection
		render(w, r, http.StatusOK, view.LLM(data))

		return
	}

	// The provider asked for, else the first.
	chosen := slices.IndexFunc(providers, func(p model.LLMProvider) bool { return p.ID == query.Get("provider") })
	if chosen < 0 {
		chosen = 0
	}

	provider := &providers[chosen]
	data.Selected = provider
	data.SelectedRow = data.Providers[chosen]
	data.AllModels = newModelNames(providers, models).name(model.DiscoveredID(provider.ID, model.DiscoveredAll))

	for _, m := range models {
		if m.ProviderID == provider.ID {
			data.All = append(data.All, m)
		}
	}

	// What a discovering provider lists, as the administrator would get it
	// in a workspace. A provider that does not answer keeps the page up.
	if provider.DiscoverModels && provider.Enabled && s.LLM != nil {
		discovered, err := s.LLM.Discovered(ctx, principal, provider)

		var reauth *service.ReauthRequiredError

		switch {
		case errors.As(err, &reauth):
			data.DiscoveryNote = "Chaque utilisateur reçoit sa propre liste. Reliez votre compte à ce fournisseur pour voir la vôtre."
		case errors.Is(err, service.ErrDiscoveryPending):
			data.DiscoveryNote = "La liste est en cours de lecture. Rechargez la page dans un instant."
		case err != nil:
			slog.WarnContext(ctx, "could not list the models of a provider", "provider", provider.ID, "error", err.Error())
			data.DiscoveryNote = discoveryNote(err)
		case len(discovered) == 0:
			data.DiscoveryNote = "Le fournisseur ne liste aucun modèle de conversation."
		default:
			data.Discovered = discovered
		}
	} else if provider.DiscoverModels {
		data.DiscoveryNote = "Activez le fournisseur pour lire la liste de ses modèles."
	}

	// « Déclarer » fills the form to add a model with what the provider
	// says of it.
	if name := query.Get("declare"); name != "" {
		for _, m := range data.Discovered {
			if m.Name == name {
				declared := m
				data.Declare = &declared
			}
		}
	}

	render(w, r, http.StatusOK, view.LLM(data))
}

// handleProviderTest asks the provider for its models now.
func (s *Server) handleProviderTest(w http.ResponseWriter, r *http.Request) {
	provider, err := s.LLMStore.GetProvider(r.Context(), r.PostFormValue("id"))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	target := llmURL(provider.ID, r.PostFormValue("tab"))

	if !llmadapter.SupportsDiscovery(provider.Kind) {
		flashRedirect(w, r, target, "warn", "Ce type de fournisseur ne donne pas la liste de ses modèles : lightness ne sait pas tester sa connexion sans lancer une conversation.")

		return
	}

	listed, err := s.LLM.Probe(r.Context(), PrincipalFrom(r.Context()), provider)

	var reauth *service.ReauthRequiredError

	switch {
	case errors.As(err, &reauth):
		flashRedirect(w, r, target, "warn", "Ce fournisseur demande le jeton de chaque utilisateur. Reliez votre compte pour tester la connexion.")
	case err != nil:
		slog.WarnContext(r.Context(), "a provider failed its connection test", "provider", provider.ID, "error", err.Error())
		flashRedirect(w, r, target, "danger", "Échec de la connexion. "+discoveryNote(err))
	default:
		flashRedirect(w, r, target, "ok", "Connexion réussie : le fournisseur liste "+strconv.Itoa(len(listed))+" modèle(s).")
	}
}

// discoveryNote says why a provider gave no list of its models.
func discoveryNote(err error) string {
	if cause := sealCause(err); cause != "" {
		return "La clé n'a pas pu être lue : " + cause
	}

	if errors.Is(err, port.ErrDiscoveryRefused) {
		return "Le fournisseur a refusé la clé. Vérifiez-la, ainsi que ses droits."
	}

	return "Le fournisseur n'a pas donné la liste de ses modèles. Vérifiez son URL de base et sa clé."
}

func absoluteURL(value string) bool {
	parsed, err := url.Parse(value)

	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != ""
}

// handleProviderSave saves a provider. A tab posts its own fields only,
// named by section; a form without section carries them all.
func (s *Server) handleProviderSave(w http.ResponseWriter, r *http.Request) {
	provider := &model.LLMProvider{CreatedAt: time.Now()}
	section := r.PostFormValue("section")

	if id := r.PostFormValue("id"); id != "" {
		existing, err := s.LLMStore.GetProvider(r.Context(), id)
		if err != nil {
			s.pageError(w, r, err)

			return
		}
		provider = existing
	} else {
		section = ""
	}

	if section == "" || section == view.TabConnection {
		var clientSecret string

		provider.Name = strings.TrimSpace(r.PostFormValue("name"))
		provider.Kind = r.PostFormValue("kind")
		provider.BaseURL = strings.TrimRight(strings.TrimSpace(r.PostFormValue("base_url")), "/")
		provider.AuthMode = model.AuthMode(r.PostFormValue("auth_mode"))

		key, problem := s.secretRef(r, "secret", "secret_ref", "Clé d'API", provider.SecretRef)
		if problem == "" {
			clientSecret, problem = s.secretRef(r, "oauth_client_secret", "oauth_client_secret_ref", "Secret client", provider.OAuth.ClientSecretRef)
		}
		if problem != "" {
			flashRedirect(w, r, providerForm(provider, section), "danger", problem)

			return
		}

		provider.SecretRef = key
		provider.Enabled = r.PostFormValue("enabled") == "true"
		provider.OAuth = model.OAuthClient{
			Issuer:          strings.TrimSpace(r.PostFormValue("oauth_issuer")),
			AuthURL:         strings.TrimSpace(r.PostFormValue("oauth_auth_url")),
			TokenURL:        strings.TrimSpace(r.PostFormValue("oauth_token_url")),
			ClientID:        strings.TrimSpace(r.PostFormValue("oauth_client_id")),
			ClientSecretRef: clientSecret,
			Audience:        strings.TrimSpace(r.PostFormValue("oauth_audience")),
			Scopes:          strings.Fields(r.PostFormValue("oauth_scopes")),
		}
	}

	if section == "" || section == view.TabDiscovery {
		provider.DiscoverModels = r.PostFormValue("discover_models") == "true"
		provider.DefaultContextWindow = int(formInt(r, "default_context_window"))
		provider.DefaultMaxOutputTokens = int(formInt(r, "default_max_output_tokens"))
		provider.DiscoveredVision = r.PostFormValue("discovered_vision") == "true"
	}

	if section == "" || section == view.TabAdvanced {
		provider.SessionHeader = strings.TrimSpace(r.PostFormValue("session_header"))
	}

	provider.UpdatedAt = time.Now()

	if problem := providerProblem(provider); problem != "" {
		flashRedirect(w, r, providerForm(provider, section), "danger", problem)

		return
	}

	// One mode at a time: a provider in user-token mode must not keep an
	// instance key around that could look like a fallback.
	if provider.AuthMode == model.AuthUserToken {
		provider.SecretRef = ""
	} else {
		provider.OAuth = model.OAuthClient{}
	}

	if !provider.DiscoverModels {
		provider.DefaultContextWindow, provider.DefaultMaxOutputTokens = 0, 0
	}

	if err := s.LLMStore.SaveProvider(r.Context(), provider); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "llm.provider.save", provider.ID, "ok")
	flashRedirect(w, r, llmURL(provider.ID, section), "ok", "Fournisseur enregistré.")
}

// providerForm is the page of the form a refusal goes back to.
func providerForm(provider *model.LLMProvider, section string) string {
	if provider.ID == "" {
		return llmURL("new", "")
	}

	return llmURL(provider.ID, section)
}

// providerProblem says what keeps a provider from being saved, or "".
func providerProblem(provider *model.LLMProvider) string {
	switch {
	case provider.Name == "":
		return "Le fournisseur n'a pas de nom."
	case !slices.Contains(llmadapter.Kinds, provider.Kind):
		return "Type de fournisseur inconnu."
	case !absoluteURL(provider.BaseURL):
		return "L'URL de base doit être absolue."
	case provider.AuthMode == model.AuthAPIKey && provider.SecretRef == "":
		return "Saisissez la clé d'API, ou donnez sa référence."
	case provider.AuthMode == model.AuthUserToken && !llmadapter.SupportsUserToken(provider.Kind):
		return "Ce type de fournisseur ne s'authentifie pas par jeton Bearer : le mode jeton utilisateur ne s'applique pas."
	case provider.AuthMode == model.AuthUserToken && provider.OAuth.ClientID == "":
		return "Le mode jeton utilisateur demande un client OAuth2."
	case provider.AuthMode == model.AuthUserToken && provider.OAuth.Issuer == "" && (!absoluteURL(provider.OAuth.AuthURL) || !absoluteURL(provider.OAuth.TokenURL)):
		return "Indiquez l'émetteur, ou les deux URL d'autorisation et de jeton."
	case provider.AuthMode != model.AuthAPIKey && provider.AuthMode != model.AuthUserToken:
		return "Mode d'authentification inconnu."
	case provider.SessionHeader != "" && !model.ValidSessionHeader(provider.SessionHeader):
		return "L'en-tête de session doit être un nom d'en-tête HTTP, autre que ceux de l'authentification."
	case provider.DiscoverModels && !llmadapter.SupportsDiscovery(provider.Kind):
		return "Ce type de fournisseur ne liste pas ses modèles comme OpenAI : la découverte ne s'applique pas."
	case provider.DiscoverModels && (provider.DefaultContextWindow <= 0 || provider.DefaultMaxOutputTokens <= 0 || provider.DefaultMaxOutputTokens >= provider.DefaultContextWindow):
		return "La découverte demande une fenêtre de contexte par défaut et une sortie maximale par défaut plus petite que la fenêtre."
	default:
		return ""
	}
}

func (s *Server) handleProviderDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("id")

	if err := s.LLMStore.DeleteProvider(r.Context(), id); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "llm.provider.delete", id, "ok")
	flashRedirect(w, r, llmPage, "ok", "Fournisseur supprimé avec ses modèles.")
}

func (s *Server) handleModelCreate(w http.ResponseWriter, r *http.Request) {
	provider, err := s.LLMStore.GetProvider(r.Context(), r.PostFormValue("provider_id"))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	back := llmURL(provider.ID, "")

	m := &model.LLMModel{
		ProviderID:      provider.ID,
		Name:            strings.TrimSpace(r.PostFormValue("name")),
		Label:           strings.TrimSpace(r.PostFormValue("label")),
		ContextWindow:   int(formInt(r, "context_window")),
		MaxOutputTokens: int(formInt(r, "max_output_tokens")),
		Vision:          r.PostFormValue("vision") == "true",
		Enabled:         true,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}

	if m.Name == "" || m.ContextWindow <= 0 || m.MaxOutputTokens <= 0 || m.MaxOutputTokens >= m.ContextWindow {
		flashRedirect(w, r, back, "danger", "Le modèle doit avoir un nom, une fenêtre de contexte et une sortie maximale plus petite que la fenêtre.")

		return
	}

	if m.Label == "" {
		m.Label = m.Name
	}

	if err := s.LLMStore.SaveModel(r.Context(), m); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "llm.model.save", m.ID, "ok")
	flashRedirect(w, r, back, "ok", "Modèle ajouté. Autorisez-le dans la politique d'un rôle pour qu'il apparaisse.")
}

// changeModel applies a change to a model and comes back to its provider.
func (s *Server) changeModel(w http.ResponseWriter, r *http.Request, action string, change func(m *model.LLMModel)) {
	m, err := s.LLMStore.GetModel(r.Context(), r.PostFormValue("id"))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	change(m)
	m.UpdatedAt = time.Now()

	if err := s.LLMStore.SaveModel(r.Context(), m); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, action, m.ID, "ok")

	back := llmURL(m.ProviderID, "")
	if filter := r.PostFormValue("filter"); filter != "" {
		back += "&filter=" + url.QueryEscape(filter)
	}

	flashRedirect(w, r, back, "ok", "Modèle « "+m.Label+" » mis à jour.")
}

func (s *Server) handleModelToggle(w http.ResponseWriter, r *http.Request) {
	s.changeModel(w, r, "llm.model.toggle", func(m *model.LLMModel) { m.Enabled = !m.Enabled })
}

func (s *Server) handleModelVision(w http.ResponseWriter, r *http.Request) {
	s.changeModel(w, r, "llm.model.vision", func(m *model.LLMModel) { m.Vision = !m.Vision })
}

func (s *Server) handleModelDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("id")

	m, err := s.LLMStore.GetModel(r.Context(), id)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	if err := s.LLMStore.DeleteModel(r.Context(), id); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "llm.model.delete", id, "ok")
	flashRedirect(w, r, llmURL(m.ProviderID, ""), "ok", "Modèle supprimé. Les conversations qui l'utilisaient restent consultables.")
}
