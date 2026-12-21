package billing

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/billing/store"
	"github.com/danotchuuy/radio/internal/web"
)

// Front-end paths Stripe sends the browser back to, under cfg.PublicBaseURL.
const (
	pathCheckoutSuccess = "/membership?checkout=success"
	pathCheckoutCancel  = "/membership?checkout=cancelled"
	pathPortalReturn    = "/membership"
	pathConnectReturn   = "/artist/payouts?connect=return"
	pathConnectRefresh  = "/artist/payouts?connect=refresh"
)

type urlResponse struct {
	URL string `json:"url"`
}

func (m *Module) handleCheckout(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	cfg := m.d.Cfg
	if cfg.StripePriceID == "" {
		return errUnconfigured
	}

	mem, err := m.q.GetMembershipByUser(ctx, id.UserID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		customerID, err := m.stripe.CreateCustomer(ctx, id.UserID.String(), id.Email)
		if err != nil {
			return err
		}
		// The only membership write outside the webhooks and the reconcile
		// job: an 'incomplete' row that remembers the customer id.
		if _, err := m.q.InsertMembershipIncomplete(ctx, store.InsertMembershipIncompleteParams{
			UserID: id.UserID, StripeCustomerID: customerID,
		}); err != nil {
			return err
		}
		if mem, err = m.q.GetMembershipByUser(ctx, id.UserID); err != nil {
			return err
		}
	case err != nil:
		return err
	}
	if mem.Status == statusActive || mem.Status == statusPastDue {
		return web.Err(http.StatusConflict, "conflict",
			"You already have a membership. Manage it from the billing portal.")
	}

	url, err := m.stripe.CreateCheckoutSession(ctx, CheckoutParams{
		CustomerID: mem.StripeCustomerID,
		UserID:     id.UserID.String(),
		PriceID:    cfg.StripePriceID,
		SuccessURL: cfg.PublicBaseURL + pathCheckoutSuccess,
		CancelURL:  cfg.PublicBaseURL + pathCheckoutCancel,
	})
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, urlResponse{URL: url})
	return nil
}

func (m *Module) handlePortal(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	mem, err := m.q.GetMembershipByUser(ctx, id.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.Err(http.StatusConflict, "conflict", "You do not have a membership yet.")
	}
	if err != nil {
		return err
	}
	url, err := m.stripe.CreatePortalSession(ctx, mem.StripeCustomerID, m.d.Cfg.PublicBaseURL+pathPortalReturn)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, urlResponse{URL: url})
	return nil
}

func (m *Module) handleConnectStart(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	artist, err := m.q.GetArtistConnect(ctx, id.ArtistID)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	accountID := ""
	if artist.StripeAccountID != nil {
		accountID = *artist.StripeAccountID
	}
	if accountID == "" {
		// Idempotent per artist at Stripe, so two racing requests get the
		// same account and the second UPDATE simply changes nothing.
		accountID, err = m.stripe.CreateExpressAccount(ctx, id.ArtistID.String(), id.Email)
		if err != nil {
			return err
		}
		if _, err := m.q.SetArtistStripeAccount(ctx, store.SetArtistStripeAccountParams{
			ID: id.ArtistID, StripeAccountID: &accountID,
		}); err != nil {
			return err
		}
		artist, err = m.q.GetArtistConnect(ctx, id.ArtistID)
		if err != nil {
			return err
		}
		accountID = *artist.StripeAccountID
	}
	base := m.d.Cfg.PublicBaseURL
	url, err := m.stripe.CreateAccountLink(ctx, accountID, base+pathConnectRefresh, base+pathConnectReturn)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, urlResponse{URL: url})
	return nil
}

type connectStatus struct {
	Connected        bool `json:"connected"`
	PayoutsEnabled   bool `json:"payoutsEnabled"`
	DetailsSubmitted bool `json:"detailsSubmitted"`
}

func (m *Module) handleConnectStatus(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	artist, err := m.q.GetArtistConnect(ctx, id.ArtistID)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if artist.StripeAccountID == nil {
		web.WriteJSON(w, http.StatusOK, connectStatus{})
		return nil
	}
	// details_submitted is not stored, so ask Stripe. This is also the page an
	// artist lands on after onboarding, usually before account.updated arrives,
	// so take the chance to bring payouts_enabled up to date.
	acct, err := m.stripe.GetAccount(ctx, *artist.StripeAccountID)
	if err != nil {
		m.d.Log.Warn("billing: cannot read the Connect account", "artist", id.ArtistID, "err", err)
		web.WriteJSON(w, http.StatusOK, connectStatus{
			Connected: true, PayoutsEnabled: artist.PayoutsEnabled, DetailsSubmitted: artist.PayoutsEnabled,
		})
		return nil
	}
	enabled := acct.PayoutsEnabled && acct.DetailsSubmitted
	if err := m.setPayoutsEnabled(ctx, m.d.Pool, acct.ID, enabled, "system", "status-check"); err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, connectStatus{
		Connected: true, PayoutsEnabled: enabled, DetailsSubmitted: acct.DetailsSubmitted,
	})
	return nil
}

// setPayoutsEnabled records Stripe's verification state for the artist that
// owns a Connect account, with an audit entry when it changes.
func (m *Module) setPayoutsEnabled(ctx context.Context, db store.DBTX, accountID string, enabled bool, actor, source string) error {
	ids, err := store.New(db).SetArtistPayoutsEnabledByAccount(ctx, store.SetArtistPayoutsEnabledByAccountParams{
		StripeAccountID: &accountID, PayoutsEnabled: enabled,
	})
	if err != nil {
		return err
	}
	for _, artistID := range ids {
		if err := audit.Write(ctx, db, audit.Entry{
			Actor: actor, Action: "artist.payouts_enabled", SubjectType: "artist", SubjectID: artistID.String(),
			Details: map[string]any{"enabled": enabled, "stripe_account_id": accountID, "source": source},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (m *Module) handleReconcile(w http.ResponseWriter, r *http.Request) error {
	if err := m.EnqueueReconcile(r.Context()); err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
	return nil
}
