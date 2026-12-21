package billing

import (
	"context"
	"errors"
	"time"
)

// ErrUnconfigured is returned by exported calls when there is no Stripe key.
var ErrUnconfigured = errors.New("billing: Stripe is not configured")

// ErrStripeNotFound is returned by a Stripe implementation when the object
// does not exist.
var ErrStripeNotFound = errors.New("billing: Stripe object not found")

// Stripe is every Stripe API call the package makes. The real implementation
// is in stripe_client.go; tests use a fake.
type Stripe interface {
	// CreateCustomer is idempotent per user (idempotency key from the user id).
	CreateCustomer(ctx context.Context, userID, email string) (customerID string, err error)
	CreateCheckoutSession(ctx context.Context, p CheckoutParams) (url string, err error)
	CreatePortalSession(ctx context.Context, customerID, returnURL string) (url string, err error)

	GetSubscription(ctx context.Context, id string) (*Subscription, error)
	// CancelSubscription ends a subscription now, with no final invoice and
	// no proration, and returns its state afterwards.
	CancelSubscription(ctx context.Context, id string) (*Subscription, error)
	// ListSubscriptions returns every subscription of a customer, any status.
	ListSubscriptions(ctx context.Context, customerID string) ([]Subscription, error)

	// ListPaidInvoices returns paid invoices created at or after since.
	ListPaidInvoices(ctx context.Context, since time.Time) ([]Invoice, error)
	// InvoiceCharge finds the charge that paid an invoice. chargeIDHint is the
	// charge id when the caller already knows it. It returns nil, nil when
	// the invoice was not paid by a charge.
	InvoiceCharge(ctx context.Context, invoiceID, chargeIDHint string) (*Charge, error)

	GetPrice(ctx context.Context, priceID string) (*Price, error)

	// CreateExpressAccount is idempotent per artist.
	CreateExpressAccount(ctx context.Context, artistID, email string) (accountID string, err error)
	GetAccount(ctx context.Context, accountID string) (*Account, error)
	CreateAccountLink(ctx context.Context, accountID, refreshURL, returnURL string) (url string, err error)

	CreateTransfer(ctx context.Context, p TransferParams) (transferID string, err error)
}

type CheckoutParams struct {
	CustomerID string
	UserID     string // client_reference_id and subscription metadata
	PriceID    string
	SuccessURL string
	CancelURL  string
}

type TransferParams struct {
	DestinationAccountID string
	AmountCents          int64
	Currency             string
	IdempotencyKey       string
	Description          string
}

// Subscription is the part of a Stripe subscription we keep.
type Subscription struct {
	ID                string
	CustomerID        string
	Status            string // Stripe's status, not ours
	PeriodStart       time.Time
	PeriodEnd         time.Time
	CancelAtPeriodEnd bool
	Created           time.Time
	UserID            string // metadata user_id set at checkout; may be empty
}

// Invoice is the part of a Stripe invoice we keep.
type Invoice struct {
	ID             string
	CustomerID     string
	SubscriptionID string
	Status         string
	AmountPaid     int64 // what was collected, tax included
	TaxCents       int64
	Currency       string
	PaidAt         time.Time // zero when unknown
	Created        time.Time
	ChargeID       string // only present on older API versions
}

// AmountExcludingTax is what the member paid without the tax part.
func (i Invoice) AmountExcludingTax() int64 {
	return max(i.AmountPaid-min(i.TaxCents, i.AmountPaid), 0)
}

type Charge struct {
	ID             string
	FeeCents       int64
	FeeKnown       bool // false until Stripe has written the balance transaction
	AmountRefunded int64
	Disputed       bool
}

type Price struct {
	UnitAmount int64
	Currency   string
}

type Account struct {
	ID               string
	PayoutsEnabled   bool
	DetailsSubmitted bool
}
