package billing

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/billing/store"
)

// receiptMaxAge: a charge older than this when we first record it (found by
// the reconcile job after an outage) gets no receipt email.
const receiptMaxAge = 3 * 24 * time.Hour

const (
	// How far back the reconcile job looks for paid invoices by default.
	defaultInvoiceLookback = 14 * 24 * time.Hour
	// Memberships without a subscription id are checked while this recent.
	pendingCheckoutWindow = 7 * 24 * time.Hour
)

// ReconcileArgs is the job that reconciles memberships and membership charges
// against Stripe: the failover step, and an hourly safety net for webhooks
// that never arrived. It is safe to run at any time and any number of times.
type ReconcileArgs struct {
	// LookbackHours overrides how far back paid invoices are checked.
	LookbackHours int `json:"lookback_hours,omitempty"`
}

func (ReconcileArgs) Kind() string { return "billing_reconcile" }

func (ReconcileArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3}
}

type reconcileWorker struct {
	river.WorkerDefaults[ReconcileArgs]
	m *Module
}

func (w *reconcileWorker) Timeout(*river.Job[ReconcileArgs]) time.Duration { return 30 * time.Minute }

func (w *reconcileWorker) Work(ctx context.Context, job *river.Job[ReconcileArgs]) error {
	lookback := time.Duration(job.Args.LookbackHours) * time.Hour
	res, err := w.m.Reconcile(ctx, lookback)
	if err != nil {
		return err
	}
	if res.Errors > 0 {
		return errors.New("billing: reconcile finished with errors, see the log")
	}
	return nil
}

// ReconcileResult counts what a reconcile run did.
type ReconcileResult struct {
	MembershipsChecked int
	MembershipsFixed   int
	InvoicesChecked    int
	ChargesInserted    int
	ChargesUpdated     int
	Errors             int // per-item failures; the run carries on past them
}

// EnqueueReconcile queues a reconcile run now.
func (m *Module) EnqueueReconcile(ctx context.Context) error {
	if m.stripe == nil {
		return ErrUnconfigured
	}
	if m.d.River == nil {
		return errors.New("billing: job queue is not running")
	}
	_, err := m.d.River.Insert(ctx, ReconcileArgs{}, nil)
	return err
}

// Reconcile corrects memberships from Stripe's current subscriptions and
// inserts membership charges for recent paid invoices that have no row. A
// lookback of zero means the default. Without a Stripe key it does nothing.
func (m *Module) Reconcile(ctx context.Context, lookback time.Duration) (ReconcileResult, error) {
	var res ReconcileResult
	if m.stripe == nil {
		return res, nil
	}
	if lookback <= 0 {
		lookback = defaultInvoiceLookback
	}
	now := m.now()

	// 1. Memberships that have a subscription.
	rows, err := m.q.ListMembershipsWithSubscription(ctx)
	if err != nil {
		return res, err
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		res.MembershipsChecked++
		sub, err := m.stripe.GetSubscription(ctx, *row.StripeSubscriptionID)
		if errors.Is(err, ErrStripeNotFound) {
			m.d.Log.Warn("billing: reconcile found a subscription Stripe does not have", "subscription", *row.StripeSubscriptionID)
			continue
		}
		if err != nil {
			res.Errors++
			m.d.Log.Error("billing: reconcile cannot read the subscription", "subscription", *row.StripeSubscriptionID, "err", err)
			continue
		}
		m.reconcileSubscription(ctx, *sub, &res)
	}

	// 2. Recent checkouts whose completion we never heard about.
	pending, err := m.q.ListPendingMembershipsWithoutSubscription(ctx, now.Add(-pendingCheckoutWindow))
	if err != nil {
		return res, err
	}
	for _, row := range pending {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		res.MembershipsChecked++
		subs, err := m.stripe.ListSubscriptions(ctx, row.StripeCustomerID)
		if err != nil {
			res.Errors++
			m.d.Log.Error("billing: reconcile cannot list subscriptions", "customer", row.StripeCustomerID, "err", err)
			continue
		}
		if sub, ok := bestSubscription(subs); ok {
			m.reconcileSubscription(ctx, sub, &res)
		}
	}

	// 3. Paid invoices without a membership charge.
	invoices, err := m.stripe.ListPaidInvoices(ctx, now.Add(-lookback))
	if err != nil {
		return res, err
	}
	for _, inv := range invoices {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		res.InvoicesChecked++
		if inv.AmountPaid <= 0 {
			continue
		}
		_, err := m.q.GetChargeByInvoice(ctx, inv.ID)
		if err == nil {
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return res, err
		}
		charge, err := m.stripe.InvoiceCharge(ctx, inv.ID, inv.ChargeID)
		if err != nil {
			res.Errors++
			m.d.Log.Error("billing: reconcile cannot read the charge", "invoice", inv.ID, "err", err)
			continue
		}
		var inserted bool
		err = pgx.BeginFunc(ctx, m.d.Pool, func(tx pgx.Tx) error {
			var err error
			inserted, err = m.recordCharge(ctx, tx, inv, charge, inv.Created)
			return err
		})
		if err != nil {
			res.Errors++
			m.d.Log.Error("billing: reconcile cannot record the charge", "invoice", inv.ID, "err", err)
			continue
		}
		if inserted {
			res.ChargesInserted++
		}
	}

	// 4. Fees still estimated, in months that have not closed.
	n, err := m.BackfillFees(ctx, time.Time{})
	res.ChargesUpdated += n
	if err != nil {
		res.Errors++
		m.d.Log.Error("billing: reconcile cannot backfill fees", "err", err)
	}

	m.d.Log.Info("billing: reconcile finished", "memberships", res.MembershipsChecked, "fixed", res.MembershipsFixed,
		"invoices", res.InvoicesChecked, "charges_inserted", res.ChargesInserted, "charges_updated", res.ChargesUpdated,
		"errors", res.Errors)
	return res, nil
}

func (m *Module) reconcileSubscription(ctx context.Context, sub Subscription, res *ReconcileResult) {
	var changed bool
	err := pgx.BeginFunc(ctx, m.d.Pool, func(tx pgx.Tx) error {
		var err error
		changed, err = m.applySubscription(ctx, tx, sub, "", "system", "reconcile")
		return err
	})
	if err != nil {
		res.Errors++
		m.d.Log.Error("billing: reconcile cannot update the membership", "subscription", sub.ID, "err", err)
		return
	}
	if changed {
		res.MembershipsFixed++
	}
}

// bestSubscription picks the subscription that should back a membership: a
// live one before a finished one, then the newest.
func bestSubscription(subs []Subscription) (Subscription, bool) {
	if len(subs) == 0 {
		return Subscription{}, false
	}
	sort.SliceStable(subs, func(i, j int) bool {
		li, lj := live(mapStatus(subs[i].Status)), live(mapStatus(subs[j].Status))
		if li != lj {
			return li
		}
		return subs[i].Created.After(subs[j].Created)
	})
	return subs[0], true
}

// FeeBackfillArgs replaces an estimated processing fee with Stripe's real one
// once the charge's balance transaction exists.
type FeeBackfillArgs struct {
	InvoiceID string `json:"invoice_id"`
}

func (FeeBackfillArgs) Kind() string { return "billing_fee_backfill" }

type feeBackfillWorker struct {
	river.WorkerDefaults[FeeBackfillArgs]
	m *Module
}

var errFeePending = errors.New("billing: Stripe has not written the fee yet")

func (w *feeBackfillWorker) Work(ctx context.Context, job *river.Job[FeeBackfillArgs]) error {
	if w.m.stripe == nil {
		return nil
	}
	existing, err := w.m.q.GetChargeByInvoice(ctx, job.Args.InvoiceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !existing.ProcessingFeeEstimated {
		return nil
	}
	hint := ""
	if existing.StripeChargeID != nil {
		hint = *existing.StripeChargeID
	}
	_, err = w.m.backfillFee(ctx, job.Args.InvoiceID, hint)
	return err // errFeePending makes River try again later
}

// backfillFee writes the charge id and real fee for one invoice's row. Rows
// of a closed month are left alone: their fee has already been allocated.
func (m *Module) backfillFee(ctx context.Context, invoiceID, chargeIDHint string) (int, error) {
	charge, err := m.stripe.InvoiceCharge(ctx, invoiceID, chargeIDHint)
	if err != nil {
		return 0, err
	}
	if charge == nil {
		return 0, nil
	}
	if !charge.FeeKnown {
		// Keep the estimate but remember the charge, so refunds can find the row.
		if err := m.q.SetChargeStripeID(ctx, store.SetChargeStripeIDParams{
			StripeInvoiceID: invoiceID, StripeChargeID: &charge.ID,
		}); err != nil {
			return 0, err
		}
		return 0, errFeePending
	}
	n, err := m.q.UpdateChargeFee(ctx, store.UpdateChargeFeeParams{
		StripeInvoiceID: invoiceID, StripeChargeID: &charge.ID, ProcessingFeeCents: charge.FeeCents,
	})
	return int(n), err
}

// BackfillFees asks Stripe for the real fee of every membership charge made at
// or after since that still holds an estimate (processing_fee_estimated) and
// whose month has not closed. It returns how many rows changed. The payout run can call it
// before closing a month. Without a Stripe key it does nothing.
func (m *Module) BackfillFees(ctx context.Context, since time.Time) (int, error) {
	if m.stripe == nil {
		return 0, nil
	}
	rows, err := m.q.ListEstimatedChargesSince(ctx, since)
	if err != nil {
		return 0, err
	}
	changed := 0
	var firstErr error
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		hint := ""
		if row.StripeChargeID != nil {
			hint = *row.StripeChargeID
		}
		n, err := m.backfillFee(ctx, row.StripeInvoiceID, hint)
		changed += n
		if err != nil && !errors.Is(err, errFeePending) && firstErr == nil {
			firstErr = err
		}
	}
	return changed, firstErr
}

// ReceiptArgs sends the receipt email for one newly recorded membership charge.
type ReceiptArgs struct {
	InvoiceID       string `json:"invoice_id"`
	AmountPaidCents int64  `json:"amount_paid_cents"` // collected, tax included
	Currency        string `json:"currency"`
}

func (ReceiptArgs) Kind() string { return "billing_receipt" }

func (ReceiptArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 8} }

type receiptWorker struct {
	river.WorkerDefaults[ReceiptArgs]
	m *Module
}

func (w *receiptWorker) Work(ctx context.Context, job *river.Job[ReceiptArgs]) error {
	n := w.m.getNotifier()
	if n == nil {
		return nil
	}
	row, err := w.m.q.GetChargeByInvoice(ctx, job.Args.InvoiceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	amount, currency := job.Args.AmountPaidCents, job.Args.Currency
	if amount <= 0 {
		amount = row.AmountCents
	}
	if currency == "" {
		_, currency, _ = w.m.MembershipPrice(ctx)
	}
	return n.MembershipReceipt(ctx, row.UserID, amount, currency, row.ChargedAt, row.StripeInvoiceID)
}

// CancelMembershipForUser ends a user's membership now, for account deletion:
// every subscription of the user's Stripe customer that could still charge is
// cancelled immediately (no final invoice, no proration), then the membership
// row is brought in line with the result, as the reconcile job would, and the
// change is audited. A user without a membership row, or a site without
// Stripe, is a nil no-op. A Stripe failure is returned and nothing local is
// changed for the subscription that failed; calling again is safe.
func (m *Module) CancelMembershipForUser(ctx context.Context, userID uuid.UUID) error {
	if m.stripe == nil {
		return nil
	}
	mem, err := m.q.GetMembershipByUser(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Ask Stripe rather than trust our row: a checkout may have completed
	// without us hearing of it, and that subscription would go on charging.
	subs, err := m.stripe.ListSubscriptions(ctx, mem.StripeCustomerID)
	if err != nil {
		return fmt.Errorf("billing: list subscriptions: %w", err)
	}
	final := make([]Subscription, 0, len(subs))
	for _, sub := range subs {
		switch sub.Status {
		case "canceled", "incomplete_expired":
			final = append(final, sub)
			continue
		}
		after, err := m.stripe.CancelSubscription(ctx, sub.ID)
		if errors.Is(err, ErrStripeNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("billing: cancel subscription %s: %w", sub.ID, err)
		}
		final = append(final, *after)
	}
	if len(final) == 0 {
		return nil
	}
	// Apply the state of the subscription the row points at, or else the
	// most relevant one.
	chosen, _ := bestSubscription(append([]Subscription(nil), final...))
	if mem.StripeSubscriptionID != nil {
		for _, sub := range final {
			if sub.ID == *mem.StripeSubscriptionID {
				chosen = sub
			}
		}
	}
	return pgx.BeginFunc(ctx, m.d.Pool, func(tx pgx.Tx) error {
		_, err := m.applySubscription(ctx, tx, chosen, "", "system", "account-deletion")
		return err
	})
}
