package payouts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/payouts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// FlagResolution is what resolving a flag did to the ledger. It is stored in
// the flag's details and in the audit entry.
type FlagResolution struct {
	Outcome          string `json:"outcome"`
	ReleasedCents    int64  `json:"released_cents"`     // cleared: now payable to the flagged artist
	ReturnedCents    int64  `json:"returned_cents"`     // confirmed: taken from the flagged artist
	ReallocatedCents int64  `json:"reallocated_cents"`  // ... of which given to the member's other artists
	KeptBySiteCents  int64  `json:"kept_by_site_cents"` // ... of which had no other artist to go to
}

// ResolveFlag records a reviewer's decision on an open flag.
//
// cleared: the allocations the flag held become 'released' and count towards
// the artist's balance from the next run. An allocation that another open flag
// also names stays held until that flag is resolved too.
//
// confirmed: each held allocation becomes 'returned' and its amount is divided
// among the same member's other artists for the same charge, in proportion to
// their seconds, as new 'returned' rows in the allocation's month. Only artists
// whose own allocation for the charge is payable (final or released) take
// part. The amount stays with the site, with no new rows, when
//   - the member listened to no other artist (there is nobody the member chose
//     to give it to), or
//   - an earlier confirmation already returned money for the same charge (the
//     ledger holds one 'returned' row per charge and artist, and rows are
//     never edited).
//
// If the charge was refunded and reversed while the flag was open, its held
// allocations were already cancelled and there is nothing left to move.
func (m *Module) ResolveFlag(ctx context.Context, flagID, reviewer uuid.UUID, outcome string) (*FlagResolution, error) {
	if outcome != "cleared" && outcome != "confirmed" {
		return nil, errInvalid("The outcome must be cleared or confirmed.")
	}
	res := &FlagResolution{Outcome: outcome}
	err := pgx.BeginFunc(ctx, m.d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", ledgerLockKey); err != nil {
			return err
		}
		q := store.New(tx)
		flag, err := q.GetFlagForUpdate(ctx, flagID)
		if errors.Is(err, pgx.ErrNoRows) {
			return web.ErrNotFound
		}
		if err != nil {
			return err
		}
		if flag.Status != "open" {
			return web.Err(http.StatusConflict, "conflict", "This flag has already been resolved.")
		}
		var details struct {
			AllocationIDs []uuid.UUID `json:"allocation_ids"`
		}
		if err := json.Unmarshal(flag.Details, &details); err != nil {
			return err
		}

		if outcome == "cleared" {
			released, err := q.ReleaseHeld(ctx, store.ReleaseHeldParams{Ids: details.AllocationIDs, FlagID: flagID})
			if err != nil {
				return err
			}
			res.ReleasedCents = released.AmountCents
		} else {
			held, err := q.ReturnHeld(ctx, details.AllocationIDs)
			if err != nil {
				return err
			}
			var out []store.InsertAllocationsParams
			for _, h := range held {
				res.ReturnedCents += h.AmountCents
				already, err := q.ReturnedRowExists(ctx, store.ReturnedRowExistsParams{Month: h.Month, ChargeID: h.ChargeID})
				if err != nil {
					return err
				}
				var weights []Weight
				if !already {
					others, err := q.ChargeOtherListening(ctx, store.ChargeOtherListeningParams{
						Month: h.Month, ChargeID: h.ChargeID, ArtistID: h.ArtistID,
					})
					if err != nil {
						return err
					}
					for _, o := range others {
						weights = append(weights, Weight{o.ArtistID, o.Seconds})
					}
				}
				shares := Split(h.AmountCents, weights)
				if shares == nil {
					res.KeptBySiteCents += h.AmountCents
					continue
				}
				res.ReallocatedCents += h.AmountCents
				for _, sh := range shares {
					if sh.AmountCents == 0 {
						continue
					}
					out = append(out, store.InsertAllocationsParams{
						Month: h.Month, UserID: h.UserID, ArtistID: sh.ArtistID, ChargeID: h.ChargeID,
						Kind: "returned", Seconds: 0, AmountCents: sh.AmountCents, Status: "final",
					})
				}
			}
			if len(out) > 0 {
				if _, err := q.InsertAllocations(ctx, out); err != nil {
					return err
				}
			}
		}

		resolution, err := json.Marshal(map[string]any{"resolution": res})
		if err != nil {
			return err
		}
		now := m.now().UTC()
		if err := q.ResolveFlag(ctx, store.ResolveFlagParams{
			ID: flagID, Status: outcome, ReviewedBy: &reviewer, ReviewedAt: &now, Resolution: resolution,
		}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: reviewer, Actor: "admin", Action: "flag." + outcome,
			SubjectType: "fraud_flag", SubjectID: flagID.String(),
			Details: map[string]any{
				"month": formatMonth(flag.Month.Time), "reason": flag.Reason,
				"user_id": flag.UserID, "artist_id": flag.ArtistID, "resolution": res,
			},
		})
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (m *Module) handleResolveFlag(w http.ResponseWriter, r *http.Request) error {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return web.ErrNotFound
	}
	var body struct {
		Outcome string `json:"outcome"`
	}
	if err := web.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if _, err := m.ResolveFlag(r.Context(), id, web.IdentityFrom(r.Context()).UserID, body.Outcome); err != nil {
		return m.internal(r, err)
	}
	row, err := store.New(m.d.Pool).GetFlag(r.Context(), id)
	if err != nil {
		return m.internal(r, err)
	}
	web.WriteJSON(w, http.StatusOK, m.flagJSON(store.ListFlagsRow(row)))
	return nil
}
