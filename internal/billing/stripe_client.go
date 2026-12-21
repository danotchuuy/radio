package billing

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/stripe/stripe-go/v86"
)

// stripeClient is the real Stripe implementation.
type stripeClient struct {
	c *stripe.Client
}

// NewStripeClient returns the Stripe implementation that talks to the API.
func NewStripeClient(secretKey string, opts ...stripe.ClientOption) Stripe {
	return &stripeClient{c: stripe.NewClient(secretKey, opts...)}
}

func wrapStripeErr(err error) error {
	var se *stripe.Error
	if errors.As(err, &se) && (se.HTTPStatusCode == http.StatusNotFound || se.Code == stripe.ErrorCodeResourceMissing) {
		return errors.Join(ErrStripeNotFound, err)
	}
	return err
}

func unix(ts int64) time.Time {
	if ts == 0 {
		return time.Time{}
	}
	return time.Unix(ts, 0).UTC()
}

func (s *stripeClient) CreateCustomer(ctx context.Context, userID, email string) (string, error) {
	p := &stripe.CustomerCreateParams{
		Metadata: map[string]string{"user_id": userID},
	}
	if email != "" {
		p.Email = stripe.String(email)
	}
	p.SetIdempotencyKey("customer-" + userID)
	c, err := s.c.V1Customers.Create(ctx, p)
	if err != nil {
		return "", wrapStripeErr(err)
	}
	return c.ID, nil
}

func (s *stripeClient) CreateCheckoutSession(ctx context.Context, cp CheckoutParams) (string, error) {
	p := &stripe.CheckoutSessionCreateParams{
		Mode:              stripe.String(string(stripe.CheckoutSessionModeSubscription)),
		Customer:          stripe.String(cp.CustomerID),
		ClientReferenceID: stripe.String(cp.UserID),
		SuccessURL:        stripe.String(cp.SuccessURL),
		CancelURL:         stripe.String(cp.CancelURL),
		LineItems: []*stripe.CheckoutSessionCreateLineItemParams{
			{Price: stripe.String(cp.PriceID), Quantity: stripe.Int64(1)},
		},
		SubscriptionData: &stripe.CheckoutSessionCreateSubscriptionDataParams{
			Metadata: map[string]string{"user_id": cp.UserID},
		},
	}
	sess, err := s.c.V1CheckoutSessions.Create(ctx, p)
	if err != nil {
		return "", wrapStripeErr(err)
	}
	return sess.URL, nil
}

func (s *stripeClient) CreatePortalSession(ctx context.Context, customerID, returnURL string) (string, error) {
	sess, err := s.c.V1BillingPortalSessions.Create(ctx, &stripe.BillingPortalSessionCreateParams{
		Customer:  stripe.String(customerID),
		ReturnURL: stripe.String(returnURL),
	})
	if err != nil {
		return "", wrapStripeErr(err)
	}
	return sess.URL, nil
}

func subscriptionFromSDK(sub *stripe.Subscription) Subscription {
	out := Subscription{
		ID:                sub.ID,
		Status:            string(sub.Status),
		CancelAtPeriodEnd: sub.CancelAtPeriodEnd || (sub.CancelAt != 0 && sub.Status != stripe.SubscriptionStatusCanceled),
		Created:           unix(sub.Created),
		UserID:            sub.Metadata["user_id"],
	}
	if sub.Customer != nil {
		out.CustomerID = sub.Customer.ID
	}
	// The billing period lives on the subscription items in current API versions.
	if sub.Items != nil {
		for _, it := range sub.Items.Data {
			if it == nil {
				continue
			}
			if st := unix(it.CurrentPeriodStart); out.PeriodStart.IsZero() || (!st.IsZero() && st.Before(out.PeriodStart)) {
				out.PeriodStart = st
			}
			if en := unix(it.CurrentPeriodEnd); en.After(out.PeriodEnd) {
				out.PeriodEnd = en
			}
		}
	}
	return out
}

func (s *stripeClient) GetSubscription(ctx context.Context, id string) (*Subscription, error) {
	sub, err := s.c.V1Subscriptions.Retrieve(ctx, id, nil)
	if err != nil {
		return nil, wrapStripeErr(err)
	}
	out := subscriptionFromSDK(sub)
	return &out, nil
}

func (s *stripeClient) CancelSubscription(ctx context.Context, id string) (*Subscription, error) {
	sub, err := s.c.V1Subscriptions.Cancel(ctx, id, &stripe.SubscriptionCancelParams{
		InvoiceNow: stripe.Bool(false),
		Prorate:    stripe.Bool(false),
	})
	if err != nil {
		return nil, wrapStripeErr(err)
	}
	out := subscriptionFromSDK(sub)
	return &out, nil
}

func (s *stripeClient) ListSubscriptions(ctx context.Context, customerID string) ([]Subscription, error) {
	p := &stripe.SubscriptionListParams{
		Customer: stripe.String(customerID),
		Status:   stripe.String("all"),
	}
	p.Limit = stripe.Int64(100)
	var out []Subscription
	for sub, err := range s.c.V1Subscriptions.List(ctx, p).All(ctx) {
		if err != nil {
			return nil, wrapStripeErr(err)
		}
		out = append(out, subscriptionFromSDK(sub))
	}
	return out, nil
}

func invoiceFromSDK(inv *stripe.Invoice) Invoice {
	out := Invoice{
		ID:         inv.ID,
		Status:     string(inv.Status),
		AmountPaid: inv.AmountPaid,
		Currency:   string(inv.Currency),
		Created:    unix(inv.Created),
	}
	if inv.Customer != nil {
		out.CustomerID = inv.Customer.ID
	}
	if inv.Parent != nil && inv.Parent.SubscriptionDetails != nil && inv.Parent.SubscriptionDetails.Subscription != nil {
		out.SubscriptionID = inv.Parent.SubscriptionDetails.Subscription.ID
	}
	if inv.StatusTransitions != nil {
		out.PaidAt = unix(inv.StatusTransitions.PaidAt)
	}
	for _, t := range inv.TotalTaxes {
		if t != nil {
			out.TaxCents += t.Amount
		}
	}
	return out
}

func (s *stripeClient) ListPaidInvoices(ctx context.Context, since time.Time) ([]Invoice, error) {
	p := &stripe.InvoiceListParams{
		Status:       stripe.String(string(stripe.InvoiceStatusPaid)),
		CreatedRange: &stripe.RangeQueryParams{GreaterThanOrEqual: since.Unix()},
	}
	p.Limit = stripe.Int64(100)
	var out []Invoice
	for inv, err := range s.c.V1Invoices.List(ctx, p).All(ctx) {
		if err != nil {
			return nil, wrapStripeErr(err)
		}
		out = append(out, invoiceFromSDK(inv))
	}
	return out, nil
}

func (s *stripeClient) InvoiceCharge(ctx context.Context, invoiceID, chargeIDHint string) (*Charge, error) {
	chargeID := chargeIDHint
	if chargeID == "" {
		// Invoices no longer carry a charge id: walk invoice -> payment ->
		// payment intent -> latest charge.
		p := &stripe.InvoicePaymentListParams{
			Invoice: stripe.String(invoiceID),
			Status:  stripe.String("paid"),
		}
		p.AddExpand("data.payment.payment_intent")
		for ip, err := range s.c.V1InvoicePayments.List(ctx, p).All(ctx) {
			if err != nil {
				return nil, wrapStripeErr(err)
			}
			if ip == nil || ip.Payment == nil {
				continue
			}
			switch {
			case ip.Payment.Charge != nil && ip.Payment.Charge.ID != "":
				chargeID = ip.Payment.Charge.ID
			case ip.Payment.PaymentIntent != nil && ip.Payment.PaymentIntent.LatestCharge != nil:
				chargeID = ip.Payment.PaymentIntent.LatestCharge.ID
			}
			if chargeID != "" {
				break
			}
		}
	}
	if chargeID == "" {
		return nil, nil
	}
	p := &stripe.ChargeRetrieveParams{}
	p.AddExpand("balance_transaction")
	ch, err := s.c.V1Charges.Retrieve(ctx, chargeID, p)
	if err != nil {
		return nil, wrapStripeErr(err)
	}
	out := &Charge{ID: ch.ID, AmountRefunded: ch.AmountRefunded, Disputed: ch.Disputed}
	if ch.BalanceTransaction != nil && ch.BalanceTransaction.ID != "" {
		out.FeeCents = ch.BalanceTransaction.Fee
		out.FeeKnown = true
	}
	return out, nil
}

func (s *stripeClient) GetPrice(ctx context.Context, priceID string) (*Price, error) {
	p, err := s.c.V1Prices.Retrieve(ctx, priceID, nil)
	if err != nil {
		return nil, wrapStripeErr(err)
	}
	return &Price{UnitAmount: p.UnitAmount, Currency: string(p.Currency)}, nil
}

func (s *stripeClient) CreateExpressAccount(ctx context.Context, artistID, email string) (string, error) {
	p := &stripe.AccountCreateParams{
		Type: stripe.String(string(stripe.AccountTypeExpress)),
		Capabilities: &stripe.AccountCreateCapabilitiesParams{
			Transfers: &stripe.AccountCreateCapabilitiesTransfersParams{Requested: stripe.Bool(true)},
		},
		Metadata: map[string]string{"artist_id": artistID},
	}
	if email != "" {
		p.Email = stripe.String(email)
	}
	p.SetIdempotencyKey("connect-account-" + artistID)
	a, err := s.c.V1Accounts.Create(ctx, p)
	if err != nil {
		return "", wrapStripeErr(err)
	}
	return a.ID, nil
}

func (s *stripeClient) GetAccount(ctx context.Context, accountID string) (*Account, error) {
	a, err := s.c.V1Accounts.GetByID(ctx, accountID, nil)
	if err != nil {
		return nil, wrapStripeErr(err)
	}
	return &Account{ID: a.ID, PayoutsEnabled: a.PayoutsEnabled, DetailsSubmitted: a.DetailsSubmitted}, nil
}

func (s *stripeClient) CreateAccountLink(ctx context.Context, accountID, refreshURL, returnURL string) (string, error) {
	l, err := s.c.V1AccountLinks.Create(ctx, &stripe.AccountLinkCreateParams{
		Account:    stripe.String(accountID),
		RefreshURL: stripe.String(refreshURL),
		ReturnURL:  stripe.String(returnURL),
		Type:       stripe.String("account_onboarding"),
	})
	if err != nil {
		return "", wrapStripeErr(err)
	}
	return l.URL, nil
}

func (s *stripeClient) CreateTransfer(ctx context.Context, tp TransferParams) (string, error) {
	p := &stripe.TransferCreateParams{
		Amount:      stripe.Int64(tp.AmountCents),
		Currency:    stripe.String(tp.Currency),
		Destination: stripe.String(tp.DestinationAccountID),
	}
	if tp.Description != "" {
		p.Description = stripe.String(tp.Description)
	}
	p.SetIdempotencyKey(tp.IdempotencyKey)
	t, err := s.c.V1Transfers.Create(ctx, p)
	if err != nil {
		return "", wrapStripeErr(err)
	}
	return t.ID, nil
}
