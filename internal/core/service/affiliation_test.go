package service

import (
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
)

func TestEvaluateAffiliation_FirstMatchWins(t *testing.T) {
	// AC-01: a nominative refusal placed before a domain rule wins.
	rules := []model.AffiliationRule{
		{Kind: model.SelectorEmail, Value: "l.bernard@exemple.fr", Enabled: false},
		{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"},
	}

	got := EvaluateAffiliation(rules, "L.Bernard@Exemple.fr", true)
	if got.Allowed {
		t.Fatalf("expected a refusal, got %+v", got)
	}
	if got.RuleIndex != 1 || got.Reason != model.ReasonRuleDisabled {
		t.Errorf("expected rule 1 to refuse, got %+v", got)
	}

	got = EvaluateAffiliation(rules, "c.morel@exemple.fr", true)
	if !got.Allowed || got.Role != "analyst" || got.RuleIndex != 2 {
		t.Errorf("expected rule 2 to grant analyst, got %+v", got)
	}
}

func TestEvaluateAffiliation_UnverifiedEmailIsRefused(t *testing.T) {
	rules := []model.AffiliationRule{
		{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"},
	}

	got := EvaluateAffiliation(rules, "c.morel@exemple.fr", false)
	if got.Allowed || got.Reason != model.ReasonEmailUnverified {
		t.Errorf("expected an unverified refusal, got %+v", got)
	}
}

func TestEvaluateAffiliation_NoRuleIsRefused(t *testing.T) {
	rules := []model.AffiliationRule{
		{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"},
	}

	for _, email := range []string{"x@autre.example", "x@sub.exemple.fr", "exemple.fr", "@exemple.fr", "x@", ""} {
		got := EvaluateAffiliation(rules, email, true)
		if got.Allowed || got.Reason != model.ReasonNoMatch {
			t.Errorf("%q: expected no match, got %+v", email, got)
		}
	}
}

func TestEvaluateAffiliation_EnabledRuleWithoutRoleRefuses(t *testing.T) {
	rules := []model.AffiliationRule{
		{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true},
	}

	got := EvaluateAffiliation(rules, "x@exemple.fr", true)
	if got.Allowed {
		t.Errorf("a rule without a role must not grant access, got %+v", got)
	}
}
