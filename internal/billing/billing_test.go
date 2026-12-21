package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/stripe/stripe-go/v86"
	"github.com/stripe/stripe-go/v86/webhook"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/testdb"
	"github.com/danotchuuy/radio/internal/web"
)

const testSecret = "whsec_test_secret"

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	m    *Module
	f    *fakeStripe
	mux  *http.ServeMux
	now  time.Time
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

func testConfig() *config.Config {
	return &config.Config{
		PublicBaseURL:       "https://site.test",
		StripeSecretKey:     "sk_test_x",
		StripeWebhookSecret: testSecret,
		StripePriceID:       "price_member",
		GracePeriod:         72 * time.Hour,
	}
}

func setup(t *testing.T) *env {
	t.Helper()
	pool := testdb.New(t)
	f := newFake()
	e := &env{t: t, pool: pool, f: f, now: time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)}
	d := &app.Deps{Cfg: testConfig(), Pool: pool, Log: slog.New(slog.NewTextHandler(testWriter{t}, nil))}
	e.m = NewWithStripe(d, f)
	e.m.now = func() time.Time { return e.now }
	e.mux = http.NewServeMux()
	e.m.Routes(e.mux)
	return e
}

func (e *env) user(email string) uuid.UUID {
	e.t.Helper()
	var id uuid.UUID
	if err := e.pool.QueryRow(context.Background(),
		`INSERT INTO users (email) VALUES ($1) RETURNING id`, email).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) artist(userID uuid.UUID, slug string) uuid.UUID {
	e.t.Helper()
	var id uuid.UUID
	if err := e.pool.QueryRow(context.Background(),
		`INSERT INTO artists (user_id, slug, name) VALUES ($1, $2::text, $2::text) RETURNING id`, userID, slug).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) membership(userID uuid.UUID, customer string, sub *string, status string) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(),
		`INSERT INTO memberships (user_id, stripe_customer_id, stripe_subscription_id, status) VALUES ($1, $2, $3, $4)`,
		userID, customer, sub, status); err != nil {
		e.t.Fatal(err)
	}
}

type memRow struct {
	Status      string
	Sub         *string
	PeriodEnd   *time.Time
	Grace       *time.Time
	CancelAtEnd bool
}

func (e *env) mem(userID uuid.UUID) memRow {
	e.t.Helper()
	var r memRow
	if err := e.pool.QueryRow(context.Background(),
		`SELECT status, stripe_subscription_id, current_period_end, grace_until, cancel_at_period_end
		 FROM memberships WHERE user_id = $1`, userID).Scan(&r.Status, &r.Sub, &r.PeriodEnd, &r.Grace, &r.CancelAtEnd); err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) do(method, path string, id web.Identity, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	req = req.WithContext(web.WithIdentity(req.Context(), id))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func eventBody(t *testing.T, id, typ string, created time.Time, obj any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"id": id, "object": "event", "type": typ, "created": created.Unix(),
		"data": map[string]any{"object": obj},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sign(body []byte, secret string) string {
	return webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: body, Secret: secret}).Header
}

// event posts a correctly signed webhook.
func (e *env) event(id, typ string, obj any) *httptest.ResponseRecorder {
	e.t.Helper()
	body := eventBody(e.t, id, typ, e.now, obj)
	return e.do("POST", "/api/stripe/webhook", web.Identity{}, body, map[string]string{"Stripe-Signature": sign(body, testSecret)})
}

func (e *env) mustEvent(id, typ string, obj any) {
	e.t.Helper()
	if rec := e.event(id, typ, obj); rec.Code != http.StatusOK {
		e.t.Fatalf("%s: status %d: %s", typ, rec.Code, rec.Body)
	}
}

func subObj(id, customer, status string) map[string]any {
	return map[string]any{"id": id, "object": "subscription", "customer": customer, "status": status}
}

func invoiceObj(id, customer, sub string, amountPaid, tax int64, paidAt time.Time) map[string]any {
	return map[string]any{
		"id": id, "object": "invoice", "customer": customer, "status": "paid",
		"amount_paid": amountPaid, "total": amountPaid, "total_excluding_tax": amountPaid - tax,
		"total_taxes":        []map[string]any{{"amount": tax}},
		"status_transitions": map[string]any{"paid_at": paidAt.Unix()},
		"parent": map[string]any{"type": "subscription_details",
			"subscription_details": map[string]any{"subscription": sub}},
	}
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	return body.Error.Code
}

func ptr[T any](v T) *T { return &v }

// --- webhook basics -----------------------------------------------------

func TestWebhookRejectsBadSignature(t *testing.T) {
	e := setup(t)
	body := eventBody(t, "evt_sig", "charge.refunded", e.now, map[string]any{"id": "ch_1"})
	stale := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{
		Payload: body, Secret: testSecret, Timestamp: time.Now().Add(-time.Hour)}).Header
	for name, header := range map[string]string{
		"missing":      "",
		"garbage":      "t=1,v1=deadbeef",
		"wrong secret": sign(body, "whsec_other"),
		"other body":   sign([]byte(`{"id":"evt_other"}`), testSecret),
		"too old":      stale,
	} {
		hdr := map[string]string{}
		if header != "" {
			hdr["Stripe-Signature"] = header
		}
		rec := e.do("POST", "/api/stripe/webhook", web.Identity{}, body, hdr)
		if rec.Code != http.StatusBadRequest || errCode(t, rec) != "bad_signature" {
			t.Errorf("%s: got %d %s", name, rec.Code, rec.Body)
		}
	}
	if n := e.count(`SELECT count(*) FROM stripe_events`); n != 0 {
		t.Fatalf("stripe_events has %d rows after rejected requests", n)
	}
}

func TestWebhookAcceptsSecondSecret(t *testing.T) {
	e := setup(t)
	e.m.d.Cfg.StripeWebhookSecret = testSecret + ", whsec_connect"
	body := eventBody(t, "evt_c", "account.updated", e.now, map[string]any{"id": "acct_none"})
	rec := e.do("POST", "/api/stripe/webhook", web.Identity{}, body, map[string]string{"Stripe-Signature": sign(body, "whsec_connect")})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

func TestWebhookIdempotentRepeat(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.f.charges["in_1"] = &Charge{ID: "ch_1", FeeCents: 45, FeeKnown: true}
	paid := time.Date(2026, 3, 10, 11, 0, 0, 0, time.UTC)

	e.mustEvent("evt_paid", "invoice.paid", invoiceObj("in_1", "cus_1", "sub_1", 500, 0, paid))
	// invoice.payment_succeeded is a second event for the same invoice.
	e.mustEvent("evt_paid2", "invoice.payment_succeeded", invoiceObj("in_1", "cus_1", "sub_1", 500, 0, paid))
	if n := e.count(`SELECT count(*) FROM membership_charges`); n != 1 {
		t.Fatalf("charges = %d, want 1", n)
	}

	refund := map[string]any{"id": "ch_1", "amount_refunded": 500}
	e.mustEvent("evt_refund", "charge.refunded", refund)
	calls := e.f.chargeCalls
	rec := e.event("evt_refund", "charge.refunded", map[string]any{"id": "ch_1", "amount_refunded": 123})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"duplicate":true`) {
		t.Fatalf("repeat: %d %s", rec.Code, rec.Body)
	}
	// The repeat (even with a different body) changed nothing.
	if n := e.count(`SELECT refunded_cents FROM membership_charges`); n != 500 {
		t.Fatalf("refunded_cents = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = 'membership_charge.refunded'`); n != 1 {
		t.Fatalf("refund audit entries = %d, want 1", n)
	}
	e.mustEvent("evt_paid", "invoice.paid", invoiceObj("in_1", "cus_1", "sub_1", 500, 0, paid))
	if e.f.chargeCalls != calls {
		t.Fatalf("a repeated event called Stripe again")
	}
	if n := e.count(`SELECT count(*) FROM stripe_events WHERE processed_at IS NOT NULL`); n != 3 {
		t.Fatalf("processed events = %d, want 3", n)
	}
}

func TestWebhookHandlerErrorRollsBackAndRetries(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", nil, "incomplete")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}

	e.f.failGetSub = errors.New("stripe is down")
	rec := e.event("evt_1", "customer.subscription.created", subObj("sub_1", "cus_1", "active"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", rec.Code)
	}
	if n := e.count(`SELECT count(*) FROM stripe_events`); n != 0 {
		t.Fatalf("failed event was recorded")
	}
	if got := e.mem(u).Status; got != "incomplete" {
		t.Fatalf("status = %s", got)
	}

	e.f.failGetSub = nil
	e.mustEvent("evt_1", "customer.subscription.created", subObj("sub_1", "cus_1", "active"))
	if got := e.mem(u).Status; got != "active" {
		t.Fatalf("status after retry = %s", got)
	}
}

// A failure in the database half, after the event id is inserted, must undo
// the insert so that the retry is not mistaken for a repeat.
func TestWebhookApplyErrorRollsBackEventRow(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "past_due"}
	ctx := context.Background()
	// Make the audit insert fail.
	if _, err := e.pool.Exec(ctx, `ALTER TABLE audit_entries ADD CONSTRAINT no_writes CHECK (action = 'never')`); err != nil {
		t.Fatal(err)
	}
	rec := e.event("evt_1", "customer.subscription.updated", subObj("sub_1", "cus_1", "past_due"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", rec.Code)
	}
	if n := e.count(`SELECT count(*) FROM stripe_events`); n != 0 {
		t.Fatal("event row survived a failed handler")
	}
	if got := e.mem(u).Status; got != "active" {
		t.Fatalf("status = %s, want the change rolled back", got)
	}
	if _, err := e.pool.Exec(ctx, `ALTER TABLE audit_entries DROP CONSTRAINT no_writes`); err != nil {
		t.Fatal(err)
	}
	e.mustEvent("evt_1", "customer.subscription.updated", subObj("sub_1", "cus_1", "past_due"))
	if got := e.mem(u).Status; got != "past_due" {
		t.Fatalf("status after retry = %s", got)
	}
}

// --- memberships --------------------------------------------------------

func TestCheckoutCompletedActivates(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	start, end := e.now.Add(-time.Minute), e.now.AddDate(0, 1, 0)
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_new", Status: "active", PeriodStart: start, PeriodEnd: end}

	// No membership row yet: the webhook creates it from client_reference_id.
	e.mustEvent("evt_1", "checkout.session.completed", map[string]any{
		"id": "cs_1", "mode": "subscription", "customer": "cus_new", "subscription": "sub_1",
		"client_reference_id": u.String(),
	})
	got := e.mem(u)
	if got.Status != "active" || got.Sub == nil || *got.Sub != "sub_1" || got.PeriodEnd == nil || !got.PeriodEnd.Equal(end) {
		t.Fatalf("membership = %+v", got)
	}
	if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = 'membership.status' AND actor = 'stripe'
		AND details->>'from' = 'incomplete' AND details->>'to' = 'active'`); n != 1 {
		t.Fatalf("status audit entries = %d", n)
	}
}

func TestStatusMapping(t *testing.T) {
	for in, want := range map[string]string{
		"active": "active", "trialing": "active", "past_due": "past_due", "unpaid": "past_due",
		"incomplete": "incomplete", "incomplete_expired": "canceled", "canceled": "canceled", "paused": "canceled",
		"something_new": "canceled",
	} {
		if got := mapStatus(in); got != want {
			t.Errorf("mapStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSubscriptionUpdatedFields(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	end := e.now.AddDate(0, 1, 0)
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active",
		PeriodStart: e.now, PeriodEnd: end, CancelAtPeriodEnd: true}
	e.mustEvent("evt_1", "customer.subscription.updated", subObj("sub_1", "cus_1", "active"))
	got := e.mem(u)
	if got.Status != "active" || !got.CancelAtEnd || got.PeriodEnd == nil || !got.PeriodEnd.Equal(end) {
		t.Fatalf("membership = %+v", got)
	}
	// No status change, so no status audit entry.
	if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = 'membership.status'`); n != 0 {
		t.Fatalf("audit entries = %d, want 0", n)
	}
}

func TestSubscriptionEventsOutOfOrder(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")

	// Stripe's truth: the subscription has been cancelled.
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "canceled"}
	e.mustEvent("evt_deleted", "customer.subscription.deleted", subObj("sub_1", "cus_1", "canceled"))
	if got := e.mem(u).Status; got != "canceled" {
		t.Fatalf("status = %s", got)
	}
	// An older "updated" event, still saying active, arrives afterwards.
	e.mustEvent("evt_stale_update", "customer.subscription.updated", subObj("sub_1", "cus_1", "active"))
	// And the "created" event last of all.
	e.mustEvent("evt_stale_create", "customer.subscription.created", subObj("sub_1", "cus_1", "incomplete"))
	if got := e.mem(u).Status; got != "canceled" {
		t.Fatalf("a stale event moved the membership back to %s", got)
	}
	if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = 'membership.status'`); n != 1 {
		t.Fatalf("status audit entries = %d, want 1", n)
	}

	// The member subscribes again: a new subscription replaces the finished one.
	e.f.subs["sub_2"] = Subscription{ID: "sub_2", CustomerID: "cus_1", Status: "active"}
	e.mustEvent("evt_new", "customer.subscription.created", subObj("sub_2", "cus_1", "active"))
	if got := e.mem(u); got.Status != "active" || *got.Sub != "sub_2" {
		t.Fatalf("membership = %+v", got)
	}
	// A late event about the old subscription must not displace the new one.
	e.mustEvent("evt_old_again", "customer.subscription.deleted", subObj("sub_1", "cus_1", "canceled"))
	if got := e.mem(u); got.Status != "active" || *got.Sub != "sub_2" {
		t.Fatalf("old subscription displaced the new one: %+v", got)
	}
}

func TestPaymentFailureGrace(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	failed := map[string]any{"id": "in_f", "customer": "cus_1", "status": "open",
		"parent": map[string]any{"subscription_details": map[string]any{"subscription": "sub_1"}}}

	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "past_due"}
	e.mustEvent("evt_fail1", "invoice.payment_failed", failed)
	got := e.mem(u)
	wantGrace := e.now.Add(72 * time.Hour)
	if got.Status != "past_due" || got.Grace == nil || !got.Grace.Equal(wantGrace) {
		t.Fatalf("membership = %+v, want past_due with grace %s", got, wantGrace)
	}
	if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = 'membership.status' AND details->>'to' = 'past_due'`); n != 1 {
		t.Fatalf("audit entries = %d", n)
	}

	// A failed retry a day later does not extend the grace period.
	e.now = e.now.Add(24 * time.Hour)
	e.mustEvent("evt_fail2", "invoice.payment_failed", failed)
	if got := e.mem(u); got.Grace == nil || !got.Grace.Equal(wantGrace) {
		t.Fatalf("grace moved to %v", got.Grace)
	}
	// Retries exhausted: still past_due, same deadline.
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "unpaid"}
	e.mustEvent("evt_unpaid", "customer.subscription.updated", subObj("sub_1", "cus_1", "unpaid"))
	if got := e.mem(u); got.Status != "past_due" || !got.Grace.Equal(wantGrace) {
		t.Fatalf("membership = %+v", got)
	}

	// Payment succeeds: active again, grace cleared.
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.mustEvent("evt_ok", "customer.subscription.updated", subObj("sub_1", "cus_1", "active"))
	if got := e.mem(u); got.Status != "active" || got.Grace != nil {
		t.Fatalf("membership = %+v", got)
	}

	// A failure event that arrives late, after the payment, does not downgrade.
	e.mustEvent("evt_fail_late", "invoice.payment_failed", failed)
	if got := e.mem(u); got.Status != "active" || got.Grace != nil {
		t.Fatalf("late failure downgraded: %+v", got)
	}
}

func TestFirstPaymentFailureGivesNoGrace(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", nil, "incomplete")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "incomplete"}
	e.mustEvent("evt_1", "invoice.payment_failed", map[string]any{"id": "in_f", "customer": "cus_1", "subscription": "sub_1"})
	if got := e.mem(u); got.Status != "incomplete" || got.Grace != nil {
		t.Fatalf("membership = %+v", got)
	}
}

// --- charges ------------------------------------------------------------

type chargeRow struct {
	Amount, Fee, Refunded int64
	ChargeID              *string
	ChargedAt             time.Time
	Month                 time.Time
	RefundedAt            *time.Time
	Disputed              bool
}

func (e *env) charge(invoiceID string) chargeRow {
	e.t.Helper()
	var r chargeRow
	if err := e.pool.QueryRow(context.Background(),
		`SELECT amount_cents, processing_fee_cents, refunded_cents, stripe_charge_id, charged_at, month, refunded_at, disputed
		 FROM membership_charges WHERE stripe_invoice_id = $1`, invoiceID).
		Scan(&r.Amount, &r.Fee, &r.Refunded, &r.ChargeID, &r.ChargedAt, &r.Month, &r.RefundedAt, &r.Disputed); err != nil {
		e.t.Fatal(err)
	}
	return r
}

func TestChargeRowAndMonthBoundary(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.f.charges["in_jan"] = &Charge{ID: "ch_jan", FeeCents: 46, FeeKnown: true}
	e.f.charges["in_feb"] = &Charge{ID: "ch_feb", FeeCents: 47, FeeKnown: true}

	lastSecond := time.Date(2026, 1, 31, 23, 59, 59, 0, time.UTC)
	firstSecond := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	// 540 collected, of which 40 is tax.
	e.mustEvent("evt_jan", "invoice.paid", invoiceObj("in_jan", "cus_1", "sub_1", 540, 40, lastSecond))
	e.mustEvent("evt_feb", "invoice.payment_succeeded", invoiceObj("in_feb", "cus_1", "sub_1", 540, 40, firstSecond))

	jan, feb := e.charge("in_jan"), e.charge("in_feb")
	if want := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC); !jan.Month.Equal(want) {
		t.Errorf("23:59:59Z on Jan 31: month = %s, want %s", jan.Month, want)
	}
	if want := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC); !feb.Month.Equal(want) {
		t.Errorf("00:00:00Z on Feb 1: month = %s, want %s", feb.Month, want)
	}
	if jan.Amount != 500 || jan.Fee != 46 || jan.ChargeID == nil || *jan.ChargeID != "ch_jan" || !jan.ChargedAt.Equal(lastSecond) {
		t.Errorf("jan = %+v", jan)
	}
	if feb.Amount != 500 || feb.Fee != 47 || !feb.ChargedAt.Equal(firstSecond) {
		t.Errorf("feb = %+v", feb)
	}
	if n := e.count(`SELECT count(*) FROM membership_charges WHERE user_id = $1`, u); n != 2 {
		t.Fatalf("charges = %d", n)
	}
}

// The month is the UTC month even when the instant is written with an offset.
func TestMonthOfUsesUTC(t *testing.T) {
	west := time.FixedZone("west", -8*3600)
	// 16:00 on Jan 31 at UTC-8 is 00:00 on Feb 1 UTC.
	got := monthOf(time.Date(2026, 1, 31, 16, 0, 0, 0, west))
	if want := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("monthOf = %s, want %s", got, want)
	}
	got = monthOf(time.Date(2026, 1, 31, 15, 59, 59, 0, west))
	if want := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("monthOf = %s, want %s", got, want)
	}
}

func TestOlderInvoicePayloadShape(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.f.charges["in_old"] = &Charge{ID: "ch_old", FeeCents: 45, FeeKnown: true}
	paid := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	e.mustEvent("evt_old", "invoice.paid", map[string]any{
		"id": "in_old", "customer": map[string]any{"id": "cus_1"}, "subscription": "sub_1", "charge": "ch_old",
		"amount_paid": 550, "total": 550, "tax": 50,
		"status_transitions": map[string]any{"paid_at": paid.Unix()},
	})
	if got := e.charge("in_old"); got.Amount != 500 || *got.ChargeID != "ch_old" {
		t.Fatalf("charge = %+v", got)
	}
}

func TestZeroInvoiceAndUnknownCustomerInsertNothing(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.mustEvent("evt_zero", "invoice.paid", invoiceObj("in_zero", "cus_1", "sub_1", 0, 0, e.now))
	e.mustEvent("evt_unknown", "invoice.paid", invoiceObj("in_x", "cus_unknown", "", 500, 0, e.now))
	if n := e.count(`SELECT count(*) FROM membership_charges`); n != 0 {
		t.Fatalf("charges = %d, want 0", n)
	}
}

func TestFeeEstimateThenBackfill(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	// The charge exists but Stripe has not written its balance transaction.
	e.f.charges["in_1"] = &Charge{ID: "ch_1"}
	e.mustEvent("evt_1", "invoice.paid", invoiceObj("in_1", "cus_1", "sub_1", 500, 0, e.now))
	if got := e.charge("in_1"); got.Fee != 45 { // 2.9% of 500 = 14.5 -> 15, + 30
		t.Fatalf("estimated fee = %d, want 45", got.Fee)
	}

	w := &feeBackfillWorker{m: e.m}
	job := &river.Job[FeeBackfillArgs]{Args: FeeBackfillArgs{InvoiceID: "in_1"}}
	if err := w.Work(context.Background(), job); !errors.Is(err, errFeePending) {
		t.Fatalf("err = %v, want a retry while the fee is pending", err)
	}
	e.f.charges["in_1"] = &Charge{ID: "ch_1", FeeCents: 52, FeeKnown: true}
	if err := w.Work(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if got := e.charge("in_1"); got.Fee != 52 {
		t.Fatalf("fee = %d, want 52", got.Fee)
	}

	// Once the month has closed the fee is frozen.
	e.f.charges["in_1"].FeeCents = 99
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO monthly_closes (month) VALUES ('2026-03-01')`); err != nil {
		t.Fatal(err)
	}
	if n, err := e.m.BackfillFees(context.Background(), e.now.AddDate(0, -1, 0)); err != nil || n != 0 {
		t.Fatalf("BackfillFees = %d, %v", n, err)
	}
	if err := w.Work(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if got := e.charge("in_1"); got.Fee != 52 {
		t.Fatalf("fee of a closed month changed to %d", got.Fee)
	}
}

func TestBackfillFeesOpenMonth(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.mustEvent("evt_1", "invoice.paid", invoiceObj("in_1", "cus_1", "sub_1", 500, 0, e.now)) // charge unknown
	if got := e.charge("in_1"); got.ChargeID != nil || got.Fee != 45 {
		t.Fatalf("charge = %+v", got)
	}
	e.f.charges["in_1"] = &Charge{ID: "ch_1", FeeCents: 61, FeeKnown: true}
	n, err := e.m.BackfillFees(context.Background(), e.now.Add(-time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("BackfillFees = %d, %v", n, err)
	}
	if got := e.charge("in_1"); got.Fee != 61 || *got.ChargeID != "ch_1" {
		t.Fatalf("charge = %+v", got)
	}
}

func TestRefundAndDisputeFlags(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.f.charges["in_1"] = &Charge{ID: "ch_1", FeeCents: 45, FeeKnown: true}
	e.f.charges["in_2"] = &Charge{ID: "ch_2", FeeCents: 45, FeeKnown: true}
	e.mustEvent("evt_p1", "invoice.paid", invoiceObj("in_1", "cus_1", "sub_1", 500, 0, e.now))
	e.mustEvent("evt_p2", "invoice.paid", invoiceObj("in_2", "cus_1", "sub_1", 500, 0, e.now))

	// Partial refund, then the rest.
	e.mustEvent("evt_r1", "charge.refunded", map[string]any{"id": "ch_1", "amount_refunded": 200})
	first := e.charge("in_1")
	if first.Refunded != 200 || first.RefundedAt == nil || !first.RefundedAt.Equal(e.now) {
		t.Fatalf("after partial refund: %+v", first)
	}
	e.now = e.now.Add(time.Hour)
	e.mustEvent("evt_r2", "charge.refunded", map[string]any{"id": "ch_1", "amount_refunded": 500})
	if got := e.charge("in_1"); got.Refunded != 500 || !got.RefundedAt.Equal(*first.RefundedAt) || got.Disputed {
		t.Fatalf("after full refund: %+v", got)
	}
	if got := e.charge("in_2"); got.Refunded != 0 || got.RefundedAt != nil || got.Disputed {
		t.Fatalf("the other charge changed: %+v", got)
	}

	// Dispute opened, then lost: stays flagged.
	e.mustEvent("evt_d1", "charge.dispute.created", map[string]any{"id": "dp_1", "charge": "ch_2", "status": "needs_response"})
	if got := e.charge("in_2"); !got.Disputed {
		t.Fatal("dispute did not flag the charge")
	}
	e.mustEvent("evt_d2", "charge.dispute.closed", map[string]any{"id": "dp_1", "charge": map[string]any{"id": "ch_2"}, "status": "lost"})
	if got := e.charge("in_2"); !got.Disputed {
		t.Fatal("a lost dispute cleared the flag")
	}
	// Dispute opened and won: flag cleared.
	e.mustEvent("evt_d3", "charge.dispute.created", map[string]any{"id": "dp_2", "charge": "ch_1", "status": "needs_response"})
	e.mustEvent("evt_d4", "charge.dispute.closed", map[string]any{"id": "dp_2", "charge": "ch_1", "status": "won"})
	if got := e.charge("in_1"); got.Disputed {
		t.Fatal("a won dispute left the flag set")
	}
	// A refund or dispute on a charge we do not know is acknowledged.
	e.mustEvent("evt_r3", "charge.refunded", map[string]any{"id": "ch_unknown", "amount_refunded": 5})
	e.mustEvent("evt_d5", "charge.dispute.created", map[string]any{"id": "dp_3", "charge": "ch_unknown"})

	for action, want := range map[string]int{
		"membership_charge.refunded":       2,
		"membership_charge.dispute_opened": 2,
		"membership_charge.dispute_closed": 2,
	} {
		if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = $1 AND actor = 'stripe'`, action); n != want {
			t.Errorf("%s audit entries = %d, want %d", action, n, want)
		}
	}
	// Ledger tables are not ours to touch.
	if n := e.count(`SELECT count(*) FROM monthly_allocations`); n != 0 {
		t.Fatalf("monthly_allocations has %d rows", n)
	}
}

// A refund that Stripe already shows when the invoice event is handled (the
// refund event came first and found no row) is recorded with the row.
func TestRefundBeforeInvoiceEvent(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "active"}
	e.mustEvent("evt_r", "charge.refunded", map[string]any{"id": "ch_1", "amount_refunded": 500})
	e.f.charges["in_1"] = &Charge{ID: "ch_1", FeeCents: 45, FeeKnown: true, AmountRefunded: 500, Disputed: true}
	e.mustEvent("evt_p", "invoice.paid", invoiceObj("in_1", "cus_1", "sub_1", 500, 0, e.now))
	if got := e.charge("in_1"); got.Refunded != 500 || got.RefundedAt == nil || !got.Disputed {
		t.Fatalf("charge = %+v", got)
	}
}

// --- Connect ------------------------------------------------------------

func TestConnectAccountUpdated(t *testing.T) {
	e := setup(t)
	a := e.artist(e.user("artist@x.test"), "one")
	other := e.artist(e.user("other@x.test"), "two")
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE artists SET stripe_account_id = 'acct_1' WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	enabled := func(id uuid.UUID) bool {
		var b bool
		if err := e.pool.QueryRow(ctx, `SELECT payouts_enabled FROM artists WHERE id = $1`, id).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	acct := func(payouts, details bool) map[string]any {
		return map[string]any{"id": "acct_1", "object": "account", "payouts_enabled": payouts, "details_submitted": details}
	}

	e.mustEvent("evt_1", "account.updated", acct(false, true))
	if enabled(a) {
		t.Fatal("enabled before Stripe enabled payouts")
	}
	e.mustEvent("evt_2", "account.updated", acct(true, false))
	if enabled(a) {
		t.Fatal("enabled before details were submitted")
	}
	e.mustEvent("evt_3", "account.updated", acct(true, true))
	if !enabled(a) || enabled(other) {
		t.Fatalf("payouts_enabled: artist %v, other %v", enabled(a), enabled(other))
	}
	e.mustEvent("evt_4", "account.updated", acct(false, true))
	if enabled(a) {
		t.Fatal("still enabled after Stripe disabled payouts")
	}
	if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = 'artist.payouts_enabled'`); n != 2 {
		t.Fatalf("audit entries = %d, want 2", n)
	}
}

func TestConnectOnboardingAndStatus(t *testing.T) {
	e := setup(t)
	u := e.user("artist@x.test")
	a := e.artist(u, "one")
	id := web.Identity{UserID: u, Email: "artist@x.test", ArtistID: a}

	if rec := e.do("POST", "/api/artist/connect", web.Identity{UserID: u}, nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-artist: %d", rec.Code)
	}
	rec := e.do("GET", "/api/artist/connect", id, nil, nil)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"connected":false,"payoutsEnabled":false,"detailsSubmitted":false}` {
		t.Fatalf("status before: %d %s", rec.Code, rec.Body)
	}

	var first, second urlResponse
	rec = e.do("POST", "/api/artist/connect", id, nil, nil)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &first) != nil || !strings.HasPrefix(first.URL, "https://connect.stripe.test/onboard/acct_") {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	rec = e.do("POST", "/api/artist/connect", id, nil, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &second)
	if e.f.expressCalls != 1 || second.URL != first.URL {
		t.Fatalf("account created %d times; urls %q, %q", e.f.expressCalls, first.URL, second.URL)
	}
	if want := "https://site.test/artist/payouts?connect=refresh https://site.test/artist/payouts?connect=return"; e.f.accountLinks[0] != want {
		t.Fatalf("link urls = %q", e.f.accountLinks[0])
	}
	var acctID string
	if err := e.pool.QueryRow(context.Background(), `SELECT stripe_account_id FROM artists WHERE id = $1`, a).Scan(&acctID); err != nil {
		t.Fatal(err)
	}

	e.f.accounts[acctID] = Account{ID: acctID, DetailsSubmitted: true}
	rec = e.do("GET", "/api/artist/connect", id, nil, nil)
	if strings.TrimSpace(rec.Body.String()) != `{"connected":true,"payoutsEnabled":false,"detailsSubmitted":true}` {
		t.Fatalf("status: %s", rec.Body)
	}
	e.f.accounts[acctID] = Account{ID: acctID, DetailsSubmitted: true, PayoutsEnabled: true}
	rec = e.do("GET", "/api/artist/connect", id, nil, nil)
	if strings.TrimSpace(rec.Body.String()) != `{"connected":true,"payoutsEnabled":true,"detailsSubmitted":true}` {
		t.Fatalf("status: %s", rec.Body)
	}
	if n := e.count(`SELECT count(*) FROM artists WHERE id = $1 AND payouts_enabled`, a); n != 1 {
		t.Fatal("the status check did not record payouts_enabled")
	}
}

// --- checkout and portal --------------------------------------------------

func TestCheckoutAndPortal(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	id := web.Identity{UserID: u, Email: "a@x.test"}

	if rec := e.do("POST", "/api/billing/checkout", web.Identity{}, nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", rec.Code)
	}
	if rec := e.do("POST", "/api/billing/portal", id, nil, nil); rec.Code != http.StatusConflict {
		t.Fatalf("portal without membership: %d", rec.Code)
	}

	var out urlResponse
	rec := e.do("POST", "/api/billing/checkout", id, nil, nil)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || !strings.HasPrefix(out.URL, "https://checkout.stripe.test/") {
		t.Fatalf("checkout: %d %s", rec.Code, rec.Body)
	}
	got := e.mem(u)
	if got.Status != "incomplete" || got.Sub != nil {
		t.Fatalf("membership = %+v", got)
	}
	want := CheckoutParams{CustomerID: e.f.customers[0], UserID: u.String(), PriceID: "price_member",
		SuccessURL: "https://site.test/membership?checkout=success", CancelURL: "https://site.test/membership?checkout=cancelled"}
	if e.f.checkouts[0] != want {
		t.Fatalf("checkout params = %+v", e.f.checkouts[0])
	}

	// Again: the customer is reused.
	if rec := e.do("POST", "/api/billing/checkout", id, nil, nil); rec.Code != 200 {
		t.Fatalf("second checkout: %d", rec.Code)
	}
	if len(e.f.customers) != 1 || e.f.checkouts[1].CustomerID != e.f.customers[0] {
		t.Fatalf("customers = %v", e.f.customers)
	}

	rec = e.do("POST", "/api/billing/portal", id, nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "https://portal.stripe.test/"+e.f.customers[0]) {
		t.Fatalf("portal: %d %s", rec.Code, rec.Body)
	}

	// An active member is sent to the portal instead of a second checkout.
	if _, err := e.pool.Exec(context.Background(), `UPDATE memberships SET status = 'active' WHERE user_id = $1`, u); err != nil {
		t.Fatal(err)
	}
	if rec := e.do("POST", "/api/billing/checkout", id, nil, nil); rec.Code != http.StatusConflict {
		t.Fatalf("checkout while active: %d", rec.Code)
	}
}

// --- unconfigured ---------------------------------------------------------

func TestUnconfigured(t *testing.T) {
	pool := testdb.New(t)
	cfg := testConfig()
	cfg.StripeSecretKey = ""
	m := New(&app.Deps{Cfg: cfg, Pool: pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if m.Configured() {
		t.Fatal("configured without a key")
	}
	mux := http.NewServeMux()
	m.Routes(mux)
	workers := river.NewWorkers()
	m.Workers(workers)
	if len(m.Periodic()) == 0 {
		t.Fatal("no periodic job")
	}

	admin := web.Identity{UserID: uuid.New(), IsAdmin: true, ArtistID: uuid.New()}
	for _, route := range []string{
		"POST /api/billing/checkout", "POST /api/billing/portal", "POST /api/artist/connect",
		"GET /api/artist/connect", "POST /api/stripe/webhook", "POST /api/admin/billing/reconcile",
	} {
		method, path, _ := strings.Cut(route, " ")
		req := httptest.NewRequest(method, path, nil)
		req = req.WithContext(web.WithIdentity(req.Context(), admin))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "billing_unconfigured" {
			t.Errorf("%s: %d %s", route, rec.Code, rec.Body)
		}
	}

	ctx := context.Background()
	if res, err := m.Reconcile(ctx, 0); err != nil || res != (ReconcileResult{}) {
		t.Fatalf("Reconcile = %+v, %v", res, err)
	}
	if err := (&reconcileWorker{m: m}).Work(ctx, &river.Job[ReconcileArgs]{}); err != nil {
		t.Fatal(err)
	}
	if err := (&feeBackfillWorker{m: m}).Work(ctx, &river.Job[FeeBackfillArgs]{Args: FeeBackfillArgs{InvoiceID: "in_1"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := m.MembershipPrice(ctx); ok {
		t.Fatal("price without a key")
	}
	if _, err := m.CreateTransfer(ctx, "acct_1", 100, "k", "d"); !errors.Is(err, ErrUnconfigured) {
		t.Fatalf("CreateTransfer err = %v", err)
	}
}

// --- reconcile ------------------------------------------------------------

func TestReconcileFixesStaleRows(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	stale := e.user("stale@x.test")     // we think active; Stripe cancelled it
	behind := e.user("behind@x.test")   // we think active; Stripe says past_due
	fine := e.user("fine@x.test")       // already right
	pending := e.user("pending@x.test") // checkout finished but we never heard
	e.membership(stale, "cus_stale", ptr("sub_stale"), "active")
	e.membership(behind, "cus_behind", ptr("sub_behind"), "active")
	e.membership(fine, "cus_fine", ptr("sub_fine"), "active")
	e.membership(pending, "cus_pending", nil, "incomplete")
	// The fixtures are older than "now" in this test only if we say so.
	if _, err := e.pool.Exec(ctx, `UPDATE memberships SET updated_at = $1`, e.now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	end := e.now.AddDate(0, 1, 0)
	e.f.subs["sub_stale"] = Subscription{ID: "sub_stale", CustomerID: "cus_stale", Status: "canceled"}
	e.f.subs["sub_behind"] = Subscription{ID: "sub_behind", CustomerID: "cus_behind", Status: "past_due"}
	e.f.subs["sub_fine"] = Subscription{ID: "sub_fine", CustomerID: "cus_fine", Status: "active"}
	e.f.subs["sub_pending_old"] = Subscription{ID: "sub_pending_old", CustomerID: "cus_pending", Status: "incomplete_expired", Created: e.now.Add(-2 * time.Hour)}
	e.f.subs["sub_pending"] = Subscription{ID: "sub_pending", CustomerID: "cus_pending", Status: "active", PeriodEnd: end, Created: e.now.Add(-time.Hour)}

	// A paid invoice whose webhook was missed, one we already have, and one
	// outside the lookback window.
	e.f.invoices = []Invoice{
		{ID: "in_missed", CustomerID: "cus_fine", SubscriptionID: "sub_fine", Status: "paid", AmountPaid: 530, TaxCents: 30,
			PaidAt: time.Date(2026, 2, 28, 23, 59, 59, 0, time.UTC), Created: e.now.Add(-24 * time.Hour)},
		{ID: "in_have", CustomerID: "cus_fine", SubscriptionID: "sub_fine", Status: "paid", AmountPaid: 500,
			PaidAt: e.now.Add(-48 * time.Hour), Created: e.now.Add(-48 * time.Hour)},
		{ID: "in_ancient", CustomerID: "cus_fine", Status: "paid", AmountPaid: 500, Created: e.now.AddDate(0, -3, 0)},
	}
	e.f.charges["in_missed"] = &Charge{ID: "ch_missed", FeeCents: 45, FeeKnown: true}
	e.f.charges["in_have"] = &Charge{ID: "ch_have", FeeCents: 45, FeeKnown: true}
	if _, err := e.pool.Exec(ctx, `INSERT INTO membership_charges
		(user_id, stripe_invoice_id, stripe_charge_id, amount_cents, processing_fee_cents, charged_at, month)
		VALUES ($1, 'in_have', 'ch_have', 500, 45, $2, '2026-03-01')`, fine, e.now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}

	res, err := e.m.Reconcile(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.MembershipsFixed != 3 || res.ChargesInserted != 1 || res.Errors != 0 {
		t.Fatalf("result = %+v", res)
	}
	if got := e.mem(stale); got.Status != "canceled" {
		t.Errorf("stale = %+v", got)
	}
	if got := e.mem(behind); got.Status != "past_due" || got.Grace == nil || !got.Grace.Equal(e.now.Add(72*time.Hour)) {
		t.Errorf("behind = %+v", got)
	}
	if got := e.mem(fine); got.Status != "active" {
		t.Errorf("fine = %+v", got)
	}
	if got := e.mem(pending); got.Status != "active" || got.Sub == nil || *got.Sub != "sub_pending" || !got.PeriodEnd.Equal(end) {
		t.Errorf("pending = %+v", got)
	}
	missed := e.charge("in_missed")
	if missed.Amount != 500 || missed.Fee != 45 || *missed.ChargeID != "ch_missed" ||
		!missed.Month.Equal(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("missed charge = %+v", missed)
	}
	if n := e.count(`SELECT count(*) FROM membership_charges`); n != 2 {
		t.Errorf("charges = %d, want 2", n)
	}
	if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = 'membership.status' AND actor = 'system'
		AND details->>'source' = 'reconcile'`); n != 3 {
		t.Errorf("reconcile audit entries = %d, want 3", n)
	}

	// Running it again changes nothing.
	e.now = e.now.Add(time.Hour)
	res, err = e.m.Reconcile(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.MembershipsFixed != 0 || res.ChargesInserted != 0 || res.ChargesUpdated != 0 || res.Errors != 0 {
		t.Fatalf("second run = %+v", res)
	}
	if n := e.count(`SELECT count(*) FROM audit_entries WHERE action = 'membership.status'`); n != 3 {
		t.Errorf("audit entries after second run = %d", n)
	}
	if got := e.mem(behind); !got.Grace.Equal(e.now.Add(71 * time.Hour)) {
		t.Errorf("grace moved on the second run: %v", got.Grace)
	}

	// The worker runs the same thing.
	if err := (&reconcileWorker{m: e.m}).Work(ctx, &river.Job[ReconcileArgs]{}); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileCarriesOnPastErrors(t *testing.T) {
	e := setup(t)
	u := e.user("a@x.test")
	e.membership(u, "cus_1", ptr("sub_1"), "active")
	e.f.failGetSub = errors.New("boom")
	res, err := e.m.Reconcile(context.Background(), 0)
	if err != nil || res.Errors != 1 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if err := (&reconcileWorker{m: e.m}).Work(context.Background(), &river.Job[ReconcileArgs]{}); err == nil {
		t.Fatal("the worker should fail so the job is retried")
	}
}

// --- exported API -----------------------------------------------------------

func TestCreateTransferPassesIdempotencyKey(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, err := e.m.CreateTransfer(ctx, "acct_9", 1234, "payout-2026-02-artist9", "February")
	if err != nil {
		t.Fatal(err)
	}
	want := TransferParams{DestinationAccountID: "acct_9", AmountCents: 1234, Currency: "usd",
		IdempotencyKey: "payout-2026-02-artist9", Description: "February"}
	if len(e.f.transfers) != 1 || e.f.transfers[0] != want {
		t.Fatalf("transfers = %+v", e.f.transfers)
	}
	again, err := e.m.CreateTransfer(ctx, "acct_9", 1234, "payout-2026-02-artist9", "February")
	if err != nil || again != id || len(e.f.transfers) != 1 {
		t.Fatalf("repeat: id %q vs %q, %d transfers, %v", again, id, len(e.f.transfers), err)
	}
	for _, bad := range []struct {
		dest, key string
		amount    int64
	}{{"", "k", 1}, {"acct", "", 1}, {"acct", "k", 0}, {"acct", "k", -5}} {
		if _, err := e.m.CreateTransfer(ctx, bad.dest, bad.amount, bad.key, ""); err == nil {
			t.Errorf("CreateTransfer(%+v) succeeded", bad)
		}
	}
	if len(e.f.transfers) != 1 {
		t.Fatalf("invalid transfers reached Stripe")
	}
}

func TestMembershipPriceCached(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for range 3 {
		cents, cur, ok := e.m.MembershipPrice(ctx)
		if !ok || cents != 500 || cur != "usd" {
			t.Fatalf("price = %d %s %v", cents, cur, ok)
		}
	}
	if e.f.priceCalls != 1 {
		t.Fatalf("Stripe asked %d times, want 1", e.f.priceCalls)
	}
	// After the cache expires a failing refresh serves the last known price.
	e.now = e.now.Add(2 * time.Hour)
	e.f.price = nil
	if cents, _, ok := e.m.MembershipPrice(ctx); !ok || cents != 500 {
		t.Fatalf("stale price not served: %d %v", cents, ok)
	}
}

// --- the real client, against a local stand-in for the Stripe API -----------

type recordedCall struct {
	Method, Path, Query, Body, IdempotencyKey string
}

func localStripe(t *testing.T, respond func(r *http.Request) string) (Stripe, *[]recordedCall) {
	t.Helper()
	var calls []recordedCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls = append(calls, recordedCall{r.Method, r.URL.Path, r.URL.RawQuery, string(body), r.Header.Get("Idempotency-Key")})
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, respond(r))
	}))
	t.Cleanup(srv.Close)
	backends := stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		URL:               stripe.String(srv.URL),
		HTTPClient:        srv.Client(),
		MaxNetworkRetries: stripe.Int64(0),
		EnableTelemetry:   stripe.Bool(false),
		LeveledLogger:     &stripe.LeveledLogger{Level: stripe.LevelNull},
	})
	return NewStripeClient("sk_test_local", stripe.WithBackends(backends)), &calls
}

func TestRealClientTransferSendsIdempotencyKey(t *testing.T) {
	s, calls := localStripe(t, func(*http.Request) string { return `{"id":"tr_123","object":"transfer"}` })
	id, err := s.CreateTransfer(context.Background(), TransferParams{
		DestinationAccountID: "acct_1", AmountCents: 2500, Currency: "usd", IdempotencyKey: "payout-key-1", Description: "March"})
	if err != nil || id != "tr_123" {
		t.Fatalf("id %q err %v", id, err)
	}
	c := (*calls)[0]
	if c.Method != "POST" || c.Path != "/v1/transfers" || c.IdempotencyKey != "payout-key-1" {
		t.Fatalf("call = %+v", c)
	}
	for _, want := range []string{"amount=2500", "currency=usd", "destination=acct_1", "description=March"} {
		if !strings.Contains(c.Body, want) {
			t.Errorf("body %q lacks %q", c.Body, want)
		}
	}
}

func TestRealClientSubscriptionAndInvoiceCharge(t *testing.T) {
	s, calls := localStripe(t, func(r *http.Request) string {
		switch {
		case r.URL.Path == "/v1/subscriptions/sub_1":
			return `{"id":"sub_1","object":"subscription","customer":"cus_1","status":"past_due","created":1700000000,
				"cancel_at_period_end":true,"metadata":{"user_id":"u1"},
				"items":{"object":"list","data":[{"id":"si_1","current_period_start":1767225600,"current_period_end":1769904000}]}}`
		case r.URL.Path == "/v1/invoice_payments":
			return `{"object":"list","has_more":false,"data":[{"id":"inpay_1","object":"invoice_payment","status":"paid",
				"payment":{"type":"payment_intent","payment_intent":{"id":"pi_1","object":"payment_intent","latest_charge":"ch_1"}}}]}`
		case r.URL.Path == "/v1/charges/ch_1":
			return `{"id":"ch_1","object":"charge","amount":500,"amount_refunded":0,"disputed":false,
				"balance_transaction":{"id":"txn_1","object":"balance_transaction","fee":45}}`
		case r.URL.Path == "/v1/charges/ch_pending":
			return `{"id":"ch_pending","object":"charge","amount":500,"balance_transaction":null}`
		case r.URL.Path == "/v1/subscriptions/sub_missing":
			return ""
		}
		return `{}`
	})
	ctx := context.Background()

	sub, err := s.GetSubscription(ctx, "sub_1")
	if err != nil {
		t.Fatal(err)
	}
	want := Subscription{ID: "sub_1", CustomerID: "cus_1", Status: "past_due", CancelAtPeriodEnd: true, UserID: "u1",
		PeriodStart: time.Unix(1767225600, 0).UTC(), PeriodEnd: time.Unix(1769904000, 0).UTC(), Created: time.Unix(1700000000, 0).UTC()}
	if *sub != want {
		t.Fatalf("subscription = %+v", *sub)
	}

	ch, err := s.InvoiceCharge(ctx, "in_1", "")
	if err != nil {
		t.Fatal(err)
	}
	if ch == nil || *ch != (Charge{ID: "ch_1", FeeCents: 45, FeeKnown: true}) {
		t.Fatalf("charge = %+v", ch)
	}
	var sawList, sawCharge bool
	for _, c := range *calls {
		if c.Path == "/v1/invoice_payments" {
			sawList = strings.Contains(c.Query, "invoice=in_1") && strings.Contains(c.Query, "data.payment.payment_intent")
		}
		if c.Path == "/v1/charges/ch_1" {
			sawCharge = strings.Contains(c.Query, "balance_transaction")
		}
	}
	if !sawList || !sawCharge {
		t.Fatalf("calls = %+v", *calls)
	}

	pending, err := s.InvoiceCharge(ctx, "in_2", "ch_pending")
	if err != nil || pending == nil || pending.FeeKnown {
		t.Fatalf("pending charge = %+v, %v", pending, err)
	}
}

func TestRealClientNotFound(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"resource_missing","message":"No such subscription"}}`)
	}))
	defer srv.Close()
	backends := stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		URL: stripe.String(srv.URL), HTTPClient: srv.Client(), MaxNetworkRetries: stripe.Int64(0),
		EnableTelemetry: stripe.Bool(false), LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
	})
	s := NewStripeClient("sk_test_local", stripe.WithBackends(backends))
	if _, err := s.GetSubscription(context.Background(), "sub_missing"); !errors.Is(err, ErrStripeNotFound) {
		t.Fatalf("err = %v, want ErrStripeNotFound", err)
	}
}

// Stripe may name a user we no longer have, or a customer we never saw. The
// event is acknowledged (a retry could never succeed) and nothing is written.
func TestSubscriptionForUnknownUserIsAcknowledged(t *testing.T) {
	e := setup(t)
	e.f.subs["sub_1"] = Subscription{ID: "sub_1", CustomerID: "cus_ghost", Status: "active"}
	e.mustEvent("evt_1", "checkout.session.completed", map[string]any{
		"id": "cs_1", "mode": "subscription", "customer": "cus_ghost", "subscription": "sub_1",
		"client_reference_id": uuid.NewString(),
	})
	e.mustEvent("evt_2", "customer.subscription.updated", subObj("sub_1", "cus_ghost", "active"))
	e.mustEvent("evt_3", "customer.subscription.updated", subObj("sub_gone", "cus_ghost", "active"))
	if n := e.count(`SELECT count(*) FROM memberships`); n != 0 {
		t.Fatalf("memberships = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM stripe_events WHERE processed_at IS NOT NULL`); n != 3 {
		t.Fatalf("processed events = %d, want 3", n)
	}
}
