package http

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

// adminState is what waits for an administrator across the instance: the
// navigation shows it on every page, the overview in full.
type adminState struct {
	Users            []model.User
	Roles            []model.Role
	PolicyDrafts     []model.Policy
	AffiliationDraft *model.AffiliationRuleSet
	Affiliation      *model.AffiliationRuleSet
	Providers        []model.LLMProvider
	Models           []model.LLMModel
	// Failures holds why the last listing of a provider failed, Listed
	// how many models its last listing gave.
	Failures map[string]error
	Listed   map[string]int
	Pending  []model.Extension
}

// adminState reads the state. A part that cannot be read stays empty: the
// navigation is no reason to refuse a page.
func (s *Server) adminState(ctx context.Context, principal *service.Principal) adminState {
	var st adminState

	st.Users, _ = s.Access.Identities.ListUsers(ctx)
	st.Roles, _ = s.Policies.ListRoles(ctx)
	st.PolicyDrafts, _ = s.Policies.ListPolicyDrafts(ctx)
	st.AffiliationDraft, _ = s.Policies.DraftAffiliation(ctx)
	st.Affiliation, _ = s.Policies.PublishedAffiliation(ctx)
	st.Providers, _ = s.LLMStore.ListProviders(ctx)
	st.Models, _ = s.LLMStore.ListModels(ctx)

	st.Failures = map[string]error{}
	st.Listed = map[string]int{}
	for i := range st.Providers {
		p := &st.Providers[i]
		if !p.Enabled || s.LLM == nil {
			continue
		}

		models, err := s.LLM.Cached(principal, p)
		st.Listed[p.ID] = len(models)

		// A user who has not linked their account is no fault of the
		// provider.
		var reauth *service.ReauthRequiredError
		if err != nil && !errors.As(err, &reauth) {
			st.Failures[p.ID] = err
		}
	}

	if s.Extensions != nil {
		extensions, _ := s.Extensions.List(ctx)
		for _, e := range extensions {
			if e.Status == model.ExtensionPending {
				st.Pending = append(st.Pending, e)
			}
		}
	}

	return st
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return strconv.Itoa(n) + " " + many
}

// badges turns the state into what the navigation shows.
func (st adminState) badges() map[string]view.NavBadge {
	badges := map[string]view.NavBadge{}

	if n := len(st.Users); n > 0 {
		badges["users"] = view.NavBadge{Text: strconv.Itoa(n), Label: plural(n, "compte", "comptes")}
	}

	if st.AffiliationDraft != nil {
		badges["affiliations"] = view.NavBadge{Text: "brouillon", Kind: "warn", Label: "un brouillon attend sa publication"}
	}

	if n := len(st.PolicyDrafts); n > 0 {
		badges["policies"] = view.NavBadge{Text: "brouillon", Kind: "warn", Label: plural(n, "brouillon attend", "brouillons attendent") + " sa publication"}
	}

	if n := len(st.Failures); n > 0 {
		badges["llm"] = view.NavBadge{Text: plural(n, "erreur", "erreurs"), Kind: "danger", Label: plural(n, "fournisseur en erreur", "fournisseurs en erreur")}
	} else if n := len(st.Providers); n > 0 {
		badges["llm"] = view.NavBadge{Text: strconv.Itoa(n), Label: plural(n, "fournisseur", "fournisseurs")}
	}

	if n := len(st.Pending); n > 0 {
		badges["extensions"] = view.NavBadge{Text: strconv.Itoa(n) + " à approuver", Kind: "warn", Label: plural(n, "extension attend", "extensions attendent") + " votre approbation"}
	}

	return badges
}

// search lists the roles, the providers and the models for the « Aller à »
// dialog.
func (st adminState) search() []view.SearchItem {
	items := []view.SearchItem{{Label: "Politique d'instance", Kind: "Politique", URL: "/admin/policies/instance"}}

	for _, role := range st.Roles {
		items = append(items, view.SearchItem{Label: role.Name, Kind: "Rôle", URL: "/admin/policies/role/" + role.Name})
	}

	for _, p := range st.Providers {
		items = append(items, view.SearchItem{Label: p.Name, Kind: "Fournisseur", URL: "/admin/llm?provider=" + p.ID})
	}

	for _, m := range st.Models {
		label := m.Label
		if label == "" {
			label = m.Name
		}

		items = append(items, view.SearchItem{Label: label, Kind: "Modèle", URL: "/admin/llm?provider=" + m.ProviderID})
	}

	return items
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principal := PrincipalFrom(ctx)
	st := s.adminState(ctx, principal)
	now := s.Access.Clock()

	data := view.OverviewData{Page: s.pageWith(r, "Vue d'ensemble", view.ActiveOverview, &st)}

	// What waits.
	for _, draft := range st.PolicyDrafts {
		title, url := "Politique d'instance", "/admin/policies/instance"
		if draft.Scope == model.ScopeRole {
			title, url = "Politique du rôle "+draft.Role, "/admin/policies/role/"+draft.Role
		}

		data.Todo = append(data.Todo, view.TodoItem{
			Kind: "warn", Title: title + " : brouillon v" + strconv.Itoa(draft.Version) + " non publié",
			Detail: "Modifié " + view.Ago(now, draft.UpdatedAt) + ".", Action: "Comparer et publier", URL: url,
		})
	}

	if d := st.AffiliationDraft; d != nil {
		data.Todo = append(data.Todo, view.TodoItem{
			Kind: "warn", Title: "Affiliations : brouillon v" + strconv.Itoa(d.Version) + " non publié",
			Detail: plural(len(d.Rules), "règle", "règles") + ", modifié " + view.Ago(now, d.UpdatedAt) + ".",
			Action: "Comparer et publier", URL: "/admin/affiliations",
		})
	}

	for _, p := range st.Providers {
		if err, ok := st.Failures[p.ID]; ok {
			data.Todo = append(data.Todo, view.TodoItem{
				Kind: "danger", Title: p.Name + " : la découverte des modèles échoue",
				Detail: discoveryNote(err), Action: "Diagnostiquer", URL: "/admin/llm?provider=" + p.ID + "&tab=discovery",
			})
		}
	}

	for _, e := range st.Pending {
		data.Todo = append(data.Todo, view.TodoItem{
			Kind: "info", Title: "Extension " + e.Manifest.Name + " " + e.Version + " à approuver",
			Detail: "Elle attend votre accord sur ses capacités.", Action: "Examiner", URL: "/admin/extensions",
		})
	}

	// The setup.
	storages, _ := s.WorkspaceStore.ListStorages(ctx)
	data.Setup = []view.SetupStep{
		{Title: "Un emplacement de stockage", Done: len(storages) > 0, URL: "/admin/storages"},
		{Title: "Un fournisseur LLM et un modèle", Done: hasModel(st), URL: "/admin/llm"},
		{Title: "Un rôle avec une politique publiée", Done: s.hasPublishedRole(ctx, st.Roles), URL: "/admin/policies"},
		{Title: "Des affiliations publiées", Done: st.Affiliation != nil && len(st.Affiliation.Rules) > 0, URL: "/admin/affiliations"},
	}

	// The figures.
	usage, _ := s.Access.Identities.UserUsage(ctx)
	workspaces := 0
	for _, u := range usage {
		workspaces += u.Active
	}

	models := 0
	for _, m := range st.Models {
		if m.Enabled && providerEnabled(st.Providers, m.ProviderID) {
			models++
		}
	}

	day := model.AuditQuery{Since: now.Add(-24 * time.Hour), Category: model.AuditDenied}
	denied, _ := s.Audit.CountAudit(ctx, day)

	data.Stats = []view.Stat{
		{Label: "Comptes", Value: strconv.Itoa(len(st.Users)), URL: "/admin/users"},
		{Label: "Workspaces", Value: strconv.Itoa(workspaces)},
		{Label: "Modèles déclarés", Value: strconv.Itoa(models), URL: "/admin/llm"},
		{Label: "Refus sur 24 h", Value: strconv.FormatInt(denied, 10), URL: "/admin/audit?category=denied&period=24h", Alert: denied > 0},
	}

	data.Recent, _ = s.Audit.QueryAudit(ctx, model.AuditQuery{Category: model.AuditAdmin, Limit: 8})
	data.Names = s.actorNames(st.Users)
	data.Now = now

	render(w, r, http.StatusOK, view.Overview(data))
}

func hasModel(st adminState) bool {
	for _, p := range st.Providers {
		if !p.Enabled {
			continue
		}

		// A listing that gave models: one never read proves nothing.
		if p.DiscoverModels && st.Listed[p.ID] > 0 {
			return true
		}
	}

	return slices.ContainsFunc(st.Models, func(m model.LLMModel) bool {
		return m.Enabled && providerEnabled(st.Providers, m.ProviderID)
	})
}

func providerEnabled(providers []model.LLMProvider, id string) bool {
	return slices.ContainsFunc(providers, func(p model.LLMProvider) bool { return p.ID == id && p.Enabled })
}

// hasPublishedRole tells whether a role other than the administrators has
// a published policy: the administrator role alone serves nobody else.
func (s *Server) hasPublishedRole(ctx context.Context, roles []model.Role) bool {
	for _, role := range roles {
		if role.Name == model.RoleAdmin {
			continue
		}

		_, err := s.Policies.PublishedPolicy(ctx, model.ScopeRole, role.Name)
		if err == nil {
			return true
		}

		if !errors.Is(err, port.ErrNotFound) {
			slog.WarnContext(ctx, "could not read the policy of a role", "role", role.Name, "error", err.Error())
		}
	}

	return false
}

// actorNames maps the identifiers of users to what a page shows of them.
func (s *Server) actorNames(users []model.User) map[string]view.Actor {
	names := make(map[string]view.Actor, len(users))
	for _, u := range users {
		names[u.ID] = view.Actor{Name: u.DisplayName, Email: u.Email}
	}

	return names
}
