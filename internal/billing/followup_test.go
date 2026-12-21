package billing

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/testdb"
)

// --- account deletion -------------------------------------------------------

func TestCancelMembershipForUser(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active", CancelAtPeriodEnd: true}
	e.f.subs["sub_old"] = Subscription{ID: "sub_old", CustomerID: "cus_1", Status: "canceled"}
	e.f.subs["sub_other"] = Subscription{ID: "sub_other", CustomerID: "cus_2", Status: "active"}

	if err := e.m.CancelMembershipForUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if len(e.f.cancelled) != 1 || e.f.cancelled[0] != "sub_1" {
		t.Fatalf("cancelled at Stripe = %v", e.f.cancelled)
	}
	if got := e.mem(u); got.Status != "canceled" || got.CancelAtEnd || got.Grace != nil || *got.Sub != "sub_1" {
		t.Fatalf("membership = %+v", got)
	}
	if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = 'membership.status' AND actor = 'system'
		AND details->>'source' = 'account-deletion' AND details->>'from' = 'active' AND details->>'to' = 'canceled'`); n != 1 {
		t.Fatalf("audit entries = %d", n)
	}
	// Again: nothing left to cancel, nothing changes.
	if err := e.m.CancelMembershipForUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if len(e.f.cancelled) != 1 || e.count(`SELECT count(*) FROM audit_entries`) != 1 {
		t.Fatalf("second call did something: %v", e.f.cancelled)
	}
	// The webhook Stripe sends for the cancellation is then a no-op.
	e.mustEvent("evt_del", "customer.subscription.deleted", subObj("sub_1", "cus_1", "canceled"))
	if n := e.count(`SELECT count(*) FROM audit_entries`); n != 1 {
		t.Fatalf("audit entries = %d", n)
	}
}

func TestCancelMembershipNoOps(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if err := e.m.CancelMembershipForUser(ctx, uuid.New()); err != nil {
		t.Fatalf("no membership row: %v", err)
	}
	// Started checkout, never subscribed.
	u := e.user("a@x.test")
	e.membership(u, "cus_1", nil, "incomplete")
	if err := e.m.CancelMembershipForUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if got := e.mem(u); got.Status != "incomplete" || len(e.f.cancelled) != 0 {
		t.Fatalf("membership = %+v, cancelled %v", got, e.f.cancelled)
	}

	// Unconfigured: nil even though a live row exists.
	pool := testdb.New(t)
	cfg := testConfig()
	cfg.StripeSecretKey = ""
	m := New(&app.Deps{Cfg: cfg, Pool: pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := m.CancelMembershipForUser(ctx, uuid.New()); err != nil {
		t.Fatalf("unconfigured: %v", err)
	}
}

// A subscription Stripe has but our row never learned of must not survive
// the account.
func TestCancelMembershipFindsUntrackedSubscription(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", nil, "incomplete")
	e.f.subs["sub_lost"] = Subscription{ID: "sub_lost", CustomerID: "cus_1", Status: "active"}
	if err := e.m.CancelMembershipForUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	if len(e.f.cancelled) != 1 || e.f.subs["sub_lost"].Status != "canceled" {
		t.Fatalf("cancelled = %v", e.f.cancelled)
	}
	if got := e.mem(u); got.Status != "canceled" || got.Sub == nil || *got.Sub != "sub_lost" {
		t.Fatalf("membership = %+v", got)
	}
}

func TestCancelMembershipStripeFailure(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "past_due")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "past_due"}
	e.f.failCancel = errors.New("stripe is down")
	if err := e.m.CancelMembershipForUser(context.Background(), u); err == nil {
		t.Fatal("want an error so the deletion is aborted")
	}
	if got := e.mem(u); got.Status != "past_due" {
		t.Fatalf("membership changed to %s although Stripe failed", got.Status)
	}
	if n := e.count(`SELECT count(*) FROM audit_entries`); n != 0 {
		t.Fatalf("audit entries = %d", n)
	}
}

// --- receipts ---------------------------------------------------------------

type receipt struct {
	UserID    uuid.UUID
	Amount    int64
	Currency  string
	ChargedAt time.Time
	InvoiceID string
}

type fakeNotifier struct {
	sent []receipt
	err  error
}

func (n *fakeNotifier) MembershipReceipt(_ context.Context, userID uuid.UUID, amountCents int64, currency string, chargedAt time.Time, invoiceID string) error {
	if n.err != nil {
		return n.err
	}
	n.sent = append(n.sent, receipt{userID, amountCents, currency, chargedAt.UTC(), invoiceID})
	return nil
}

// capture records the jobs the module enqueues instead of needing a queue.
func (e *env) capture() *[]river.JobArgs {
	var jobs []river.JobArgs
	e.m.enqueue = func(_ context.Context, _ pgx.Tx, args river.JobArgs, _ *river.InsertOpts) error {
		jobs = append(jobs, args)
		return nil
	}
	return &jobs
}

func receipts(jobs []river.JobArgs) []ReceiptArgs {
	var out []ReceiptArgs
	for _, j := range jobs {
		if r, ok := j.(ReceiptArgs); ok {
			out = append(out, r)
		}
	}
	return out
}

func TestReceiptEnqueuedOncePerNewCharge(t *testing.T) {
	e := setup(t)
	jobs := e.capture()
	n := &fakeNotifier{}
	e.m.SetNotifier(n)
	ctx := context.Background()
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.f.charges["in_1"] = &Charge{ID: "ch_1", FeeCents: 46, FeeKnown: true}
	paid := e.now.Add(-time.Minute)

	inv := invoiceObj("in_1", "cus_1", "sub_1", 540, 40, paid)
	inv["currency"] = "usd"
	e.mustEvent("evt_1", "invoice.paid", inv)
	e.mustEvent("evt_2", "invoice.payment_succeeded", inv) // same invoice again
	e.mustEvent("evt_1", "invoice.paid", inv)              // same event again
	got := receipts(*jobs)
	if len(got) != 1 || got[0] != (ReceiptArgs{InvoiceID: "in_1", AmountPaidCents: 540, Currency: "usd"}) {
		t.Fatalf("receipt jobs = %+v", got)
	}

	// The job tells the notifier, with what was collected (tax included).
	w := &receiptWorker{m: e.m}
	job := &river.Job[ReceiptArgs]{Args: got[0]}
	if err := w.Work(ctx, job); err != nil {
		t.Fatal(err)
	}
	want := receipt{UserID: u, Amount: 540, Currency: "usd", ChargedAt: paid, InvoiceID: "in_1"}
	if len(n.sent) != 1 || n.sent[0] != want {
		t.Fatalf("sent = %+v, want %+v", n.sent, want)
	}

	// A mail failure fails the job (River retries) and leaves the charge alone.
	n.err = errors.New("mail is down")
	if err := w.Work(ctx, job); err == nil {
		t.Fatal("want the job to fail when mail fails")
	}
	if c := e.count(`SELECT count(*) FROM membership_charges`); c != 1 {
		t.Fatalf("charges = %d", c)
	}

	// No notifier: nothing happens.
	e.m.SetNotifier(nil)
	if err := w.Work(ctx, job); err != nil {
		t.Fatal(err)
	}
	// A charge row that is gone: nothing happens.
	e.m.SetNotifier(&fakeNotifier{err: errors.New("must not be called")})
	if err := w.Work(ctx, &river.Job[ReceiptArgs]{Args: ReceiptArgs{InvoiceID: "in_none"}}); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileSendsNoReceiptForOldCharges(t *testing.T) {
	e := setup(t)
	jobs := e.capture()
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.f.invoices = []Invoice{
		{ID: "in_recent", CustomerID: "cus_1", Status: "paid", AmountPaid: 500, Currency: "usd",
			PaidAt: e.now.Add(-2 * 24 * time.Hour), Created: e.now.Add(-2 * 24 * time.Hour)},
		{ID: "in_old", CustomerID: "cus_1", Status: "paid", AmountPaid: 500, Currency: "usd",
			PaidAt: e.now.Add(-4 * 24 * time.Hour), Created: e.now.Add(-4 * 24 * time.Hour)},
	}
	e.f.charges["in_recent"] = &Charge{ID: "ch_a", FeeCents: 45, FeeKnown: true}
	e.f.charges["in_old"] = &Charge{ID: "ch_b", FeeCents: 45, FeeKnown: true}
	res, err := e.m.Reconcile(context.Background(), 0)
	if err != nil || res.ChargesInserted != 2 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	got := receipts(*jobs)
	if len(got) != 1 || got[0].InvoiceID != "in_recent" {
		t.Fatalf("receipt jobs = %+v, want only the recent charge", got)
	}
}

// --- processing_fee_estimated -------------------------------------------------

func (e *env) estimated(invoiceID string) bool {
	e.t.Helper()
	var b bool
	if err := e.pool.QueryRow(context.Background(),
		`SELECT processing_fee_estimated FROM membership_charges WHERE stripe_invoice_id = $1`, invoiceID).Scan(&b); err != nil {
		e.t.Fatal(err)
	}
	return b
}

func TestFeeEstimatedFlag(t *testing.T) {
	e := setup(t)
	jobs := e.capture()
	ctx := context.Background()
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.f.charges["in_known"] = &Charge{ID: "ch_known", FeeCents: 45, FeeKnown: true}
	e.f.charges["in_pending"] = &Charge{ID: "ch_pending"} // fee not written yet
	// in_nocharge: Stripe does not show a charge at all yet.
	for _, id := range []string{"in_known", "in_pending", "in_nocharge"} {
		e.mustEvent("evt_"+id, "invoice.paid", invoiceObj(id, "cus_1", "sub_1", 500, 0, e.now))
	}
	if e.estimated("in_known") || !e.estimated("in_pending") || !e.estimated("in_nocharge") {
		t.Fatalf("estimated flags: known %v pending %v nocharge %v",
			e.estimated("in_known"), e.estimated("in_pending"), e.estimated("in_nocharge"))
	}
	// A backfill job was queued for each estimate and none for the known fee.
	var backfills []string
	for _, j := range *jobs {
		if b, ok := j.(FeeBackfillArgs); ok {
			backfills = append(backfills, b.InvoiceID)
		}
	}
	if strings.Join(backfills, ",") != "in_pending,in_nocharge" {
		t.Fatalf("backfill jobs = %v", backfills)
	}

	// Reconcile targets exactly the estimated rows.
	e.f.charges["in_pending"] = &Charge{ID: "ch_pending", FeeCents: 51, FeeKnown: true}
	before := e.f.chargeCalls
	res, err := e.m.Reconcile(ctx, 0)
	if err != nil || res.ChargesUpdated != 1 || res.Errors != 0 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if calls := e.f.chargeCalls - before; calls != 2 {
		t.Fatalf("Stripe asked about %d charges, want only the 2 estimated ones", calls)
	}
	if e.estimated("in_pending") || e.charge("in_pending").Fee != 51 {
		t.Fatalf("pending not backfilled: %+v", e.charge("in_pending"))
	}
	if !e.estimated("in_nocharge") {
		t.Fatal("flag cleared without a fee")
	}

	// A real fee that happens to equal the estimate still clears the flag.
	e.f.charges["in_nocharge"] = &Charge{ID: "ch_late", FeeCents: 45, FeeKnown: true}
	n, err := e.m.BackfillFees(ctx, time.Time{})
	if err != nil || n != 1 {
		t.Fatalf("BackfillFees = %d, %v", n, err)
	}
	if got := e.charge("in_nocharge"); e.estimated("in_nocharge") || got.Fee != 45 || *got.ChargeID != "ch_late" {
		t.Fatalf("charge = %+v", got)
	}
	// Nothing estimated is left, so nothing more is asked of Stripe.
	before = e.f.chargeCalls
	if n, err := e.m.BackfillFees(ctx, time.Time{}); err != nil || n != 0 || e.f.chargeCalls != before {
		t.Fatalf("BackfillFees = %d, %v; %d calls", n, err, e.f.chargeCalls-before)
	}
}

func TestRealClientCancelSubscription(t *testing.T) {
	s, calls := localStripe(t, func(*http.Request) string {
		return `{"id":"sub_1","object":"subscription","customer":"cus_1","status":"canceled","cancel_at_period_end":false}`
	})
	sub, err := s.CancelSubscription(context.Background(), "sub_1")
	if err != nil || sub.Status != "canceled" || sub.CustomerID != "cus_1" {
		t.Fatalf("sub = %+v, %v", sub, err)
	}
	c := (*calls)[0]
	if c.Method != "DELETE" || c.Path != "/v1/subscriptions/sub_1" {
		t.Fatalf("call = %+v", c)
	}
	sent := c.Body + "&" + c.Query
	if !strings.Contains(sent, "invoice_now=false") || !strings.Contains(sent, "prorate=false") {
		t.Fatalf("params = %q", sent)
	}
}
