package accounts

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/web"
)

type auditJSON struct {
	ID          int64           `json:"id"`
	Actor       string          `json:"actor"`
	ActorUserID *uuid.UUID      `json:"actorUserId"`
	Action      string          `json:"action"`
	SubjectType string          `json:"subjectType"`
	SubjectID   string          `json:"subjectId"`
	Details     json.RawMessage `json:"details"`
	CreatedAt   time.Time       `json:"createdAt"`
}

const (
	auditDefaultLimit = 50
	auditMaxLimit     = 200
)

// listAudit returns entries newest first. The cursor is the id of the last
// entry on the previous page.
func (m *Module) listAudit(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit := auditDefaultLimit
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return invalid("limit must be a positive number.")
		}
		limit = min(n, auditMaxLimit)
	}
	var before int64
	if s := q.Get("cursor"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 {
			return invalid("The cursor is not valid.")
		}
		before = n
	}
	rows, err := m.q.ListAuditEntries(r.Context(), store.ListAuditEntriesParams{BeforeID: before, MaxRows: int32(limit + 1)})
	if err != nil {
		return err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = strconv.FormatInt(rows[limit-1].ID, 10)
	}
	items := make([]auditJSON, 0, len(rows))
	for _, e := range rows {
		details := json.RawMessage(e.Details)
		if len(details) == 0 {
			details = json.RawMessage("{}")
		}
		items = append(items, auditJSON{
			ID: e.ID, Actor: e.Actor, ActorUserID: e.ActorUserID, Action: e.Action,
			SubjectType: e.SubjectType, SubjectID: e.SubjectID, Details: details,
			CreatedAt: e.CreatedAt.UTC(),
		})
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "next": next})
	return nil
}
