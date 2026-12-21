package billing

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// fakeStripe is an in-memory Stripe. Nothing here touches the network.
type fakeStripe struct {
	mu sync.Mutex

	subs     map[string]Subscription
	charges  map[string]*Charge // by invoice id
	invoices []Invoice
	accounts map[string]Account
	price    *Price

	customers     []string
	checkouts     []CheckoutParams
	transfers     []TransferParams
	expressCalls  int
	priceCalls    int
	subCalls      int
	chargeCalls   int
	failGetSub    error
	failCancel    error
	cancelled     []string
	accountLinks  []string
	portalReturns []string
}

func newFake() *fakeStripe {
	return &fakeStripe{
		subs:     map[string]Subscription{},
		charges:  map[string]*Charge{},
		accounts: map[string]Account{},
		price:    &Price{UnitAmount: 500, Currency: "usd"},
	}
}

func (f *fakeStripe) CreateCustomer(_ context.Context, userID, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := "cus_" + userID[:8]
	f.customers = append(f.customers, id)
	return id, nil
}

func (f *fakeStripe) CreateCheckoutSession(_ context.Context, p CheckoutParams) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkouts = append(f.checkouts, p)
	return "https://checkout.stripe.test/session/" + p.CustomerID, nil
}

func (f *fakeStripe) CreatePortalSession(_ context.Context, customerID, returnURL string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.portalReturns = append(f.portalReturns, returnURL)
	return "https://portal.stripe.test/" + customerID, nil
}

func (f *fakeStripe) GetSubscription(_ context.Context, id string) (*Subscription, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subCalls++
	if f.failGetSub != nil {
		return nil, f.failGetSub
	}
	s, ok := f.subs[id]
	if !ok {
		return nil, ErrStripeNotFound
	}
	return &s, nil
}

func (f *fakeStripe) CancelSubscription(_ context.Context, id string) (*Subscription, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCancel != nil {
		return nil, f.failCancel
	}
	s, ok := f.subs[id]
	if !ok {
		return nil, ErrStripeNotFound
	}
	s.Status, s.CancelAtPeriodEnd = "canceled", false
	f.subs[id] = s
	f.cancelled = append(f.cancelled, id)
	return &s, nil
}

func (f *fakeStripe) ListSubscriptions(_ context.Context, customerID string) ([]Subscription, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Subscription
	for _, s := range f.subs {
		if s.CustomerID == customerID {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeStripe) ListPaidInvoices(_ context.Context, since time.Time) ([]Invoice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Invoice
	for _, inv := range f.invoices {
		if !inv.Created.Before(since) {
			out = append(out, inv)
		}
	}
	return out, nil
}

func (f *fakeStripe) InvoiceCharge(_ context.Context, invoiceID, _ string) (*Charge, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chargeCalls++
	c, ok := f.charges[invoiceID]
	if !ok {
		return nil, nil
	}
	cp := *c
	return &cp, nil
}

func (f *fakeStripe) GetPrice(context.Context, string) (*Price, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.priceCalls++
	if f.price == nil {
		return nil, fmt.Errorf("no price")
	}
	p := *f.price
	return &p, nil
}

func (f *fakeStripe) CreateExpressAccount(_ context.Context, artistID, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expressCalls++
	id := "acct_" + artistID[:8]
	f.accounts[id] = Account{ID: id}
	return id, nil
}

func (f *fakeStripe) GetAccount(_ context.Context, id string) (*Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.accounts[id]
	if !ok {
		return nil, ErrStripeNotFound
	}
	return &a, nil
}

func (f *fakeStripe) CreateAccountLink(_ context.Context, accountID, refreshURL, returnURL string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accountLinks = append(f.accountLinks, refreshURL+" "+returnURL)
	return "https://connect.stripe.test/onboard/" + accountID, nil
}

func (f *fakeStripe) CreateTransfer(_ context.Context, p TransferParams) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Stripe returns the first transfer again for a repeated idempotency key.
	for i, t := range f.transfers {
		if t.IdempotencyKey == p.IdempotencyKey {
			return fmt.Sprintf("tr_%d", i+1), nil
		}
	}
	f.transfers = append(f.transfers, p)
	return fmt.Sprintf("tr_%d", len(f.transfers)), nil
}
