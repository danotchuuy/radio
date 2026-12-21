// Package billing owns everything that talks to Stripe: membership checkout
// and the customer portal, the webhook that keeps memberships and membership
// charges in step with Stripe, Connect onboarding for artists, transfers for
// the payout run, and the job that reconciles memberships against Stripe.
//
// Membership rows change only in the webhook handlers and the reconcile job.
// The one exception is the first insert of an 'incomplete' row holding the
// Stripe customer id when a user starts checkout.
package billing

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/billing/store"
	"github.com/danotchuuy/radio/internal/web"
)

var errUnconfigured = web.Err(http.StatusServiceUnavailable, "billing_unconfigured",
	"Payments are not set up on this site yet.")

const (
	priceTTL      = time.Hour
	priceRetryGap = time.Minute
)

// Module implements app.Module.
type Module struct {
	d      *app.Deps
	stripe Stripe // nil when there is no Stripe key
	q      *store.Queries
	now    func() time.Time

	// enqueue inserts a job in tx. It is a field so tests can observe it.
	enqueue func(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error

	notifierMu sync.RWMutex
	notifier   Notifier

	priceMu      sync.Mutex
	price        *Price
	priceAt      time.Time
	priceTriedAt time.Time
}

var _ app.Module = (*Module)(nil)

// New builds the module. Without cfg.StripeSecretKey it still constructs:
// routes answer 503 billing_unconfigured and jobs do nothing.
func New(d *app.Deps) *Module {
	var s Stripe
	if d.Cfg.StripeSecretKey != "" {
		s = NewStripeClient(d.Cfg.StripeSecretKey)
	}
	return NewWithStripe(d, s)
}

// NewWithStripe builds the module on a given Stripe implementation (tests, or
// a development fake). A nil s means unconfigured.
func NewWithStripe(d *app.Deps, s Stripe) *Module {
	m := &Module{d: d, stripe: s, q: store.New(d.Pool), now: time.Now}
	m.enqueue = func(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error {
		if d.River == nil { // no job queue in this process (some tests)
			return nil
		}
		_, err := d.River.InsertTx(ctx, tx, args, opts)
		return err
	}
	return m
}

// Notifier sends mail about billing events. cmd/radio wires the mail package
// in with SetNotifier; billing does not import it.
type Notifier interface {
	// MembershipReceipt is called once per membership charge, after the
	// charge has committed. amountCents is what was collected, tax included.
	// An error makes the job retry.
	MembershipReceipt(ctx context.Context, userID uuid.UUID, amountCents int64, currency string, chargedAt time.Time, invoiceID string) error
}

// SetNotifier sets who is told about new membership charges. Nil (the
// default) sends nothing.
func (m *Module) SetNotifier(n Notifier) {
	m.notifierMu.Lock()
	defer m.notifierMu.Unlock()
	m.notifier = n
}

func (m *Module) getNotifier() Notifier {
	m.notifierMu.RLock()
	defer m.notifierMu.RUnlock()
	return m.notifier
}

// Configured reports whether Stripe calls can be made.
func (m *Module) Configured() bool { return m.stripe != nil }

func (m *Module) Routes(mux *http.ServeMux) {
	h := func(f web.HandlerFunc) http.Handler { return m.configured(f) }
	mux.Handle("POST /api/billing/checkout", web.RequireUser(h(m.handleCheckout)))
	mux.Handle("POST /api/billing/portal", web.RequireUser(h(m.handlePortal)))
	mux.Handle("POST /api/artist/connect", web.RequireArtist(h(m.handleConnectStart)))
	mux.Handle("GET /api/artist/connect", web.RequireArtist(h(m.handleConnectStatus)))
	mux.Handle("POST /api/stripe/webhook", h(m.handleWebhook))
	mux.Handle("POST /api/admin/billing/reconcile", web.RequireAdmin(h(m.handleReconcile)))
}

// configured answers 503 when Stripe is not set up, and logs handler errors
// that are not client errors before they become a generic 500.
func (m *Module) configured(f web.HandlerFunc) http.Handler {
	return web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		if m.stripe == nil {
			return errUnconfigured
		}
		err := f(w, r)
		var we *web.Error
		if err != nil && !errors.As(err, &we) {
			m.d.Log.Error("billing: request failed", "path", r.URL.Path, "err", err)
		}
		return err
	})
}

func (m *Module) Workers(w *river.Workers) {
	river.AddWorker(w, &reconcileWorker{m: m})
	river.AddWorker(w, &feeBackfillWorker{m: m})
	river.AddWorker(w, &receiptWorker{m: m})
}

func (m *Module) Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(
			river.PeriodicInterval(time.Hour),
			func() (river.JobArgs, *river.InsertOpts) { return ReconcileArgs{}, nil },
			// Run at start so a site that has just been made primary catches up.
			&river.PeriodicJobOpts{RunOnStart: true},
		),
	}
}

// CreateTransfer sends amountCents from the platform balance to a connected
// account. Stripe deduplicates on idempotencyKey, so a repeated call with the
// same key returns the first transfer instead of paying twice. The currency
// is the membership price's currency.
func (m *Module) CreateTransfer(ctx context.Context, destinationAccountID string, amountCents int64, idempotencyKey, description string) (transferID string, err error) {
	if m.stripe == nil {
		return "", ErrUnconfigured
	}
	switch {
	case destinationAccountID == "":
		return "", errors.New("billing: transfer needs a destination account")
	case amountCents <= 0:
		return "", fmt.Errorf("billing: transfer amount must be positive, got %d", amountCents)
	case idempotencyKey == "":
		return "", errors.New("billing: transfer needs an idempotency key")
	}
	_, currency, ok := m.MembershipPrice(ctx)
	if !ok {
		return "", errors.New("billing: membership price unavailable, cannot tell the transfer currency")
	}
	return m.stripe.CreateTransfer(ctx, TransferParams{
		DestinationAccountID: destinationAccountID,
		AmountCents:          amountCents,
		Currency:             currency,
		IdempotencyKey:       idempotencyKey,
		Description:          description,
	})
}

// MembershipPrice is the price behind cfg.StripePriceID. It is cached in
// memory for an hour; when a refresh fails the last known price is served.
func (m *Module) MembershipPrice(ctx context.Context) (cents int64, currency string, ok bool) {
	if m.stripe == nil || m.d.Cfg.StripePriceID == "" {
		return 0, "", false
	}
	m.priceMu.Lock()
	defer m.priceMu.Unlock()
	now := m.now()
	fresh := m.price != nil && now.Sub(m.priceAt) < priceTTL
	if !fresh && (m.priceTriedAt.IsZero() || now.Sub(m.priceTriedAt) >= priceRetryGap) {
		m.priceTriedAt = now
		p, err := m.stripe.GetPrice(ctx, m.d.Cfg.StripePriceID)
		if err != nil {
			m.d.Log.Warn("billing: cannot load the membership price", "err", err)
		} else {
			m.price, m.priceAt = &Price{UnitAmount: p.UnitAmount, Currency: strings.ToLower(p.Currency)}, now
		}
	}
	if m.price == nil {
		return 0, "", false
	}
	return m.price.UnitAmount, m.price.Currency, true
}
