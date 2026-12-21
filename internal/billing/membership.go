package billing

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/billing/store"
)

// Our four membership statuses.
const (
	statusIncomplete = "incomplete"
	statusActive     = "active"
	statusPastDue    = "past_due"
	statusCanceled   = "canceled"
)

// mapStatus folds Stripe's subscription statuses onto ours.
//
//	trialing            -> active     (access during a trial)
//	unpaid              -> past_due   (retries exhausted; the grace period is not renewed)
//	incomplete_expired  -> canceled   (first payment never succeeded)
//	paused              -> canceled   (no access until resumed)
func mapStatus(stripeStatus string) string {
	switch stripeStatus {
	case "active", "trialing":
		return statusActive
	case "past_due", "unpaid":
		return statusPastDue
	case "incomplete":
		return statusIncomplete
	default: // canceled, incomplete_expired, paused and anything new
		return statusCanceled
	}
}

func live(status string) bool { return status == statusActive || status == statusPastDue }

// monthOf is the first day of the UTC month containing t.
func monthOf(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// estimateFee is used until Stripe has written the balance transaction:
// 2.9% + 30 of the amount collected.
func estimateFee(amountPaid int64) int64 {
	if amountPaid <= 0 {
		return 0
	}
	return int64(math.Round(float64(amountPaid)*0.029)) + 30
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// applySubscription brings the membership of sub's customer in line with sub,
// which must be Stripe's current state of the subscription (fetched, not taken
// from an event payload, so that events arriving out of order cannot move the
// row backwards). userHint is the user id when the caller knows it and lets a
// missing row be created. It reports whether the row changed.
func (m *Module) applySubscription(ctx context.Context, tx pgx.Tx, sub Subscription, userHint, actor, source string) (bool, error) {
	q := store.New(tx)
	mem, err := q.GetMembershipByCustomerForUpdate(ctx, sub.CustomerID)
	if errors.Is(err, pgx.ErrNoRows) {
		if userHint == "" {
			userHint = sub.UserID
		}
		userID, perr := uuid.Parse(userHint)
		if perr != nil {
			m.d.Log.Warn("billing: subscription for an unknown customer", "customer", sub.CustomerID, "subscription", sub.ID)
			return false, nil
		}
		// A savepoint, so that a user id Stripe holds but we no longer do
		// (foreign key failure) does not poison the transaction.
		sp, serr := tx.Begin(ctx)
		if serr != nil {
			return false, serr
		}
		n, serr := store.New(sp).InsertMembershipIncomplete(ctx, store.InsertMembershipIncompleteParams{
			UserID: userID, StripeCustomerID: sub.CustomerID,
		})
		if serr != nil || n == 0 {
			_ = sp.Rollback(ctx)
			m.d.Log.Warn("billing: cannot create the membership for a subscription",
				"customer", sub.CustomerID, "subscription", sub.ID, "user", userID, "err", serr)
			return false, nil
		}
		if serr := sp.Commit(ctx); serr != nil {
			return false, serr
		}
		mem, err = q.GetMembershipByCustomerForUpdate(ctx, sub.CustomerID)
	}
	if err != nil {
		return false, err
	}

	newStatus := mapStatus(sub.Status)
	if mem.StripeSubscriptionID != nil && *mem.StripeSubscriptionID != sub.ID {
		// A different subscription of the same customer. It replaces the one
		// we hold only when ours is finished and the new one is live (the
		// member subscribed again). An old subscription never displaces the
		// current one.
		if live(mem.Status) || !live(newStatus) {
			return false, nil
		}
	}

	now := m.now()
	grace := mem.GraceUntil
	switch newStatus {
	case statusPastDue:
		// The grace period starts when the membership first falls behind and
		// is not extended by later failed retries.
		if mem.Status != statusPastDue && sub.Status != "unpaid" {
			grace = timePtr(now.Add(m.d.Cfg.GracePeriod))
		}
	default:
		grace = nil
	}

	periodStart, periodEnd := timePtr(sub.PeriodStart), timePtr(sub.PeriodEnd)
	if periodStart == nil {
		periodStart = mem.CurrentPeriodStart
	}
	if periodEnd == nil {
		periodEnd = mem.CurrentPeriodEnd
	}
	cancelAtEnd := sub.CancelAtPeriodEnd && newStatus != statusCanceled

	same := mem.StripeSubscriptionID != nil && *mem.StripeSubscriptionID == sub.ID &&
		mem.Status == newStatus &&
		eqTime(mem.CurrentPeriodStart, periodStart) && eqTime(mem.CurrentPeriodEnd, periodEnd) &&
		eqTime(mem.GraceUntil, grace) && mem.CancelAtPeriodEnd == cancelAtEnd
	if same {
		return false, nil
	}
	if err := q.UpdateMembership(ctx, store.UpdateMembershipParams{
		ID:                   mem.ID,
		StripeSubscriptionID: &sub.ID,
		Status:               newStatus,
		CurrentPeriodStart:   periodStart,
		CurrentPeriodEnd:     periodEnd,
		GraceUntil:           grace,
		CancelAtPeriodEnd:    cancelAtEnd,
	}); err != nil {
		return false, err
	}
	if mem.Status != newStatus {
		if err := audit.Write(ctx, tx, audit.Entry{
			Actor: actor, Action: "membership.status", SubjectType: "membership", SubjectID: mem.ID.String(),
			Details: map[string]any{
				"user_id": mem.UserID, "from": mem.Status, "to": newStatus,
				"stripe_status": sub.Status, "stripe_subscription_id": sub.ID, "source": source,
			},
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

func eqTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// recordCharge inserts the membership_charges row for a paid invoice, once.
// charge may be nil when the charge could not be found yet. It reports
// whether a row was inserted.
func (m *Module) recordCharge(ctx context.Context, tx pgx.Tx, inv Invoice, charge *Charge, fallbackPaidAt time.Time) (bool, error) {
	if inv.AmountPaid <= 0 {
		return false, nil // nothing was collected (trial, full discount, credit)
	}
	q := store.New(tx)
	mem, err := q.GetMembershipByCustomer(ctx, inv.CustomerID)
	if errors.Is(err, pgx.ErrNoRows) {
		m.d.Log.Warn("billing: paid invoice for an unknown customer", "customer", inv.CustomerID, "invoice", inv.ID)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	chargedAt := inv.PaidAt
	if chargedAt.IsZero() {
		chargedAt = fallbackPaidAt
	}
	chargedAt = chargedAt.UTC()

	p := store.InsertChargeParams{
		UserID:             mem.UserID,
		StripeInvoiceID:    inv.ID,
		AmountCents:        inv.AmountExcludingTax(),
		ProcessingFeeCents: estimateFee(inv.AmountPaid),
		ChargedAt:          chargedAt,
		Month:              pgtype.Date{Time: monthOf(chargedAt), Valid: true},
	}
	estimated := true
	if charge != nil {
		p.StripeChargeID = &charge.ID
		if charge.FeeKnown {
			p.ProcessingFeeCents, estimated = charge.FeeCents, false
		}
		// The refund or dispute event may have arrived before this one.
		if charge.AmountRefunded > 0 {
			p.RefundedCents, p.RefundedAt = charge.AmountRefunded, timePtr(m.now())
		}
		p.Disputed = charge.Disputed
	}
	p.ProcessingFeeEstimated = estimated
	n, err := q.InsertCharge(ctx, p)
	if err != nil || n == 0 {
		return false, err
	}
	if estimated {
		// Stripe writes the balance transaction shortly after the charge.
		if err := m.enqueue(ctx, tx, FeeBackfillArgs{InvoiceID: inv.ID}, &river.InsertOpts{
			ScheduledAt: m.now().Add(10 * time.Minute),
			MaxAttempts: 10,
		}); err != nil {
			return false, err
		}
	}
	// The receipt goes out from a job, after this transaction commits, so a
	// mail failure retries on its own. Charges found late by the reconcile
	// job send nothing: a receipt days after the fact only confuses.
	if m.now().Sub(chargedAt) <= receiptMaxAge {
		if err := m.enqueue(ctx, tx, ReceiptArgs{
			InvoiceID: inv.ID, AmountPaidCents: inv.AmountPaid, Currency: inv.Currency,
		}, nil); err != nil {
			return false, err
		}
	}
	return true, nil
}

// lockCharge finds the membership charge for a Stripe charge, by charge id or,
// when the payload names it, by invoice id.
func lockCharge(ctx context.Context, q *store.Queries, chargeID, invoiceID string) (store.MembershipCharge, bool, error) {
	if chargeID != "" {
		row, err := q.GetChargeByStripeChargeForUpdate(ctx, &chargeID)
		if err == nil {
			return row, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return row, false, err
		}
	}
	if invoiceID != "" {
		row, err := q.GetChargeByInvoiceForUpdate(ctx, invoiceID)
		if err == nil {
			return row, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return row, false, err
		}
	}
	return store.MembershipCharge{}, false, nil
}

// applyRefund records the refunded total of a charge. The payouts package
// reverses the allocations in a later run.
func (m *Module) applyRefund(ctx context.Context, tx pgx.Tx, chargeID, invoiceID string, amountRefunded int64, at time.Time, eventID string) error {
	q := store.New(tx)
	row, ok, err := lockCharge(ctx, q, chargeID, invoiceID)
	if err != nil {
		return err
	}
	if !ok {
		m.d.Log.Info("billing: refund for a charge that is not a membership charge", "charge", chargeID)
		return nil
	}
	if row.RefundedCents == amountRefunded {
		return nil
	}
	refundedAt := row.RefundedAt
	if refundedAt == nil {
		refundedAt = timePtr(at.UTC())
	}
	if err := q.UpdateChargeRefund(ctx, store.UpdateChargeRefundParams{
		ID: row.ID, RefundedCents: amountRefunded, RefundedAt: refundedAt,
	}); err != nil {
		return err
	}
	return audit.Write(ctx, tx, audit.Entry{
		Actor: "stripe", Action: "membership_charge.refunded", SubjectType: "membership_charge", SubjectID: row.ID.String(),
		Details: map[string]any{
			"user_id": row.UserID, "stripe_charge_id": chargeID, "stripe_invoice_id": row.StripeInvoiceID,
			"refunded_cents": amountRefunded, "previous_refunded_cents": row.RefundedCents,
			"amount_cents": row.AmountCents, "event": eventID,
		},
	})
}

// applyDispute sets or clears the disputed flag of a charge.
func (m *Module) applyDispute(ctx context.Context, tx pgx.Tx, chargeID string, disputed bool, action, disputeID, disputeStatus, eventID string) error {
	q := store.New(tx)
	row, ok, err := lockCharge(ctx, q, chargeID, "")
	if err != nil {
		return err
	}
	if !ok {
		m.d.Log.Info("billing: dispute for a charge that is not a membership charge", "charge", chargeID)
		return nil
	}
	if row.Disputed != disputed {
		if err := q.UpdateChargeDisputed(ctx, store.UpdateChargeDisputedParams{ID: row.ID, Disputed: disputed}); err != nil {
			return err
		}
	}
	return audit.Write(ctx, tx, audit.Entry{
		Actor: "stripe", Action: action, SubjectType: "membership_charge", SubjectID: row.ID.String(),
		Details: map[string]any{
			"user_id": row.UserID, "stripe_charge_id": chargeID, "stripe_invoice_id": row.StripeInvoiceID,
			"dispute": disputeID, "dispute_status": disputeStatus, "disputed": disputed, "event": eventID,
		},
	})
}
