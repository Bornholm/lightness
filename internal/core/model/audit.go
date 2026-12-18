package model

import (
	"strings"
	"time"
)

// AuditCategory groups entries of the journal for its filters.
type AuditCategory string

const (
	// AuditDenied is a refusal: of a policy, of the user, of a confirmation.
	AuditDenied AuditCategory = "denied"
	// AuditFailed is an action that was allowed and failed.
	AuditFailed AuditCategory = "failed"
	// AuditAdmin is a change of the configuration of the instance.
	AuditAdmin AuditCategory = "admin"
)

// The decisions and statuses that make a refusal or a failure.
var (
	AuditDeniedDecisions = []string{"denied", "declined"}
	AuditDeniedStatuses  = []string{"refused"}
	AuditFailedStatuses  = []string{"failed", "error"}
)

// AuditAdminPrefixes start the actions of the administration pages.
var AuditAdminPrefixes = []string{
	"affiliation.", "definitions.", "extension.", "llm.", "mcp.server.", "mcp.tool.", "policy.", "role.",
	"shell_module.", "skill.", "storage.save", "storage.delete", "storage.diagnose", "template.", "user.",
}

// Category returns the group of an entry: a refusal, a failure, a change
// of configuration, or none.
func (e AuditEntry) Category() AuditCategory {
	for _, d := range AuditDeniedDecisions {
		if e.Decision == d {
			return AuditDenied
		}
	}

	for _, s := range AuditDeniedStatuses {
		if e.Status == s {
			return AuditDenied
		}
	}

	for _, s := range AuditFailedStatuses {
		if e.Status == s {
			return AuditFailed
		}
	}

	for _, prefix := range AuditAdminPrefixes {
		if strings.HasPrefix(e.Action, prefix) {
			return AuditAdmin
		}
	}

	return ""
}

// AuditQuery selects entries of the journal. A zero field selects
// everything.
type AuditQuery struct {
	// Since and Until bound StartedAt, Until excluded.
	Since time.Time
	Until time.Time
	// Text is found in the actor, the target, the action or the
	// correlation. Actors adds users whose name or address holds it,
	// found by the caller.
	Text   string
	Actors []string
	Action string
	// Category keeps the refusals, the failures or the changes of
	// configuration.
	Category AuditCategory
	// CorrelationID keeps the entries of one operation.
	CorrelationID string
	// Before is a cursor: the entries older than this one.
	Before *AuditEntry
	Limit  int
}
