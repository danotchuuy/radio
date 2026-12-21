package billing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/stripe/stripe-go/v86/webhook"

	"github.com/danotchuuy/radio/internal/billing/store"
	"github.com/danotchuuy/radio/internal/web"
)

const maxWebhookBody = 2 << 20

// event is the envelope of a Stripe webhook. The payload is decoded with our
// own small types instead of the SDK's, so an endpoint pinned to a different
// API version than the SDK still parses: both the current field layout and
// the older one are read.
type event struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Created int64  `json:"created"`
	Account string `json:"account"`
	Data    struct {
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

// ref is a Stripe "expandable" field: an id string or an object with an id.
type ref string

func (r *ref) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '{' {
		var o struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(b, &o); err != nil {
			return err
		}
		*r = ref(o.ID)
		return nil
	}
	var s *string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s != nil {
		*r = ref(*s)
	}
	return nil
}

type subscriptionPayload struct {
	ID       string            `json:"id"`
	Customer ref               `json:"customer"`
	Metadata map[string]string `json:"metadata"`
}

type checkoutSessionPayload struct {
	ID                string `json:"id"`
	Mode              string `json:"mode"`
	Customer          ref    `json:"customer"`
	Subscription      ref    `json:"subscription"`
	ClientReferenceID string `json:"client_reference_id"`
}

type invoicePayload struct {
	ID                string `json:"id"`
	Status            string `json:"status"`
	Customer          ref    `json:"customer"`
	Created           int64  `json:"created"`
	Currency          string `json:"currency"`
	AmountPaid        int64  `json:"amount_paid"`
	Total             int64  `json:"total"`
	TotalExcludingTax *int64 `json:"total_excluding_tax"`
	Tax               *int64 `json:"tax"` // older API versions
	TotalTaxes        []struct {
		Amount int64 `json:"amount"`
	} `json:"total_taxes"`
	StatusTransitions struct {
		PaidAt int64 `json:"paid_at"`
	} `json:"status_transitions"`
	Subscription ref `json:"subscription"` // older API versions
	Charge       ref `json:"charge"`       // older API versions
	Parent       struct {
		SubscriptionDetails struct {
			Subscription ref `json:"subscription"`
		} `json:"subscription_details"`
	} `json:"parent"`
}

func (p invoicePayload) invoice() Invoice {
	inv := Invoice{
		ID:             p.ID,
		CustomerID:     string(p.Customer),
		SubscriptionID: string(p.Parent.SubscriptionDetails.Subscription),
		Status:         p.Status,
		AmountPaid:     p.AmountPaid,
		Currency:       p.Currency,
		PaidAt:         unix(p.StatusTransitions.PaidAt),
		Created:        unix(p.Created),
		ChargeID:       string(p.Charge),
	}
	if inv.SubscriptionID == "" {
		inv.SubscriptionID = string(p.Subscription)
	}
	switch {
	case len(p.TotalTaxes) > 0:
		for _, t := range p.TotalTaxes {
			inv.TaxCents += t.Amount
		}
	case p.TotalExcludingTax != nil:
		inv.TaxCents = p.Total - *p.TotalExcludingTax
	case p.Tax != nil:
		inv.TaxCents = *p.Tax
	}
	return inv
}

type chargePayload struct {
	ID             string `json:"id"`
	AmountRefunded int64  `json:"amount_refunded"`
	Invoice        ref    `json:"invoice"` // older API versions
}

type disputePayload struct {
	ID     string `json:"id"`
	Charge ref    `json:"charge"`
	Status string `json:"status"`
}

type accountPayload struct {
	ID               string `json:"id"`
	PayoutsEnabled   bool   `json:"payouts_enabled"`
	DetailsSubmitted bool   `json:"details_submitted"`
}

// applyFunc is the database half of handling an event. It runs inside the
// transaction that records the event id.
type applyFunc func(ctx context.Context, tx pgx.Tx) error

func noop(context.Context, pgx.Tx) error { return nil }

func (m *Module) handleWebhook(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	secrets := webhookSecrets(m.d.Cfg.StripeWebhookSecret)
	if len(secrets) == 0 {
		return errUnconfigured
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		return web.Err(http.StatusBadRequest, "bad_request", "The request body could not be read.")
	}
	if !validSignature(body, r.Header.Get("Stripe-Signature"), secrets) {
		return web.Err(http.StatusBadRequest, "bad_signature", "The Stripe signature is not valid.")
	}
	var ev event
	if err := json.Unmarshal(body, &ev); err != nil || ev.ID == "" || ev.Type == "" {
		return web.Err(http.StatusBadRequest, "bad_request", "The event is not valid.")
	}

	handled, err := m.processEvent(ctx, ev)
	if err != nil {
		// A 500 makes Stripe deliver the event again later.
		m.d.Log.Error("billing: webhook failed", "event", ev.ID, "type", ev.Type, "err", err)
		return web.Err(http.StatusInternalServerError, "internal", "Something went wrong.")
	}
	web.WriteJSON(w, http.StatusOK, map[string]bool{"received": true, "duplicate": !handled})
	return nil
}

// webhookSecrets splits cfg.StripeWebhookSecret on commas: Stripe gives the
// account endpoint and the Connect endpoint (account.updated) separate
// signing secrets, and both post to the same route.
func webhookSecrets(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func validSignature(body []byte, header string, secrets []string) bool {
	if header == "" {
		return false
	}
	for _, s := range secrets {
		if webhook.ValidatePayload(body, header, s) == nil {
			return true
		}
	}
	return false
}

// processEvent handles one verified event exactly once. It reports false when
// the event had already been processed.
//
// Stripe is consulted first, outside the transaction; then one transaction
// inserts the event id, applies the change and stamps processed_at. A repeat
// delivery finds the id and does nothing. Two deliveries racing each other
// are serialised by the primary key: the second waits, then sees the conflict.
// Any error rolls everything back, event id included, so the retry starts clean.
func (m *Module) processEvent(ctx context.Context, ev event) (bool, error) {
	done, err := m.q.EventProcessed(ctx, ev.ID)
	if err != nil {
		return false, err
	}
	if done {
		return false, nil
	}
	apply, err := m.prepare(ctx, ev)
	if err != nil {
		return false, err
	}

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := store.New(tx)
	n, err := q.InsertEvent(ctx, store.InsertEventParams{ID: ev.ID, Type: ev.Type})
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	if err := apply(ctx, tx); err != nil {
		return false, err
	}
	if err := q.MarkEventProcessed(ctx, ev.ID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// prepare decodes the event, makes the Stripe calls it needs and returns the
// database change to apply.
func (m *Module) prepare(ctx context.Context, ev event) (applyFunc, error) {
	at := unix(ev.Created)
	if at.IsZero() {
		at = m.now().UTC()
	}
	source := ev.Type + " " + ev.ID
	raw := ev.Data.Object

	switch ev.Type {
	case "checkout.session.completed":
		var p checkoutSessionPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.Mode != "subscription" || p.Subscription == "" {
			return noop, nil
		}
		return m.prepareSubscription(ctx, string(p.Subscription), p.ClientReferenceID, source)

	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted",
		"customer.subscription.paused", "customer.subscription.resumed":
		var p subscriptionPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return m.prepareSubscription(ctx, p.ID, p.Metadata["user_id"], source)

	case "invoice.paid", "invoice.payment_succeeded":
		var p invoicePayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		inv := p.invoice()
		var charge *Charge
		if inv.AmountPaid > 0 {
			c, err := m.stripe.InvoiceCharge(ctx, inv.ID, inv.ChargeID)
			if err != nil {
				return nil, err
			}
			charge = c
		}
		// A paid invoice also means the subscription is in good standing;
		// refresh it in case its own event is late or lost.
		applySub := applyFunc(noop)
		if inv.SubscriptionID != "" {
			f, err := m.prepareSubscription(ctx, inv.SubscriptionID, "", source)
			if err != nil {
				return nil, err
			}
			applySub = f
		}
		return func(ctx context.Context, tx pgx.Tx) error {
			if _, err := m.recordCharge(ctx, tx, inv, charge, at); err != nil {
				return err
			}
			return applySub(ctx, tx)
		}, nil

	case "invoice.payment_failed":
		var p invoicePayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		inv := p.invoice()
		if inv.SubscriptionID == "" {
			return noop, nil
		}
		// Stripe has already moved the subscription to past_due; applying its
		// current state sets status past_due and grace_until = now + grace.
		// Reading the subscription instead of trusting the event keeps a
		// late-arriving failure from downgrading a membership that has since
		// been paid, and a failed first payment (subscription 'incomplete')
		// from granting a grace period.
		return m.prepareSubscription(ctx, inv.SubscriptionID, "", source)

	case "charge.refunded":
		var p chargePayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return func(ctx context.Context, tx pgx.Tx) error {
			return m.applyRefund(ctx, tx, p.ID, string(p.Invoice), p.AmountRefunded, at, ev.ID)
		}, nil

	case "charge.dispute.created", "charge.dispute.closed":
		var p disputePayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		disputed, action := true, "membership_charge.dispute_opened"
		if ev.Type == "charge.dispute.closed" {
			action = "membership_charge.dispute_closed"
			// Won (or an inquiry closed without a chargeback): the money
			// stayed. Lost: the charge stays flagged for reversal.
			disputed = !(p.Status == "won" || p.Status == "warning_closed" || p.Status == "prevented")
		}
		return func(ctx context.Context, tx pgx.Tx) error {
			return m.applyDispute(ctx, tx, string(p.Charge), disputed, action, p.ID, p.Status, ev.ID)
		}, nil

	case "account.updated":
		var p accountPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		enabled := p.PayoutsEnabled && p.DetailsSubmitted
		return func(ctx context.Context, tx pgx.Tx) error {
			return m.setPayoutsEnabled(ctx, tx, p.ID, enabled, "stripe", source)
		}, nil
	}
	// Other event types are recorded and acknowledged.
	return noop, nil
}

// prepareSubscription fetches a subscription's current state from Stripe and
// returns the change that applies it.
func (m *Module) prepareSubscription(ctx context.Context, subscriptionID, userHint, source string) (applyFunc, error) {
	sub, err := m.stripe.GetSubscription(ctx, subscriptionID)
	if errors.Is(err, ErrStripeNotFound) {
		m.d.Log.Warn("billing: event for a subscription Stripe does not have", "subscription", subscriptionID, "source", source)
		return noop, nil
	}
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := m.applySubscription(ctx, tx, *sub, userHint, "stripe", source)
		return err
	}, nil
}
