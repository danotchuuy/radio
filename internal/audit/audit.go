// Package audit appends to the audit log: admin actions, payout runs and
// other changes that must be traceable. Any domain package may call Write.
package audit

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// Execer is satisfied by *pgxpool.Pool and pgx.Tx. Pass the transaction that
// makes the change, so the entry commits or rolls back with it.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type Entry struct {
	ActorUserID uuid.UUID // uuid.Nil for non-user actors
	Actor       string    // "user", "admin", "system", "stripe", "payout-run"
	Action      string    // e.g. "takedown.remove", "payout.run.closed"
	SubjectType string
	SubjectID   string
	Details     any // marshalled to JSON; nil becomes {}
}

func Write(ctx context.Context, db Execer, e Entry) error {
	details := []byte("{}")
	if e.Details != nil {
		b, err := json.Marshal(e.Details)
		if err != nil {
			return err
		}
		details = b
	}
	var actor *uuid.UUID
	if e.ActorUserID != uuid.Nil {
		actor = &e.ActorUserID
	}
	_, err := db.Exec(ctx,
		`INSERT INTO audit_entries (actor_user_id, actor, action, subject_type, subject_id, details)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		actor, e.Actor, e.Action, e.SubjectType, e.SubjectID, details)
	return err
}
