package service

import (
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
)

// EvaluateAffiliation applies the ordered rules to an identity. The first
// matching rule wins, and no match means no access. An unverified email never
// matches anything: a provider that does not vouch for the address must not
// let its holder claim a domain.
func EvaluateAffiliation(rules []model.AffiliationRule, email string, verified bool) model.Affiliation {
	if !verified {
		return model.Affiliation{Reason: model.ReasonEmailUnverified}
	}

	email = normalizeEmail(email)
	domain := emailDomain(email)
	if email == "" || domain == "" {
		return model.Affiliation{Reason: model.ReasonNoMatch}
	}

	for i, rule := range rules {
		value := strings.ToLower(strings.TrimSpace(rule.Value))

		var matched bool
		switch rule.Kind {
		case model.SelectorEmail:
			matched = value == email
		case model.SelectorDomain:
			matched = value == domain
		}

		if !matched {
			continue
		}

		if !rule.Enabled || rule.Role == "" {
			return model.Affiliation{RuleIndex: i + 1, Reason: model.ReasonRuleDisabled}
		}

		return model.Affiliation{
			Allowed:   true,
			Role:      rule.Role,
			RuleIndex: i + 1,
			Reason:    model.ReasonRuleEnabled,
		}
	}

	return model.Affiliation{Reason: model.ReasonNoMatch}
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// emailDomain returns the part after the last "@", or "" when the address has
// no local part or no domain.
func emailDomain(email string) string {
	at := strings.LastIndex(email, "@")
	if at <= 0 || at == len(email)-1 {
		return ""
	}

	return email[at+1:]
}
