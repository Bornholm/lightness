package http

import (
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/http/view"
)

// auditPageSize is the number of entries of a page of the journal.
const auditPageSize = 50

// auditExportMax bounds an export: past it, narrow the filters.
const auditExportMax = 10000

var auditPeriods = map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

// auditFilters reads the filters of the journal from the address.
func (s *Server) auditFilters(r *http.Request, users []model.User) (view.AuditFilters, model.AuditQuery) {
	q := r.URL.Query()

	f := view.AuditFilters{
		Text:     strings.TrimSpace(q.Get("q")),
		Period:   q.Get("period"),
		Action:   q.Get("action"),
		Category: model.AuditCategory(q.Get("category")),
	}

	if _, ok := auditPeriods[f.Period]; !ok && f.Period != "all" {
		f.Period = "7d"
	}

	switch f.Category {
	case model.AuditDenied, model.AuditFailed, model.AuditAdmin:
	default:
		f.Category = ""
	}

	query := model.AuditQuery{Text: f.Text, Action: f.Action, Category: f.Category}
	if d, ok := auditPeriods[f.Period]; ok {
		query.Since = s.Access.Clock().Add(-d)
	}

	// The text also finds people by their name or their address.
	if text := strings.ToLower(f.Text); text != "" {
		for _, u := range users {
			if strings.Contains(strings.ToLower(u.DisplayName), text) || strings.Contains(strings.ToLower(u.Email), text) {
				query.Actors = append(query.Actors, u.ID)
			}
		}
	}

	return f, query
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	users, _ := s.Access.Identities.ListUsers(ctx)
	filters, query := s.auditFilters(r, users)

	if r.URL.Query().Get("format") == "csv" {
		s.auditCSV(w, r, query, users)

		return
	}

	data := view.AuditData{Page: s.Page(r, "Journal d'audit", "audit"), Filters: filters, Names: s.actorNames(users), Now: s.Access.Clock()}

	// The count of each group, the other filters kept.
	for _, category := range []model.AuditCategory{"", model.AuditDenied, model.AuditFailed, model.AuditAdmin} {
		counted := query
		counted.Category = category

		n, err := s.Audit.CountAudit(ctx, counted)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		data.Counts = append(data.Counts, view.AuditCount{Category: category, Count: n})
	}

	var err error

	data.Actions, err = s.Audit.AuditActions(ctx)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	page := query
	page.Limit = auditPageSize + 1

	if before := r.URL.Query().Get("before"); before != "" {
		cursor, err := s.Audit.GetAudit(ctx, before)
		if err != nil {
			http.NotFound(w, r)

			return
		}

		page.Before = cursor
		data.Paged = true
	}

	data.Entries, err = s.Audit.QueryAudit(ctx, page)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	if len(data.Entries) > auditPageSize {
		data.Entries = data.Entries[:auditPageSize]
		data.Older = data.Entries[auditPageSize-1].ID
	}

	// The entry opened beside the list, with those of the same operation.
	if id := r.URL.Query().Get("entry"); id != "" {
		entry, err := s.Audit.GetAudit(ctx, id)
		if err != nil {
			data.Missing = true
		} else {
			data.Selected = entry

			if entry.CorrelationID != "" {
				data.Related, _ = s.Audit.QueryAudit(ctx, model.AuditQuery{CorrelationID: entry.CorrelationID, Limit: 20})
			}
		}
	}

	render(w, r, http.StatusOK, view.Audit(data))
}

// auditCSV sends the entries the filters select, as a spreadsheet reads
// them.
func (s *Server) auditCSV(w http.ResponseWriter, r *http.Request, query model.AuditQuery, users []model.User) {
	query.Limit = auditExportMax

	entries, err := s.Audit.QueryAudit(r.Context(), query)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	emails := make(map[string]string, len(users))
	for _, u := range users {
		emails[u.ID] = u.Email
	}

	name := "lightness-audit-" + s.Access.Clock().Format("20060102-150405") + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)

	out := csv.NewWriter(w)
	_ = out.Write([]string{"date", "actor_id", "actor_email", "action", "target", "decision", "status", "duration_ms", "workspace_id", "correlation_id"})

	for _, e := range entries {
		_ = out.Write([]string{
			e.StartedAt.UTC().Format(time.RFC3339), csvSafe(e.Actor), csvSafe(emails[e.Actor]), csvSafe(e.Action), csvSafe(e.Target),
			csvSafe(e.Decision), csvSafe(e.Status), strconv.FormatInt(e.DurationMs, 10), csvSafe(e.WorkspaceID), csvSafe(e.CorrelationID),
		})
	}

	out.Flush()
}

// csvSafe keeps a spreadsheet from reading a cell as a formula.
func csvSafe(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r", rune(value[0])) {
		return "'" + value
	}

	return value
}

