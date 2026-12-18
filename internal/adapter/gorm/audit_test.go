package gorm

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

// The journal filters on the period, the text, the action and the group of
// an entry, and pages with a cursor that entries of the same instant share.
func TestQueryAudit(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	entries := []model.AuditEntry{
		{ID: "a", Actor: "u1", Action: "policy.publish", Target: "role:analyst", Decision: "allowed", Status: "ok", StartedAt: now.Add(-time.Hour)},
		{ID: "b", Actor: "u2", Action: "tool.invoke", Target: "web_search", Decision: "declined", Status: "refused", StartedAt: now.Add(-2 * time.Hour), CorrelationID: "c-1"},
		{ID: "c", Actor: "u2", Action: "tool.shell", Target: "curl 100%_x", Decision: "allowed", Status: "failed", StartedAt: now.Add(-2 * time.Hour), CorrelationID: "c-1"},
		{ID: "d", Actor: "", Action: "auth.sign_in", Target: "forge", Decision: "denied", Status: "no_rule", StartedAt: now.Add(-48 * time.Hour)},
		{ID: "e", Actor: "u1", Action: "storage.diagnose", Target: "s3", Decision: "allowed", Status: "failed", StartedAt: now.Add(-72 * time.Hour)},
	}
	for i := range entries {
		if err := store.AppendAudit(ctx, &entries[i]); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	ids := func(query model.AuditQuery) []string {
		t.Helper()

		found, err := store.QueryAudit(ctx, query)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		count, err := store.CountAudit(ctx, query)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		var out []string
		for _, e := range found {
			out = append(out, e.ID)
		}

		if query.Limit == 0 && query.Before == nil && int(count) != len(out) {
			t.Errorf("%+v: counted %d, listed %d", query, count, len(out))
		}

		return out
	}

	cases := []struct {
		name  string
		query model.AuditQuery
		want  []string
	}{
		{"all, latest first", model.AuditQuery{}, []string{"a", "c", "b", "d", "e"}},
		{"denied", model.AuditQuery{Category: model.AuditDenied}, []string{"b", "d"}},
		{"failed, a failed change of configuration included", model.AuditQuery{Category: model.AuditFailed}, []string{"c", "e"}},
		{"admin, without its failures", model.AuditQuery{Category: model.AuditAdmin}, []string{"a"}},
		{"since a day", model.AuditQuery{Since: now.Add(-24 * time.Hour)}, []string{"a", "c", "b"}},
		{"action", model.AuditQuery{Action: "tool.shell"}, []string{"c"}},
		{"text in the target, wildcards literal", model.AuditQuery{Text: "100%_"}, []string{"c"}},
		{"text matches no wildcard", model.AuditQuery{Text: "1%x"}, nil},
		{"text in the correlation", model.AuditQuery{Text: "C-1"}, []string{"c", "b"}},
		{"actors named by the caller", model.AuditQuery{Text: "Bob", Actors: []string{"u1"}}, []string{"a", "e"}},
		{"correlation", model.AuditQuery{CorrelationID: "c-1"}, []string{"c", "b"}},
		{"page", model.AuditQuery{Limit: 2}, []string{"a", "c"}},
		{"next page", model.AuditQuery{Limit: 2, Before: &entries[2]}, []string{"b", "d"}},
		{"cursor with another filter", model.AuditQuery{Category: model.AuditDenied, Before: &entries[1]}, []string{"d"}},
	}

	// Each entry falls in the group its Category says.
	for _, e := range entries {
		if e.Category() == "" {
			continue
		}

		found := ids(model.AuditQuery{Category: e.Category()})
		if !slices.Contains(found, e.ID) {
			t.Errorf("%s is %s but its group lacks it: %v", e.ID, e.Category(), found)
		}
	}

	for _, c := range cases {
		got := ids(c.query)
		if len(got) != len(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)

			continue
		}

		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: got %v, want %v", c.name, got, c.want)

				break
			}
		}
	}

	actions, err := store.AuditActions(ctx)
	if err != nil || len(actions) != 5 || actions[0] != "auth.sign_in" {
		t.Errorf("actions: %v, %+v", actions, err)
	}
}

// The versions of a policy list the latest first; a draft can be dropped,
// and dropping none says so.
func TestPolicyVersionsAndDiscard(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	now := time.Now()

	if _, err := store.SavePolicyDraft(ctx, model.ScopeRole, "analyst", model.PolicyDocument{}, now); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := store.PublishPolicyDraft(ctx, model.ScopeRole, "analyst", "admin", now); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := store.SavePolicyDraft(ctx, model.ScopeRole, "analyst", model.PolicyDocument{Models: model.ListRule{Allow: []string{"*"}}}, now); err != nil {
		t.Fatalf("%+v", err)
	}

	versions, err := store.ListPolicyVersions(ctx, model.ScopeRole, "analyst")
	if err != nil || len(versions) != 2 || versions[0].Version != 2 || versions[0].Status != model.StatusDraft {
		t.Fatalf("versions: %+v, %+v", versions, err)
	}

	drafts, err := store.ListPolicyDrafts(ctx)
	if err != nil || len(drafts) != 1 || drafts[0].Role != "analyst" {
		t.Fatalf("drafts: %+v, %+v", drafts, err)
	}

	if err := store.DiscardPolicyDraft(ctx, model.ScopeRole, "analyst"); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := store.DiscardPolicyDraft(ctx, model.ScopeRole, "analyst"); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("a second discard: %+v", err)
	}

	if published, err := store.PublishedPolicy(ctx, model.ScopeRole, "analyst"); err != nil || published.Version != 1 {
		t.Fatalf("the published version must stay: %+v, %+v", published, err)
	}
}
