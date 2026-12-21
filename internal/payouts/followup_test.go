package payouts

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/danotchuuy/radio/internal/web"
)

// A charge recorded for a month that has already closed is allocated by the
// next close, exactly once, by the listening of its own month.
func TestLateChargeIsAllocatedByTheNextClose(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100000
	a, b := e.artist("a"), e.artist("b")
	onTime, late := e.user(), e.user()
	e.charge(onTime, "2026-10", 1000, 59)
	e.listen(onTime, a, "2026-10", 100)
	e.listen(late, a, "2026-10", 300) // October listening: 3:1 to A
	e.listen(late, b, "2026-10", 100)
	e.listen(late, b, "2026-11", 9999) // November listening must not be used for the October fee
	e.run("2026-10")

	// The October charge turns up after October closed.
	lateCharge := e.charge(late, "2026-10", 1000, 59)
	e.run("2026-10") // re-running the closed month does not pick it up
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations WHERE charge_id=$1`, lateCharge); n != 0 {
		t.Fatal("a closed month was reopened")
	}
	_, got, _ := e.request(member(late), "GET", "/api/me/allocations?month=2026-10", "")
	if got["feeCents"] != 0.0 {
		t.Fatalf("unallocated late charge shown in a closed month: %v", got)
	}

	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	s := e.run("2026-11").Summary
	if s.LateCharges != 1 || s.LateChargedCents != 1000 || s.Charges != 1 || s.DistributedCents != 800 {
		t.Fatalf("summary %+v", s)
	}
	// $8.00 by October's 300:100 → B 200, A 600; the rows belong to November.
	var amount, seconds int64
	var rowMonth time.Time
	e.scan(`SELECT amount_cents, seconds, month FROM monthly_allocations WHERE charge_id=$1 AND artist_id=$2`,
		[]any{lateCharge, a.ID}, &amount, &seconds, &rowMonth)
	if amount != 600 || seconds != 300 || !rowMonth.Equal(month("2026-11")) {
		t.Fatalf("A: %d %d %s", amount, seconds, rowMonth)
	}
	if got := e.int(`SELECT amount_cents FROM monthly_allocations WHERE charge_id=$1 AND artist_id=$2`, lateCharge, b.ID); got != 200 {
		t.Fatalf("B: %d", got)
	}
	var allocatedIn time.Time
	e.scan(`SELECT allocated_in_month FROM membership_charges WHERE id=$1`, []any{lateCharge}, &allocatedIn)
	if !allocatedIn.Equal(month("2026-11")) {
		t.Fatalf("allocated_in_month %s", allocatedIn)
	}
	if e.balance(a) != 800+600 || e.balance(b) != 200 {
		t.Fatalf("balances %d %d", e.balance(a), e.balance(b))
	}
	// The member now sees it under the month they paid for.
	_, got, _ = e.request(member(late), "GET", "/api/me/allocations?month=2026-10", "")
	if got["feeCents"] != 1000.0 || got["distributedCents"] != 800.0 || len(got["artists"].([]any)) != 2 {
		t.Fatalf("member report: %v", got)
	}

	// Exactly once: later closes and repeats add nothing.
	e.run("2026-11")
	e.now = time.Date(2027, 1, 5, 6, 0, 0, 0, time.UTC)
	if s := e.run("2026-12").Summary; s.LateCharges != 0 {
		t.Fatalf("picked up twice: %+v", s)
	}
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations WHERE charge_id=$1`, lateCharge); n != 2 {
		t.Fatalf("%d rows for the late charge", n)
	}
	if n := e.int(`SELECT COUNT(*) FROM membership_charges WHERE allocated_in_month IS NULL`); n != 0 {
		t.Fatalf("%d charges left unmarked", n)
	}

	// Refunded later, it is reversed like any other charge.
	e.exec(`UPDATE membership_charges SET refunded_cents = amount_cents WHERE id=$1`, lateCharge)
	e.now = time.Date(2027, 2, 5, 6, 0, 0, 0, time.UTC)
	if s := e.run("2027-01").Summary; s.ReversedCharges != 1 || s.ReversedCents != 800 {
		t.Fatalf("reversal: %+v", s)
	}
	if e.balance(a) != 800 || e.balance(b) != 0 {
		t.Fatalf("after refund %d %d", e.balance(a), e.balance(b))
	}
}

// Every charge a close handles is marked, including the ones it skips.
func TestCloseMarksEveryChargeItHandles(t *testing.T) {
	e := newEnv(t)
	a := e.artist("a")
	u := e.user()
	e.listen(u, a, "2026-10", 100)
	e.charge(u, "2026-10", 1000, 59)
	refunded := e.charge(e.user(), "2026-10", 1000, 59)
	e.exec(`UPDATE membership_charges SET refunded_cents = amount_cents WHERE id=$1`, refunded)
	e.charge(e.user(), "2026-10", 40, 59) // nothing left after the fee
	lateRefunded := e.charge(e.user(), "2026-09", 1000, 59)
	e.exec(`UPDATE membership_charges SET disputed = true WHERE id=$1`, lateRefunded)
	e.exec(`INSERT INTO monthly_closes (month) VALUES ('2026-09-01')`)
	untouched := e.charge(e.user(), "2026-08", 1000, 59) // its month never closed: not this close's business

	s := e.run("2026-10").Summary
	if s.LateCharges != 1 || s.ExcludedCharges != 2 || s.Charges != 2 {
		t.Fatalf("summary %+v", s)
	}
	if n := e.int(`SELECT COUNT(*) FROM membership_charges WHERE allocated_in_month = '2026-10-01'`); n != 4 {
		t.Fatalf("%d charges marked", n)
	}
	if n := e.int(`SELECT COUNT(*) FROM membership_charges WHERE id=$1 AND allocated_in_month IS NULL`, untouched); n != 1 {
		t.Fatal("a charge from an unclosed month was marked")
	}
}

func TestSuspendedArtistIsNotPaid(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)
	e.exec(`UPDATE artists SET suspended_at = now() WHERE id=$1`, a.ID)
	res := e.run("2026-10")
	if res.PayoutsPaid != 0 || e.tr.callCount() != 0 || e.balance(a) != 800 {
		t.Fatalf("%+v balance %d", res, e.balance(a))
	}
	if _, _, ok := e.payout(a, "2026-10"); ok {
		t.Fatal("payout row created for a suspended artist")
	}

	// A failed payout is not retried while suspended either.
	e.exec(`UPDATE artists SET suspended_at = NULL WHERE id=$1`, a.ID)
	e.tr.before = func(transferCall) error { return errors.New("no") }
	e.run("2026-10")
	e.tr.before = nil
	e.exec(`UPDATE artists SET suspended_at = now() WHERE id=$1`, a.ID)
	e.run("2026-10")
	if status, _, _ := e.payout(a, "2026-10"); status != "failed" || e.tr.movedTo(a.Account) != 0 {
		t.Fatalf("status %s", status)
	}
	// Reinstated, the balance is paid.
	e.exec(`UPDATE artists SET suspended_at = NULL WHERE id=$1`, a.ID)
	e.run("2026-10")
	if e.tr.movedTo(a.Account) != 800 {
		t.Fatalf("moved %d", e.tr.movedTo(a.Account))
	}
}

type fakeBackfiller struct {
	e     *env
	since []time.Time
	err   error
}

func (f *fakeBackfiller) BackfillFees(ctx context.Context, since time.Time) (int, error) {
	f.since = append(f.since, since)
	if f.err != nil {
		return 0, f.err
	}
	tag, err := f.e.pool.Exec(ctx, `UPDATE membership_charges SET processing_fee_cents = 45, processing_fee_estimated = false
	                                 WHERE processing_fee_estimated AND charged_at >= $1`, since)
	return int(tag.RowsAffected()), err
}

func TestFeeBackfillBeforeClose(t *testing.T) {
	e := newEnv(t)
	a := e.artist("a")
	u := e.user()
	charge := e.charge(u, "2026-10", 500, 44) // an estimate, a cent off
	e.exec(`UPDATE membership_charges SET processing_fee_estimated = true WHERE id=$1`, charge)
	e.listen(u, a, "2026-10", 100)
	f := &fakeBackfiller{e: e}
	e.m.SetFeeBackfiller(f)

	s := e.run("2026-10").Summary
	if len(f.since) != 1 || !f.since[0].Equal(month("2026-10")) {
		t.Fatalf("backfill calls %v", f.since)
	}
	if s.EstimatedFeeCharges != 0 || s.ProcessingCents != 45 || s.DistributedCents != 387 {
		t.Fatalf("closed on the estimate: %+v", s)
	}
	e.run("2026-10") // already closed: nothing to settle
	if len(f.since) != 1 {
		t.Fatalf("backfill called for a closed month: %v", f.since)
	}

	// A failing backfill does not stop the close; the estimate is counted.
	charge = e.charge(u, "2026-11", 500, 44)
	e.exec(`UPDATE membership_charges SET processing_fee_estimated = true WHERE id=$1`, charge)
	e.listen(u, a, "2026-11", 100)
	f.err = errors.New("provider down")
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	s = e.run("2026-11").Summary
	if len(f.since) != 2 || s.EstimatedFeeCharges != 1 || s.ProcessingCents != 44 {
		t.Fatalf("calls %v summary %+v", f.since, s)
	}
}

type fakeNotifier struct {
	calls []NoticeArgs
	err   error
}

func (f *fakeNotifier) PayoutSent(ctx context.Context, artistID uuid.UUID, m time.Time, amountCents int64, payoutID uuid.UUID) error {
	f.calls = append(f.calls, NoticeArgs{payoutID, artistID, formatMonth(m), amountCents})
	return f.err
}

func (e *env) withRiver() {
	e.t.Helper()
	client, err := river.NewClient(riverpgxv5.New(e.pool), &river.Config{})
	if err != nil {
		e.t.Fatal(err)
	}
	e.m.d.River = client
}

func (e *env) notices() []NoticeArgs {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT args FROM river_job WHERE kind='payouts_notice' ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []NoticeArgs
	for rows.Next() {
		var raw []byte
		var a NoticeArgs
		if err := rows.Scan(&raw); err != nil {
			e.t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

func TestPayoutNotice(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	e.withRiver()
	a, b := e.artist("a"), e.artist("b")
	for _, target := range []testArtist{a, b} {
		u := e.user()
		e.charge(u, "2026-10", 1000, 59)
		e.listen(u, target, "2026-10", 100)
	}
	n := &fakeNotifier{}
	e.m.SetNotifier(n)
	// B's transfer is refused: no notice for a payout that was not paid.
	e.tr.before = func(c transferCall) error {
		if c.Destination == b.Account {
			return errors.New("refused")
		}
		return nil
	}
	e.run("2026-10")
	var payoutID uuid.UUID
	e.scan(`SELECT id FROM payouts WHERE artist_id=$1`, []any{a.ID}, &payoutID)
	want := NoticeArgs{PayoutID: payoutID, ArtistID: a.ID, Month: "2026-10", AmountCents: 800}
	if got := e.notices(); len(got) != 1 || got[0] != want {
		t.Fatalf("queued notices %+v", got)
	}
	// Repeat runs queue nothing more: one notice per payout.
	e.run("2026-10")
	if got := e.notices(); len(got) != 1 {
		t.Fatalf("%d notices after a repeat run", len(got))
	}

	// The job hands the notice to the notifier.
	w := &noticeWorker{m: e.m}
	job := &river.Job[NoticeArgs]{Args: want}
	if err := w.Work(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if len(n.calls) != 1 || n.calls[0] != want {
		t.Fatalf("notifier calls %+v", n.calls)
	}
	// A mail failure fails only the notice job; the payout stays paid.
	n.err = errors.New("mail down")
	if err := w.Work(context.Background(), job); err == nil {
		t.Fatal("expected the job to report the failure so it is retried")
	}
	if status, _, _ := e.payout(a, "2026-10"); status != "paid" {
		t.Fatalf("payout %s", status)
	}
	// No notifier: the job is a no-op, and nothing is queued for new payouts.
	e.m.SetNotifier(nil)
	if err := w.Work(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	e.tr.before = nil
	e.run("2026-10") // retries B's failed payout
	if status, _, _ := e.payout(b, "2026-10"); status != "paid" {
		t.Fatalf("B %s", status)
	}
	if got := e.notices(); len(got) != 1 {
		t.Fatalf("%d notices with no notifier", len(got))
	}
}

// A payout whose outcome is unknown is asked about again only while the
// provider still remembers the key; after that a person settles it.
func TestStalePendingPayoutNeedsAPerson(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	e.withRiver()
	n := &fakeNotifier{}
	e.m.SetNotifier(n)
	admin := web.Identity{UserID: e.user(), IsAdmin: true}
	a, b := e.artist("a"), e.artist("b")
	for _, target := range []testArtist{a, b} {
		u := e.user()
		e.charge(u, "2026-10", 1000, 59)
		e.listen(u, target, "2026-10", 100)
	}
	e.tr.before = func(transferCall) error { return context.DeadlineExceeded }
	res := e.run("2026-10")
	if res.PayoutsUnresolved != 2 {
		t.Fatalf("%+v", res)
	}
	e.tr.before = nil
	calls := e.tr.callCount()
	var pa, pb uuid.UUID
	e.scan(`SELECT id FROM payouts WHERE artist_id=$1`, []any{a.ID}, &pa)
	e.scan(`SELECT id FROM payouts WHERE artist_id=$1`, []any{b.ID}, &pb)

	// Twenty-one hours on, neither is retried.
	e.now = e.now.Add(21 * time.Hour)
	for i := 0; i < 2; i++ {
		res = e.run("2026-10")
		if len(res.PayoutsNeedReview) != 2 || res.PayoutsPaid != 0 || e.tr.callCount() != calls {
			t.Fatalf("stale payout retried: %+v, %d calls", res, e.tr.callCount())
		}
	}
	if status, _, _ := e.payout(a, "2026-10"); status != "pending" || e.balance(a) != 0 {
		t.Fatalf("status %s balance %d", status, e.balance(a))
	}
	// Raised once in the audit log, however many runs see it.
	if got := e.int(`SELECT COUNT(*) FROM audit_entries WHERE action='payout.needs_review'`); got != 2 {
		t.Fatalf("%d needs_review entries", got)
	}
	// The daily job reports it without failing.
	w := &runWorker{m: e.m}
	if err := w.Work(context.Background(), &river.Job[RunArgs]{Args: RunArgs{Month: "2026-10"}}); err != nil {
		t.Fatalf("job failed on payouts awaiting review: %v", err)
	}

	path := func(id uuid.UUID) string { return "/api/admin/payouts/" + id.String() + "/resolve" }
	for body, want := range map[string]int{`{"outcome":"paid"}`: 422, `{"outcome":"paid","transferId":"  "}`: 422, `{"outcome":"lost"}`: 422, `{`: 400} {
		if code, _, _ := e.request(admin, "POST", path(pa), body); code != want {
			t.Errorf("%s: %d, want %d", body, code, want)
		}
	}
	if code, _, _ := e.request(admin, "POST", path(uuid.New()), `{"outcome":"failed"}`); code != 404 {
		t.Fatalf("unknown payout: %d", code)
	}
	for _, id := range []web.Identity{{}, member(e.user()), artistIdentity(a)} {
		if code, _, _ := e.request(id, "POST", path(pa), `{"outcome":"failed"}`); code != 401 && code != 403 {
			t.Fatalf("non-admin resolved a payout: %d", code)
		}
	}

	// A: the person found the transfer at the provider.
	code, got, raw := e.request(admin, "POST", path(pa), `{"outcome":"paid","transferId":"tr_found"}`)
	if code != 200 || got["status"] != "paid" || got["id"] != pa.String() || got["amountCents"] != 800.0 || got["paidAt"] == nil {
		t.Fatalf("%d %s", code, raw)
	}
	var transferID string
	e.scan(`SELECT stripe_transfer_id FROM payouts WHERE id=$1`, []any{pa}, &transferID)
	if transferID != "tr_found" {
		t.Fatalf("transfer id %q", transferID)
	}
	if notices := e.notices(); len(notices) != 1 || notices[0].PayoutID != pa {
		t.Fatalf("notices %+v", notices)
	}
	if code, _, _ := e.request(admin, "POST", path(pa), `{"outcome":"failed"}`); code != 409 {
		t.Fatalf("resolving a paid payout: %d", code)
	}

	// B: no transfer was made. The amount returns to the balance and the next run pays it.
	if code, got, raw := e.request(admin, "POST", path(pb), `{"outcome":"failed"}`); code != 200 || got["status"] != "failed" || got["paidAt"] != nil {
		t.Fatalf("%d %s", code, raw)
	}
	if e.balance(b) != 800 {
		t.Fatalf("balance %d", e.balance(b))
	}
	if got := e.int(`SELECT COUNT(*) FROM audit_entries WHERE action LIKE 'payout.resolved.%' AND actor_user_id=$1`, admin.UserID); got != 2 {
		t.Fatalf("%d resolution audit entries", got)
	}
	res = e.run("2026-10")
	if res.PayoutsPaid != 1 || len(res.PayoutsNeedReview) != 0 || e.tr.movedTo(b.Account) != 800 || e.tr.movedTo(a.Account) != 0 {
		t.Fatalf("%+v", res)
	}
}

// Inside the window, an unknown outcome is still retried automatically.
func TestPendingPayoutRetriedWithinTheWindow(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)
	e.tr.before = func(transferCall) error { return context.DeadlineExceeded }
	e.run("2026-10")
	e.tr.before = nil
	e.now = e.now.Add(19 * time.Hour)
	res := e.run("2026-10")
	if res.PayoutsPaid != 1 || len(res.PayoutsNeedReview) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestResolvePayoutRefusedDuringARun(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)
	var resolveErr error
	e.tr.before = func(transferCall) error {
		var id uuid.UUID
		e.scan(`SELECT id FROM payouts`, nil, &id)
		resolveErr = e.m.ResolvePayout(context.Background(), id, uuid.New(), "failed", "")
		return nil
	}
	res := e.run("2026-10")
	var we *web.Error
	if !errors.As(resolveErr, &we) || we.Status != 409 {
		t.Fatalf("resolve during a run: %v", resolveErr)
	}
	if res.PayoutsPaid != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestAdminPayoutsList(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	admin := web.Identity{UserID: e.user(), IsAdmin: true}
	paid, stuck, refused := e.artist("paid"), e.artist("stuck"), e.artist("refused")
	for _, target := range []testArtist{paid, stuck, refused} {
		u := e.user()
		e.charge(u, "2026-10", 1000, 59)
		e.listen(u, target, "2026-10", 100)
	}
	e.tr.before = func(c transferCall) error {
		switch c.Destination {
		case stuck.Account:
			return context.DeadlineExceeded
		case refused.Account:
			return errors.New("account restricted")
		}
		return nil
	}
	e.run("2026-10")

	list := func(query string) []map[string]any {
		t.Helper()
		code, got, raw := e.request(admin, "GET", "/api/admin/payouts"+query, "")
		if code != 200 {
			t.Fatalf("%s: %d %s", query, code, raw)
		}
		var out []map[string]any
		for _, it := range got["items"].([]any) {
			out = append(out, it.(map[string]any))
		}
		return out
	}
	if all := list(""); len(all) != 3 {
		t.Fatalf("all: %v", all)
	}
	// Inside the retry window a pending payout does not need a person yet.
	pending := list("?status=pending")
	if len(pending) != 1 || pending[0]["needsReview"] != false || pending[0]["artist"].(map[string]any)["slug"] != "stuck" {
		t.Fatalf("pending: %v", pending)
	}
	p := list("?status=paid")
	if len(p) != 1 {
		t.Fatalf("paid: %v", p)
	}
	wantPaid := map[string]any{
		"month": "2026-10", "amountCents": 800.0, "status": "paid", "paidAt": "2026-11-05T06:00:00Z",
		"needsReview": false, "failureReason": nil, "createdAt": "2026-11-05T06:00:00Z",
		"stripeTransferId": "tr_payout:2026-10:" + paid.ID.String(),
	}
	for k, v := range wantPaid {
		if p[0][k] != v {
			t.Errorf("paid %s = %v, want %v", k, p[0][k], v)
		}
	}
	card := p[0]["artist"].(map[string]any)
	if card["id"] != paid.ID.String() || card["name"] != "PAID" || card["imageUrl"] != "https://media.test/art/img-paid" || len(p[0]) != 10 {
		t.Fatalf("paid item: %v", p[0])
	}
	f := list("?status=failed")
	if len(f) != 1 || f[0]["failureReason"] != "account restricted" || f[0]["stripeTransferId"] != nil || f[0]["paidAt"] != nil || f[0]["needsReview"] != false {
		t.Fatalf("failed: %v", f)
	}

	// Past the window the pending payout is marked for review, and only it.
	e.now = e.now.Add(21 * time.Hour)
	pending = list("?status=pending&month=2026-10")
	if len(pending) != 1 || pending[0]["needsReview"] != true {
		t.Fatalf("stale pending: %v", pending)
	}
	for _, it := range list("") {
		if it["needsReview"] == true && it["status"] != "pending" {
			t.Fatalf("needsReview on a %v payout", it["status"])
		}
	}
	// Month filter, paging, validation.
	if got := list("?month=2026-09"); len(got) != 0 {
		t.Fatalf("other month: %v", got)
	}
	_, got, _ := e.request(admin, "GET", "/api/admin/payouts?limit=2", "")
	if len(got["items"].([]any)) != 2 || got["next"] != "2" {
		t.Fatalf("page: %v", got)
	}
	_, got, _ = e.request(admin, "GET", "/api/admin/payouts?limit=2&cursor=2", "")
	if len(got["items"].([]any)) != 1 || got["next"] != "" {
		t.Fatalf("page 2: %v", got)
	}
	for _, q := range []string{"?status=held", "?month=October"} {
		if code, _, _ := e.request(admin, "GET", "/api/admin/payouts"+q, ""); code != 422 {
			t.Errorf("%s: %d", q, code)
		}
	}
}
