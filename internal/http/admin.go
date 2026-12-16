package http

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
	llmadapter "github.com/bornholm/lightness/internal/adapter/llm"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

var roleNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func render(w http.ResponseWriter, r *http.Request, status int, component templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = component.Render(r.Context(), w)
}

// Render writes a page. Later phases use it for their own views.
func Render(w http.ResponseWriter, r *http.Request, status int, component templ.Component) {
	render(w, r, status, component)
}

// Page builds the frame data of a signed-in page.
func (s *Server) Page(r *http.Request, title, active string) view.Page {
	principal := PrincipalFrom(r.Context())

	return view.Page{
		Title:     title,
		UserName:  principal.User.DisplayName,
		Role:      principal.Role,
		Admin:     principal.IsAdmin(),
		CSRFToken: principal.CSRFToken,
		Active:    active,
	}
}

func (s *Server) mountAdmin() {
	s.mux.Handle("GET /admin", s.Admin(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/affiliations", http.StatusSeeOther)
	}))

	s.mux.Handle("GET /admin/affiliations", s.Admin(s.handleAffiliations))
	s.mux.Handle("POST /admin/affiliations", s.Admin(s.handleAffiliationsPost))

	s.mux.Handle("GET /admin/policies", s.Admin(s.handlePolicyIndex))
	s.mux.Handle("POST /admin/roles", s.Admin(s.handleRoleCreate))
	s.mux.Handle("POST /admin/roles/delete", s.Admin(s.handleRoleDelete))
	s.mux.Handle("GET /admin/policies/instance", s.Admin(s.handlePolicy))
	s.mux.Handle("POST /admin/policies/instance", s.Admin(s.handlePolicyPost))
	s.mux.Handle("GET /admin/policies/role/{role}", s.Admin(s.handlePolicy))
	s.mux.Handle("POST /admin/policies/role/{role}", s.Admin(s.handlePolicyPost))

	s.mux.Handle("GET /admin/llm", s.Admin(s.handleLLM))
	s.mux.Handle("POST /admin/llm/providers", s.Admin(s.handleProviderSave))
	s.mux.Handle("POST /admin/llm/providers/delete", s.Admin(s.handleProviderDelete))
	s.mux.Handle("POST /admin/llm/models", s.Admin(s.handleModelCreate))
	s.mux.Handle("POST /admin/llm/models/toggle", s.Admin(s.handleModelToggle))
	s.mux.Handle("POST /admin/llm/models/vision", s.Admin(s.handleModelVision))
	s.mux.Handle("POST /admin/llm/models/delete", s.Admin(s.handleModelDelete))

	s.mux.Handle("GET /admin/audit", s.Admin(s.handleAudit))
}

// pageError answers a failed page request.
func (s *Server) pageError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, port.ErrNotFound) {
		http.NotFound(w, r)

		return
	}

	panic(fmt.Sprintf("%+v", err))
}

// flashRedirect redirects with a message shown once on the target page.
func flashRedirect(w http.ResponseWriter, r *http.Request, target, kind, message string) {
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}

	http.Redirect(w, r, target+sep+"flash="+url.QueryEscape(message)+"&kind="+url.QueryEscape(kind), http.StatusSeeOther)
}

func flash(r *http.Request) (kind, message string) {
	kind = r.URL.Query().Get("kind")
	if kind != "ok" && kind != "danger" && kind != "warn" {
		kind = "ok"
	}

	return kind, r.URL.Query().Get("flash")
}

func (s *Server) audit(r *http.Request, action, target, status string) {
	principal := PrincipalFrom(r.Context())

	_ = s.Audit.AppendAudit(r.Context(), &model.AuditEntry{
		Actor:     principal.User.ID,
		Action:    action,
		Target:    target,
		Decision:  "allowed",
		Status:    status,
		StartedAt: time.Now(),
	})
}

func (s *Server) roleNames(r *http.Request) ([]string, error) {
	roles, err := s.Policies.ListRoles(r.Context())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	names := []string{model.RoleAdmin}
	for _, role := range roles {
		if role.Name != model.RoleAdmin {
			names = append(names, role.Name)
		}
	}

	return names, nil
}

// Affiliations

func (s *Server) affiliationsData(r *http.Request) (view.AffiliationsData, error) {
	data := view.AffiliationsData{Page: s.Page(r, "Affiliations", "affiliations")}
	data.FlashKind, data.Flash = flash(r)

	roles, err := s.roleNames(r)
	if err != nil {
		return data, errors.WithStack(err)
	}
	data.Roles = roles

	published, err := s.Policies.PublishedAffiliation(r.Context())
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return data, errors.WithStack(err)
	}
	if err == nil {
		data.PublishedVersion = published.Version
		data.Rules = published.Rules
	}

	draft, err := s.Policies.DraftAffiliation(r.Context())
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return data, errors.WithStack(err)
	}
	if err == nil {
		data.HasDraft = true
		data.DraftVersion = draft.Version
		data.Rules = draft.Rules
	}

	return data, nil
}

func (s *Server) handleAffiliations(w http.ResponseWriter, r *http.Request) {
	data, err := s.affiliationsData(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	render(w, r, http.StatusOK, view.Affiliations(data))
}

func rulesFromForm(r *http.Request) []model.AffiliationRule {
	kinds, values, enabled, roles := r.PostForm["kind"], r.PostForm["value"], r.PostForm["enabled"], r.PostForm["role"]

	rules := make([]model.AffiliationRule, 0, len(values))
	for i := range values {
		if i >= len(kinds) || i >= len(enabled) || i >= len(roles) {
			break
		}

		rule := model.AffiliationRule{
			Kind:    model.SelectorDomain,
			Value:   strings.ToLower(strings.TrimSpace(values[i])),
			Enabled: enabled[i] == "true",
			Role:    roles[i],
		}
		if kinds[i] == string(model.SelectorEmail) {
			rule.Kind = model.SelectorEmail
		}
		if !rule.Enabled {
			rule.Role = ""
		}

		rules = append(rules, rule)
	}

	return rules
}

func validateRules(rules []model.AffiliationRule, roles []string) string {
	for i, rule := range rules {
		n := i + 1

		switch {
		case rule.Value == "":
			return fmt.Sprintf("La règle %d n'a pas de sélecteur.", n)
		case rule.Kind == model.SelectorEmail && strings.Count(rule.Value, "@") != 1:
			return fmt.Sprintf("La règle %d n'est pas une adresse email.", n)
		case rule.Kind == model.SelectorDomain && strings.ContainsAny(rule.Value, "@ /"):
			return fmt.Sprintf("La règle %d n'est pas un domaine.", n)
		case rule.Enabled && rule.Role == "":
			return fmt.Sprintf("La règle %d active l'accès sans donner de rôle.", n)
		case rule.Enabled && !slices.Contains(roles, rule.Role):
			return fmt.Sprintf("La règle %d désigne un rôle inconnu.", n)
		}
	}

	return ""
}

func (s *Server) handleAffiliationsPost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)

		return
	}

	rules := rulesFromForm(r)
	action, arg, _ := strings.Cut(r.PostFormValue("action"), ":")
	index, _ := strconv.Atoi(arg)

	switch action {
	case "add":
		rules = append(rules, model.AffiliationRule{Kind: model.SelectorDomain, Enabled: true})
	case "remove":
		if index >= 0 && index < len(rules) {
			rules = slices.Delete(rules, index, index+1)
		}
	case "up":
		if index > 0 && index < len(rules) {
			rules[index-1], rules[index] = rules[index], rules[index-1]
		}
	case "down":
		if index >= 0 && index < len(rules)-1 {
			rules[index+1], rules[index] = rules[index], rules[index+1]
		}
	}

	roles, err := s.roleNames(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	// Structural edits and simulation work on the form as typed: an
	// unfinished rule must not block moving another one.
	if action == "simulate" || action == "add" {
		data, err := s.affiliationsData(r)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		data.Rules = rules
		data.Flash = ""

		if action == "simulate" {
			data.Simulation = simulate(rules, r.PostFormValue("sim_email"))
		}

		render(w, r, http.StatusOK, view.Affiliations(data))

		return
	}

	if action == "publish" || action == "save" {
		if message := validateRules(rules, roles); message != "" {
			data, err := s.affiliationsData(r)
			if err != nil {
				s.pageError(w, r, err)

				return
			}

			data.Rules, data.FlashKind, data.Flash = rules, "danger", message
			render(w, r, http.StatusUnprocessableEntity, view.Affiliations(data))

			return
		}
	}

	if _, err := s.Policies.SaveAffiliationDraft(r.Context(), rules, time.Now()); err != nil {
		s.pageError(w, r, err)

		return
	}

	if action != "publish" {
		flashRedirect(w, r, "/admin/affiliations", "ok", "Brouillon enregistré. Il ne s'applique pas tant qu'il n'est pas publié.")

		return
	}

	published, err := s.Policies.PublishAffiliationDraft(r.Context(), PrincipalFrom(r.Context()).User.ID, time.Now())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "affiliation.publish", fmt.Sprintf("v%d", published.Version), "ok")
	flashRedirect(w, r, "/admin/affiliations", "ok", fmt.Sprintf("Version %d publiée. Elle s'applique aux sessions déjà ouvertes.", published.Version))
}

func simulate(rules []model.AffiliationRule, email string) *view.Simulation {
	result := service.EvaluateAffiliation(rules, email, true)
	sim := &view.Simulation{Email: email, Allowed: result.Allowed}

	switch result.Reason {
	case model.ReasonRuleEnabled:
		sim.Message = fmt.Sprintf("Accès accordé par la règle %d, avec le rôle %s.", result.RuleIndex, result.Role)
	case model.ReasonRuleDisabled:
		sim.Message = fmt.Sprintf("Accès refusé par la règle %d.", result.RuleIndex)

		// Say what a later rule would have done: it is the usual surprise.
		if later := service.EvaluateAffiliation(rules[result.RuleIndex:], email, true); later.Allowed {
			sim.Message += fmt.Sprintf(" La règle %d aurait accordé le rôle %s, mais elle arrive après.",
				result.RuleIndex+later.RuleIndex, later.Role)
		}
	default:
		sim.Message = "Accès refusé : aucune règle ne correspond à cette adresse."
	}

	return sim
}

// Roles and policies

func (s *Server) handlePolicyIndex(w http.ResponseWriter, r *http.Request) {
	roles, err := s.Policies.ListRoles(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	if !slices.ContainsFunc(roles, func(role model.Role) bool { return role.Name == model.RoleAdmin }) {
		roles = append([]model.Role{{Name: model.RoleAdmin, Description: "Rôle intégré : accès à l'administration."}}, roles...)
	}

	data := view.PolicyIndexData{Page: s.Page(r, "Rôles et politiques", "policies"), Roles: roles}
	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.PolicyIndex(data))
}

func (s *Server) handleRoleCreate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !roleNamePattern.MatchString(name) {
		flashRedirect(w, r, "/admin/policies", "danger", "Identifiant de rôle invalide.")

		return
	}

	role := &model.Role{Name: name, Description: strings.TrimSpace(r.PostFormValue("description")), CreatedAt: time.Now()}
	if err := s.Policies.SaveRole(r.Context(), role); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "role.save", name, "ok")
	flashRedirect(w, r, "/admin/policies", "ok", "Rôle enregistré. Sans politique publiée, il n'autorise rien.")
}

func (s *Server) handleRoleDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PostFormValue("name")
	if name == model.RoleAdmin {
		flashRedirect(w, r, "/admin/policies", "danger", "Le rôle admin est intégré.")

		return
	}

	if err := s.Policies.DeleteRole(r.Context(), name); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "role.delete", name, "ok")
	flashRedirect(w, r, "/admin/policies", "ok", "Rôle supprimé. Les règles d'affiliation qui le désignent n'accordent plus rien d'utile : corrigez-les.")
}

// PolicyKindSpec describes one family of resources in the policy form.
type PolicyKindSpec struct {
	Key   string
	Label string
	Hint  string
	Get   func(doc *model.PolicyDocument) *model.ListRule
	// Known returns the existing resources of the family, when the server
	// can enumerate them.
	Known func(r *http.Request) ([]view.KnownResource, error)
	// Open tells the family holds identifiers besides the known ones.
	Open bool
}

func (s *Server) policyKinds() []PolicyKindSpec {
	return []PolicyKindSpec{
		{
			Key: "models", Label: "Modèles LLM", Hint: "Modèles que l'utilisateur peut sélectionner. Pour un fournisseur qui liste ses modèles, cochez-les tous d'un coup ou un par un.",
			Get: func(d *model.PolicyDocument) *model.ListRule { return &d.Models },
			Known: func(r *http.Request) ([]view.KnownResource, error) {
				models, err := s.LLMStore.ListModels(r.Context())
				if err != nil {
					return nil, errors.WithStack(err)
				}

				known := make([]view.KnownResource, 0, len(models))
				for _, m := range models {
					label := m.Label
					if label == "" {
						label = m.Name
					}
					known = append(known, view.KnownResource{ID: m.ID, Label: label})
				}

				providers, err := s.LLMStore.ListProviders(r.Context())
				if err != nil {
					return nil, errors.WithStack(err)
				}

				// A provider that discovers its models is granted as a
				// whole, or model by model from the list it gives the
				// administrator now. With a user token that list is the
				// administrator's own: another user may get other models.
				for i := range providers {
					p := &providers[i]
					if !p.DiscoverModels {
						continue
					}

					known = append(known, view.KnownResource{
						ID:    model.DiscoveredID(p.ID, model.DiscoveredAll),
						Label: "Tous les modèles découverts de " + p.Name,
					})

					if !p.Enabled || s.LLM == nil {
						continue
					}

					// A list that does not come leaves the whole
					// provider to tick, and the names already chosen.
					discovered, err := s.LLM.Discovered(r.Context(), PrincipalFrom(r.Context()), p)
					if err != nil {
						continue
					}

					for _, m := range discovered {
						known = append(known, view.KnownResource{ID: m.ID, Label: m.Label + " · " + p.Name})
					}
				}

				return known, nil
			},
		},
		{
			Key: "storages", Label: "Emplacements de stockage", Hint: "Emplacements où créer un workspace. « Tout » ne couvre pas les emplacements personnels.",
			Get:   func(d *model.PolicyDocument) *model.ListRule { return &d.Storages },
			Known: s.knownStorages,
		},
		{
			Key: "templates", Label: "Modèles de workspace", Hint: "Modèles utilisables à la création.",
			Get:   func(d *model.PolicyDocument) *model.ListRule { return &d.Templates },
			Known: s.knownTemplates,
		},
		{
			Key: "collections", Label: "Collections", Hint: "Collections de fichiers que les extensions peuvent lire.",
			Get:   func(d *model.PolicyDocument) *model.ListRule { return &d.Collections },
			Known: s.knownCollections,
		},
		{
			Key: "knowledge", Label: "Bases de connaissances", Hint: "Bases où l'agent peut chercher. « Tout » ne couvre pas les bases personnelles.",
			Get:   func(d *model.PolicyDocument) *model.ListRule { return &d.Knowledge },
			Known: s.knownKnowledge,
		},
		{
			Key: "tools", Label: "Outils du noyau", Hint: "shell_exec, read_file, write_file, list_dir, load_skill. Les outils d'une extension suivent la famille « Extensions ».",
			Get: func(d *model.PolicyDocument) *model.ListRule { return &d.Tools },
		},
		{
			Key: "shell_commands", Label: "Commandes shell", Hint: "Commandes admises dans le shell, pour l'agent comme pour le terminal. « * » ne couvre pas l'exécution des modules WebAssembly du workspace.",
			Get:   func(d *model.PolicyDocument) *model.ListRule { return &d.ShellCommands },
			Known: s.knownShellCommands, Open: true,
		},
		{
			Key: "extensions", Label: "Extensions Web", Hint: "Identifiants d'extensions installées.",
			Get: func(d *model.PolicyDocument) *model.ListRule { return &d.Extensions },
		},
		{
			Key: "server_tools_agent", Label: "Outils serveur exposés à l'agent", Hint: "Identifiants qualifiés, par exemple documents.render_pdf.",
			Get: func(d *model.PolicyDocument) *model.ListRule { return &d.ServerToolsAgent },
		},
		{
			Key: "server_tools_shell", Label: "Outils serveur exposés au shell", Hint: "Outils sans effet extérieur seulement, par exemple amx.search. Laissez vide pour ne rien exposer.",
			Get: func(d *model.PolicyDocument) *model.ListRule { return &d.ServerToolsShell },
		},
	}
}

func (s *Server) policyTarget(r *http.Request) (model.PolicyScope, string, bool) {
	role := r.PathValue("role")
	if role == "" {
		return model.ScopeInstance, "", true
	}

	names, err := s.roleNames(r)
	if err != nil || !slices.Contains(names, role) {
		return "", "", false
	}

	return model.ScopeRole, role, true
}

func (s *Server) handlePolicy(w http.ResponseWriter, r *http.Request) {
	scope, role, ok := s.policyTarget(r)
	if !ok {
		http.NotFound(w, r)

		return
	}

	data := view.PolicyData{Page: s.Page(r, "Politique", "policies"), Scope: scope, Role: role}
	data.FlashKind, data.Flash = flash(r)

	var doc model.PolicyDocument

	published, err := s.Policies.PublishedPolicy(r.Context(), scope, role)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		s.pageError(w, r, err)

		return
	}
	if err == nil {
		data.PublishedVersion = published.Version
		doc = published.Document
	}

	draft, err := s.Policies.DraftPolicy(r.Context(), scope, role)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		s.pageError(w, r, err)

		return
	}
	if err == nil {
		data.HasDraft = true
		data.DraftVersion = draft.Version
		doc = draft.Document
	}

	data.Limits = doc.Limits

	for _, spec := range s.policyKinds() {
		kind := view.PolicyKind{Key: spec.Key, Label: spec.Label, Hint: spec.Hint, Rule: *spec.Get(&doc), Open: spec.Open}

		if spec.Known != nil {
			known, err := spec.Known(r)
			if err != nil {
				s.pageError(w, r, err)

				return
			}
			kind.Known = known

			// What the policy names and the server no longer lists stays
			// in the form: saving would drop it otherwise.
			if !spec.Open && len(known) > 0 {
				for _, id := range slices.Concat(kind.Rule.Allow, kind.Rule.Deny) {
					listed := id == model.Wildcard
					for _, k := range kind.Known {
						listed = listed || k.ID == id
					}

					if !listed {
						kind.Known = append(kind.Known, view.KnownResource{ID: id, Label: id + " (absent de la liste)"})
					}
				}
			}
		}

		data.Kinds = append(data.Kinds, kind)
	}

	render(w, r, http.StatusOK, view.Policy(data))
}

func splitLines(value string) []string {
	var items []string
	for _, line := range strings.Split(value, "\n") {
		if line = strings.TrimSpace(line); line != "" && !slices.Contains(items, line) {
			items = append(items, line)
		}
	}

	return items
}

func formInt(r *http.Request, name string) int64 {
	value, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue(name)), 10, 64)
	if err != nil || value < 0 {
		return 0
	}

	return value
}

func (s *Server) handlePolicyPost(w http.ResponseWriter, r *http.Request) {
	scope, role, ok := s.policyTarget(r)
	if !ok {
		http.NotFound(w, r)

		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)

		return
	}

	var doc model.PolicyDocument

	for _, spec := range s.policyKinds() {
		rule := spec.Get(&doc)

		// The same family is posted as checkboxes when the server can list
		// it, as free text otherwise.
		rule.Deny = append(splitLines(r.PostFormValue(spec.Key+"_deny")), r.PostForm[spec.Key+"_deny_known"]...)

		if scope == model.ScopeRole {
			rule.Allow = append(splitLines(r.PostFormValue(spec.Key+"_allow")), r.PostForm[spec.Key+"_allow_known"]...)
		}
	}

	doc.Limits = model.Limits{
		ScriptTimeoutMs:   int(formInt(r, "script_timeout_ms")),
		MaxCommands:       int(formInt(r, "max_commands")),
		MaxOutputBytes:    int(formInt(r, "max_output_bytes")),
		MaxFileBytes:      formInt(r, "max_file_bytes"),
		MaxFiles:          int(formInt(r, "max_files")),
		MaxWorkspaceBytes: formInt(r, "max_workspace_bytes"),
		ShellToolCalls:    int(formInt(r, "shell_tool_calls")),
	}

	target := "/admin/policies/instance"
	if scope == model.ScopeRole {
		target = "/admin/policies/role/" + url.PathEscape(role)
	}

	if _, err := s.Policies.SavePolicyDraft(r.Context(), scope, role, doc, time.Now()); err != nil {
		s.pageError(w, r, err)

		return
	}

	if r.PostFormValue("action") != "publish" {
		flashRedirect(w, r, target, "ok", "Brouillon enregistré. Il ne s'applique pas tant qu'il n'est pas publié.")

		return
	}

	published, err := s.Policies.PublishPolicyDraft(r.Context(), scope, role, PrincipalFrom(r.Context()).User.ID, time.Now())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "policy.publish", fmt.Sprintf("%s:%s@%d", scope, role, published.Version), "ok")
	flashRedirect(w, r, target, "ok", fmt.Sprintf("Version %d publiée. Elle s'applique dès la prochaine opération.", published.Version))
}

// LLM catalog

func (s *Server) handleLLM(w http.ResponseWriter, r *http.Request) {
	providers, err := s.LLMStore.ListProviders(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	models, err := s.LLMStore.ListModels(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.LLMData{
		Page:      s.Page(r, "Fournisseurs et modèles LLM", "llm"),
		Providers: providers,
		Models:    map[string][]model.LLMModel{},
		Kinds:     llmadapter.Kinds,

		Discovered:     map[string][]model.LLMModel{},
		DiscoveryNotes: map[string]string{},
	}
	data.FlashKind, data.Flash = flash(r)

	for _, m := range models {
		data.Models[m.ProviderID] = append(data.Models[m.ProviderID], m)
	}

	// What a discovering provider lists, as the administrator would get it
	// in a workspace. A provider that does not answer keeps the page up.
	for i := range providers {
		provider := &providers[i]
		if !provider.DiscoverModels || !provider.Enabled || s.LLM == nil {
			continue
		}

		discovered, err := s.LLM.Discovered(r.Context(), PrincipalFrom(r.Context()), provider)

		var reauth *service.ReauthRequiredError

		switch {
		case errors.As(err, &reauth):
			data.DiscoveryNotes[provider.ID] = "Chaque utilisateur reçoit sa propre liste. Reliez votre compte à ce fournisseur pour voir la vôtre."
		case err != nil:
			slog.WarnContext(r.Context(), "could not list the models of a provider", "provider", provider.ID, "error", err.Error())
			data.DiscoveryNotes[provider.ID] = "Le fournisseur n'a pas donné la liste de ses modèles. Vérifiez son URL de base et sa clé."
		case len(discovered) == 0:
			data.DiscoveryNotes[provider.ID] = "Le fournisseur ne liste aucun modèle de conversation."
		default:
			data.Discovered[provider.ID] = discovered
		}
	}

	render(w, r, http.StatusOK, view.LLM(data))
}

func absoluteURL(value string) bool {
	parsed, err := url.Parse(value)

	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != ""
}

func (s *Server) handleProviderSave(w http.ResponseWriter, r *http.Request) {
	const page = "/admin/llm"

	provider := &model.LLMProvider{CreatedAt: time.Now()}

	if id := r.PostFormValue("id"); id != "" {
		existing, err := s.LLMStore.GetProvider(r.Context(), id)
		if err != nil {
			s.pageError(w, r, err)

			return
		}
		provider = existing
	}

	provider.Name = strings.TrimSpace(r.PostFormValue("name"))
	provider.Kind = r.PostFormValue("kind")
	provider.BaseURL = strings.TrimRight(strings.TrimSpace(r.PostFormValue("base_url")), "/")
	provider.AuthMode = model.AuthMode(r.PostFormValue("auth_mode"))
	provider.SecretRef = strings.TrimSpace(r.PostFormValue("secret_ref"))
	provider.Enabled = r.PostFormValue("enabled") == "true"
	provider.DiscoverModels = r.PostFormValue("discover_models") == "true"
	provider.DefaultContextWindow = int(formInt(r, "default_context_window"))
	provider.DefaultMaxOutputTokens = int(formInt(r, "default_max_output_tokens"))
	provider.DiscoveredVision = r.PostFormValue("discovered_vision") == "true"
	provider.SessionHeader = strings.TrimSpace(r.PostFormValue("session_header"))
	provider.UpdatedAt = time.Now()
	provider.OAuth = model.OAuthClient{
		Issuer:          strings.TrimSpace(r.PostFormValue("oauth_issuer")),
		AuthURL:         strings.TrimSpace(r.PostFormValue("oauth_auth_url")),
		TokenURL:        strings.TrimSpace(r.PostFormValue("oauth_token_url")),
		ClientID:        strings.TrimSpace(r.PostFormValue("oauth_client_id")),
		ClientSecretRef: strings.TrimSpace(r.PostFormValue("oauth_client_secret_ref")),
		Audience:        strings.TrimSpace(r.PostFormValue("oauth_audience")),
		Scopes:          strings.Fields(r.PostFormValue("oauth_scopes")),
	}

	var problem string

	switch {
	case provider.Name == "":
		problem = "Le fournisseur n'a pas de nom."
	case !slices.Contains(llmadapter.Kinds, provider.Kind):
		problem = "Type de fournisseur inconnu."
	case !absoluteURL(provider.BaseURL):
		problem = "L'URL de base doit être absolue."
	case provider.AuthMode == model.AuthAPIKey && !secret.Valid(provider.SecretRef):
		problem = "La référence de la clé doit avoir la forme env:NOM ou file:/chemin. Ne saisissez jamais la clé elle-même."
	case provider.AuthMode == model.AuthUserToken && !llmadapter.SupportsUserToken(provider.Kind):
		problem = "Ce type de fournisseur ne s'authentifie pas par jeton Bearer : le mode jeton utilisateur ne s'applique pas."
	case provider.AuthMode == model.AuthUserToken && provider.OAuth.ClientID == "":
		problem = "Le mode jeton utilisateur demande un client OAuth2."
	case provider.AuthMode == model.AuthUserToken && provider.OAuth.Issuer == "" && (!absoluteURL(provider.OAuth.AuthURL) || !absoluteURL(provider.OAuth.TokenURL)):
		problem = "Indiquez l'émetteur, ou les deux URL d'autorisation et de jeton."
	case provider.OAuth.ClientSecretRef != "" && !secret.Valid(provider.OAuth.ClientSecretRef):
		problem = "La référence du secret client doit avoir la forme env:NOM ou file:/chemin."
	case provider.AuthMode != model.AuthAPIKey && provider.AuthMode != model.AuthUserToken:
		problem = "Mode d'authentification inconnu."
	case provider.SessionHeader != "" && !model.ValidSessionHeader(provider.SessionHeader):
		problem = "L'en-tête de session doit être un nom d'en-tête HTTP, autre que ceux de l'authentification."
	case provider.DiscoverModels && !llmadapter.SupportsDiscovery(provider.Kind):
		problem = "Ce type de fournisseur ne liste pas ses modèles comme OpenAI : la découverte ne s'applique pas."
	case provider.DiscoverModels && (provider.DefaultContextWindow <= 0 || provider.DefaultMaxOutputTokens <= 0 || provider.DefaultMaxOutputTokens >= provider.DefaultContextWindow):
		problem = "La découverte demande une fenêtre de contexte par défaut et une sortie maximale par défaut plus petite que la fenêtre."
	}

	if problem != "" {
		flashRedirect(w, r, page, "danger", problem)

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
	flashRedirect(w, r, page, "ok", "Fournisseur enregistré.")
}

func (s *Server) handleProviderDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("id")

	if err := s.LLMStore.DeleteProvider(r.Context(), id); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "llm.provider.delete", id, "ok")
	flashRedirect(w, r, "/admin/llm", "ok", "Fournisseur supprimé avec ses modèles.")
}

func (s *Server) handleModelCreate(w http.ResponseWriter, r *http.Request) {
	provider, err := s.LLMStore.GetProvider(r.Context(), r.PostFormValue("provider_id"))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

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
		flashRedirect(w, r, "/admin/llm", "danger", "Le modèle doit avoir un nom, une fenêtre de contexte et une sortie maximale plus petite que la fenêtre.")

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
	flashRedirect(w, r, "/admin/llm", "ok", "Modèle ajouté. Autorisez-le dans la politique d'un rôle pour qu'il apparaisse.")
}

func (s *Server) handleModelToggle(w http.ResponseWriter, r *http.Request) {
	m, err := s.LLMStore.GetModel(r.Context(), r.PostFormValue("id"))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	m.Enabled = !m.Enabled
	m.UpdatedAt = time.Now()

	if err := s.LLMStore.SaveModel(r.Context(), m); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "llm.model.toggle", m.ID, "ok")
	flashRedirect(w, r, "/admin/llm", "ok", "Modèle mis à jour.")
}

func (s *Server) handleModelVision(w http.ResponseWriter, r *http.Request) {
	m, err := s.LLMStore.GetModel(r.Context(), r.PostFormValue("id"))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	m.Vision = !m.Vision
	m.UpdatedAt = time.Now()

	if err := s.LLMStore.SaveModel(r.Context(), m); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "llm.model.vision", m.ID, "ok")
	flashRedirect(w, r, "/admin/llm", "ok", "Modèle mis à jour.")
}

func (s *Server) handleModelDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("id")

	if err := s.LLMStore.DeleteModel(r.Context(), id); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "llm.model.delete", id, "ok")
	flashRedirect(w, r, "/admin/llm", "ok", "Modèle supprimé. Les conversations qui l'utilisaient restent consultables.")
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	entries, err := s.Audit.ListAudit(r.Context(), 200)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	render(w, r, http.StatusOK, view.Audit(view.AuditData{Page: s.Page(r, "Journal d'audit", "audit"), Entries: entries}))
}
