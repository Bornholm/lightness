package service

import "github.com/bornholm/lightness/internal/core/model"

// ForbiddenError means the policies refuse an operation on a resource.
type ForbiddenError struct {
	Kind     model.ResourceKind
	ID       string
	Decision model.Decision
}

func (e *ForbiddenError) Error() string {
	return "forbidden: " + string(e.Kind) + " " + e.ID + ": " + string(e.Decision.Reason)
}

// Message explains the refusal to the user.
func (e *ForbiddenError) Message() string {
	return DecisionMessage(e.Decision.Reason)
}

// DecisionMessage turns a decision reason into a sentence. It says which
// level refused, never what the policy contains.
func DecisionMessage(reason model.DecisionReason) string {
	switch reason {
	case model.DecisionInstanceDeny:
		return "Une règle de l'instance interdit cette opération."
	case model.DecisionRoleDeny:
		return "Une règle de votre rôle interdit cette opération."
	case model.DecisionRoleNotAllowed:
		return "Votre rôle n'autorise pas cette opération."
	case model.DecisionTemplateRestricted:
		return "Le modèle de ce workspace restreint cette opération."
	case model.DecisionNoRole:
		return "Aucune politique n'est publiée pour votre rôle."
	case DecisionUnavailable:
		return "Cette ressource n'est plus disponible."
	default:
		return "Opération refusée."
	}
}

// Require returns a *ForbiddenError unless the principal's policies allow
// the resource.
func (p *Principal) Require(kind model.ResourceKind, id string) error {
	decision := p.Policies.Evaluate(kind, id, nil)
	if decision.Allowed {
		return nil
	}

	return &ForbiddenError{Kind: kind, ID: id, Decision: decision}
}
