package payouts

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The design's worked example, from a charge and play sessions to ledger rows
// and a transfer: $5.00 − 45¢ processing − 68¢ site share = $3.87, split
// 6 hours to 2 hours as $2.90 and $0.97.
func TestWorkedExampleEndToEnd(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a, b := e.artist("a"), e.artist("b")
	member := e.user()
	charge := e.charge(member, "2026-10", 500, 45)

	// Six hours with A over three sessions, two hours with B.
	e.listen(member, a, "2026-10", 3*3600)
	e.listen(member, a, "2026-10", 2*3600)
	e.listenAt(member, a, a.Track, month("2026-10"), 3600, nil) // first instant of the month counts
	e.listen(member, b, "2026-10", 2*3600)
	// None of these count: uncredited, the month before, the month after.
	e.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, seconds_listened, credited_seconds)
	        VALUES ($1, $2, $3, $4, 9000, 0)`, member, b.Track, b.ID, month("2026-10").Add(48*time.Hour))
	e.listenAt(member, b, b.Track, month("2026-10").Add(-time.Second), 50000, nil)
	e.listenAt(member, b, b.Track, month("2026-11"), 50000, nil)

	res := e.run("2026-10")
	if !res.ClosedNow || res.Summary == nil {
		t.Fatalf("month not closed: %+v", res)
	}
	s := res.Summary
	if s.Charges != 1 || s.ChargedCents != 500 || s.ProcessingCents != 45 || s.SiteShareCents != 68 ||
		s.DistributedCents != 387 || s.ListeningCents != 387 || s.Allocations != 2 || s.UnallocatedCents != 0 {
		t.Fatalf("summary: %+v", s)
	}

	var seconds, cents int64
	var kind, status string
	e.scan(`SELECT seconds, amount_cents, kind, status FROM monthly_allocations WHERE artist_id=$1 AND charge_id=$2 AND user_id=$3`,
		[]any{a.ID, charge, member}, &seconds, &cents, &kind, &status)
	if seconds != 6*3600 || cents != 290 || kind != "listening" || status != "final" {
		t.Fatalf("A: %d s %d¢ %s %s", seconds, cents, kind, status)
	}
	e.scan(`SELECT seconds, amount_cents FROM monthly_allocations WHERE artist_id=$1`, []any{b.ID}, &seconds, &cents)
	if seconds != 2*3600 || cents != 97 {
		t.Fatalf("B: %d s %d¢", seconds, cents)
	}

	// A is over the minimum and is paid; B's 97¢ carries forward.
	if res.PayoutsPaid != 1 || res.PaidCents != 290 {
		t.Fatalf("payouts: %+v", res)
	}
	if len(e.tr.calls) != 1 {
		t.Fatalf("transfer calls: %+v", e.tr.calls)
	}
	want := transferCall{a.Account, 290, "payout:2026-10:" + a.ID.String(), "Test Site payout 2026-10"}
	if e.tr.calls[0] != want {
		t.Fatalf("transfer: got %+v want %+v", e.tr.calls[0], want)
	}
	var transferID string
	var paidAt time.Time
	e.scan(`SELECT status, amount_cents, stripe_transfer_id, paid_at FROM payouts WHERE artist_id=$1 AND month='2026-10-01'`,
		[]any{a.ID}, &status, &cents, &transferID, &paidAt)
	if status != "paid" || cents != 290 || transferID != "tr_"+want.Key || !paidAt.Equal(e.now) {
		t.Fatalf("payout row: %s %d %s %s", status, cents, transferID, paidAt)
	}
	if _, _, ok := e.payout(b, "2026-10"); ok {
		t.Fatal("B should have no payout row")
	}
	if e.balance(a) != 0 || e.balance(b) != 97 {
		t.Fatalf("balances: A %d B %d", e.balance(a), e.balance(b))
	}

	// The close and the payout are in the audit log; the summary is stored.
	if n := e.int(`SELECT COUNT(*) FROM audit_entries WHERE actor='payout-run' AND action='payout.run.closed' AND subject_id='2026-10'`); n != 1 {
		t.Fatalf("close audit entries: %d", n)
	}
	if n := e.int(`SELECT COUNT(*) FROM audit_entries WHERE action='payout.paid' AND details->>'transfer_id' = $1`, transferID); n != 1 {
		t.Fatalf("payout audit entries: %d", n)
	}
	var stored []byte
	e.scan(`SELECT summary FROM monthly_closes WHERE month='2026-10-01'`, nil, &stored)
	var back CloseSummary
	if err := json.Unmarshal(stored, &back); err != nil || back != *s {
		t.Fatalf("stored summary %s (%v)", stored, err)
	}
}

func TestRepeatRunChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a, b := e.artist("a"), e.artist("b")
	for i := 0; i < 5; i++ {
		u := e.user()
		e.charge(u, "2026-10", 500, 45)
		e.listen(u, a, "2026-10", 1000*(i+1))
		e.listen(u, b, "2026-10", 700)
	}
	e.charge(e.user(), "2026-10", 500, 45) // a member who did not listen
	e.run("2026-10")
	before := e.ledger()
	calls := e.tr.callCount()
	if calls != 2 {
		t.Fatalf("expected a transfer per artist, got %d", calls)
	}

	// Data arriving after the close must not reopen the month.
	late := e.user()
	e.listen(late, b, "2026-10", 99999)

	for i := 0; i < 3; i++ {
		res := e.run("2026-10")
		if res.ClosedNow || res.PayoutsPaid != 0 || res.PayoutsFailed != 0 {
			t.Fatalf("repeat run did something: %+v", res)
		}
	}
	if after := e.ledger(); after != before {
		t.Fatalf("ledger changed on repeat run:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if e.tr.callCount() != calls {
		t.Fatalf("repeat run called the transferer again: %d calls", e.tr.callCount())
	}
	// Every cent of every charge is accounted for.
	if got := e.int(`SELECT SUM(amount_cents)::bigint FROM monthly_allocations`); got != 6*387 {
		t.Fatalf("allocated %d, want %d", got, 6*387)
	}
}

func TestClosedMonthIsNeverRecomputed(t *testing.T) {
	e := newEnv(t)
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)
	e.run("2026-10")
	// A charge that turns up for the closed month later is not allocated.
	u2 := e.user()
	e.charge(u2, "2026-10", 1000, 59)
	e.listen(u2, a, "2026-10", 100)
	e.cfg.SiteShareBPS = 5000 // nor does a changed setting rewrite history
	e.run("2026-10")
	if got := e.allocated(a, "2026-10", "listening"); got != 800 {
		t.Fatalf("allocated %d, want 800", got)
	}
}

func TestConcurrentRunsDoNotOverlap(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)
	// Slow the transfer down so the runs would overlap without the lock.
	e.tr.after = func(transferCall) { time.Sleep(200 * time.Millisecond) }

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.m.RunMonth(context.Background(), month("2026-10"))
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if e.tr.callCount() != 1 || e.tr.movedTo(a.Account) != 800 {
		t.Fatalf("calls %d, moved %d", e.tr.callCount(), e.tr.movedTo(a.Account))
	}
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations`); n != 1 {
		t.Fatalf("%d allocation rows", n)
	}
}

// A crash after the provider moved the money but before the payout was marked
// paid: the next run asks again with the same key and the money moves once.
func TestCrashBetweenTransferAndMarkingPaid(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)

	e.tr.after = func(transferCall) { panic("power cut") }
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected the crash")
			}
		}()
		_, _ = e.m.RunMonth(context.Background(), month("2026-10"))
	}()
	if status, amount, _ := e.payout(a, "2026-10"); status != "pending" || amount != 800 {
		t.Fatalf("after crash: %s %d", status, amount)
	}
	// The pending payout is counted, so nothing else could pay it meanwhile.
	if e.balance(a) != 0 {
		t.Fatalf("balance %d while payout pending", e.balance(a))
	}

	e.tr.after = nil
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second) // a leaked run lock would hang here
	defer cancel()
	res, err := e.m.RunMonth(ctx, month("2026-10"))
	if err != nil {
		t.Fatal(err)
	}
	if res.ClosedNow || res.PayoutsPaid != 1 {
		t.Fatalf("recovery run: %+v", res)
	}
	if status, _, _ := e.payout(a, "2026-10"); status != "paid" {
		t.Fatalf("status %s", status)
	}
	if len(e.tr.calls) != 2 || e.tr.calls[0] != e.tr.calls[1] {
		t.Fatalf("the retry must repeat the first request exactly: %+v", e.tr.calls)
	}
	if e.tr.movedTo(a.Account) != 800 {
		t.Fatalf("moved %d", e.tr.movedTo(a.Account))
	}
	if n := e.int(`SELECT COUNT(*) FROM payouts`); n != 1 {
		t.Fatalf("%d payout rows", n)
	}
}

// A crash after the payout row was committed but before the provider was reached.
func TestCrashBeforeTransfer(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)

	e.tr.before = func(transferCall) error { panic("power cut") }
	func() {
		defer func() { _ = recover() }()
		_, _ = e.m.RunMonth(context.Background(), month("2026-10"))
	}()
	if status, _, _ := e.payout(a, "2026-10"); status != "pending" {
		t.Fatalf("status %s", status)
	}
	if e.tr.movedTo(a.Account) != 0 {
		t.Fatal("money moved")
	}
	e.tr.before = nil
	e.run("2026-10")
	if status, _, _ := e.payout(a, "2026-10"); status != "paid" || e.tr.movedTo(a.Account) != 800 {
		t.Fatalf("status %s moved %d", status, e.tr.movedTo(a.Account))
	}
}

// A run cut short (shutdown, timeout) leaves the payout pending, not failed,
// because the transfer may have gone through.
func TestInterruptedTransferStaysPending(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)

	e.tr.before = func(transferCall) error { return context.DeadlineExceeded }
	res := e.run("2026-10")
	if res.PayoutsUnresolved != 1 || res.PayoutsFailed != 0 {
		t.Fatalf("%+v", res)
	}
	if status, _, _ := e.payout(a, "2026-10"); status != "pending" {
		t.Fatalf("status %s", status)
	}
	e.tr.before = nil
	e.run("2026-10")
	if status, _, _ := e.payout(a, "2026-10"); status != "paid" || e.tr.movedTo(a.Account) != 800 {
		t.Fatalf("status %s moved %d", status, e.tr.movedTo(a.Account))
	}
}

func TestFailedPayoutIsRetriedWithTheSameKey(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)

	e.tr.before = func(transferCall) error { return errors.New("account restricted") }
	res := e.run("2026-10")
	if res.PayoutsFailed != 1 || res.PayoutsPaid != 0 {
		t.Fatalf("%+v", res)
	}
	var reason string
	e.scan(`SELECT failure_reason FROM payouts WHERE artist_id=$1`, []any{a.ID}, &reason)
	if status, _, _ := e.payout(a, "2026-10"); status != "failed" || reason != "account restricted" {
		t.Fatalf("status %s reason %q", status, reason)
	}
	if e.balance(a) != 800 {
		t.Fatalf("a failed payout must return to the balance, got %d", e.balance(a))
	}
	if n := e.int(`SELECT COUNT(*) FROM audit_entries WHERE action='payout.failed'`); n != 1 {
		t.Fatalf("%d failure audit entries", n)
	}

	// Next month's run retries October's payout first, same key and amount,
	// then pays November's earnings as a payout of its own.
	e.tr.before = nil
	e.charge(u, "2026-11", 1000, 59)
	e.listen(u, a, "2026-11", 100)
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	res = e.run("2026-11")
	if res.PayoutsPaid != 2 || res.PaidCents != 1600 {
		t.Fatalf("%+v", res)
	}
	if e.tr.calls[0].Key != e.tr.calls[1].Key || e.tr.calls[0].AmountCents != e.tr.calls[1].AmountCents {
		t.Fatalf("retry changed the request: %+v", e.tr.calls)
	}
	if e.tr.calls[2].Key != "payout:2026-11:"+a.ID.String() || e.tr.calls[2].AmountCents != 800 {
		t.Fatalf("november payout: %+v", e.tr.calls[2])
	}
	if e.tr.movedTo(a.Account) != 1600 || e.balance(a) != 0 {
		t.Fatalf("moved %d balance %d", e.tr.movedTo(a.Account), e.balance(a))
	}
}

// A failed payout is not retried once the artist is no longer owed that much.
func TestFailedPayoutNotRetriedWhenBalanceFell(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	charge := e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)
	e.tr.before = func(transferCall) error { return errors.New("no") }
	e.run("2026-10")
	e.tr.before = nil

	e.exec(`UPDATE membership_charges SET refunded_cents = amount_cents, refunded_at = now() WHERE id=$1`, charge)
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	res := e.run("2026-11")
	if res.PayoutsPaid != 0 || e.tr.movedTo(a.Account) != 0 {
		t.Fatalf("%+v moved %d", res, e.tr.movedTo(a.Account))
	}
	if status, _, _ := e.payout(a, "2026-10"); status != "failed" {
		t.Fatalf("status %s", status)
	}
	if e.balance(a) != 0 {
		t.Fatalf("balance %d", e.balance(a))
	}
}

func TestMinimumBalanceCarriesForward(t *testing.T) {
	e := newEnv(t) // minimum $10
	a := e.artist("a")
	u := e.user()

	e.charge(u, "2026-10", 1000, 59) // $8.00 distributable
	e.listen(u, a, "2026-10", 100)
	res := e.run("2026-10")
	if res.PayoutsPaid != 0 || e.tr.callCount() != 0 {
		t.Fatalf("paid below the minimum: %+v", res)
	}
	if _, _, ok := e.payout(a, "2026-10"); ok {
		t.Fatal("no payout row expected below the minimum")
	}
	if e.balance(a) != 800 {
		t.Fatalf("balance %d", e.balance(a))
	}

	e.charge(u, "2026-11", 1000, 59)
	e.listen(u, a, "2026-11", 100)
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	res = e.run("2026-11")
	if res.PayoutsPaid != 1 || res.PaidCents != 1600 {
		t.Fatalf("%+v", res)
	}
	if status, amount, _ := e.payout(a, "2026-11"); status != "paid" || amount != 1600 {
		t.Fatalf("%s %d", status, amount)
	}
	if e.balance(a) != 0 {
		t.Fatalf("balance %d", e.balance(a))
	}
}

func TestBlockedArtistsCarryForward(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	paused, unverified, unconnected, ok := e.artist("paused"), e.artist("unverified"), e.artist("unconnected"), e.artist("ok")
	e.exec(`UPDATE artists SET payouts_paused = true WHERE id=$1`, paused.ID)
	e.exec(`UPDATE artists SET payouts_enabled = false WHERE id=$1`, unverified.ID)
	e.exec(`UPDATE artists SET stripe_account_id = NULL WHERE id=$1`, unconnected.ID)
	for _, a := range []testArtist{paused, unverified, unconnected, ok} {
		u := e.user()
		e.charge(u, "2026-10", 1000, 59)
		e.listen(u, a, "2026-10", 100)
	}
	res := e.run("2026-10")
	if res.PayoutsPaid != 1 || e.tr.callCount() != 1 || e.tr.calls[0].Destination != ok.Account {
		t.Fatalf("%+v %+v", res, e.tr.calls)
	}
	for _, a := range []testArtist{paused, unverified, unconnected} {
		if e.balance(a) != 800 {
			t.Fatalf("blocked artist balance %d", e.balance(a))
		}
	}
	// Unblocked, the artist is paid by the next run of the same month.
	e.exec(`UPDATE artists SET payouts_paused = false WHERE id=$1`, paused.ID)
	res = e.run("2026-10")
	if res.PayoutsPaid != 1 || e.tr.movedTo(paused.Account) != 800 {
		t.Fatalf("%+v", res)
	}
}

// A refund after the month closed is reversed in the next month that closes,
// which can leave the artist owing; nothing is transferred until later
// earnings cover it.
func TestRefundReversalMakesBalanceNegative(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 500
	a := e.artist("a")
	u := e.user()
	charge := e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)
	e.run("2026-10")
	if e.tr.movedTo(a.Account) != 800 {
		t.Fatalf("october not paid: %d", e.tr.movedTo(a.Account))
	}

	e.exec(`UPDATE membership_charges SET refunded_cents = amount_cents, refunded_at = now() WHERE id=$1`, charge)
	// Re-running the closed month does not reverse anything.
	e.run("2026-10")
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations WHERE kind='reversal'`); n != 0 {
		t.Fatal("reversal written into a closed month")
	}

	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	res := e.run("2026-11")
	if res.Summary.ReversedCharges != 1 || res.Summary.ReversedCents != 800 {
		t.Fatalf("summary %+v", res.Summary)
	}
	if got := e.allocated(a, "2026-11", "reversal"); got != -800 {
		t.Fatalf("reversal %d", got)
	}
	if got := e.allocated(a, "2026-10", "listening"); got != 800 {
		t.Fatalf("october rewritten: %d", got)
	}
	var reversedIn time.Time
	e.scan(`SELECT reversed_in_month FROM membership_charges WHERE id=$1`, []any{charge}, &reversedIn)
	if !reversedIn.Equal(month("2026-11")) {
		t.Fatalf("reversed_in_month %s", reversedIn)
	}
	if e.balance(a) != -800 {
		t.Fatalf("balance %d", e.balance(a))
	}
	if res.PayoutsPaid != 0 || e.tr.callCount() != 1 {
		t.Fatalf("a negative balance produced a transfer: %+v", res)
	}

	// December earns $8: the balance returns to zero, still no transfer, and
	// the charge is not reversed a second time.
	u2 := e.user()
	e.charge(u2, "2026-12", 1000, 59)
	e.listen(u2, a, "2026-12", 100)
	e.now = time.Date(2027, 1, 5, 6, 0, 0, 0, time.UTC)
	res = e.run("2026-12")
	if res.Summary.ReversedCharges != 0 || e.balance(a) != 0 || e.tr.callCount() != 1 {
		t.Fatalf("december: %+v balance %d", res.Summary, e.balance(a))
	}

	// January earns another $8, which is paid.
	e.charge(u2, "2027-01", 1000, 59)
	e.listen(u2, a, "2027-01", 100)
	e.now = time.Date(2027, 2, 5, 6, 0, 0, 0, time.UTC)
	e.run("2027-01")
	if e.tr.movedTo(a.Account) != 1600 || e.balance(a) != 0 {
		t.Fatalf("moved %d balance %d", e.tr.movedTo(a.Account), e.balance(a))
	}
}

func TestRefundsAndDisputesAtClose(t *testing.T) {
	e := newEnv(t)
	a := e.artist("a")
	listener := func() uuid.UUID {
		u := e.user()
		e.listen(u, a, "2026-10", 100)
		return u
	}
	full := e.charge(listener(), "2026-10", 1000, 59)
	disputed := e.charge(listener(), "2026-10", 1000, 59)
	partial := e.charge(listener(), "2026-10", 1000, 59)
	e.charge(listener(), "2026-10", 1000, 59)
	e.exec(`UPDATE membership_charges SET refunded_cents = 1000 WHERE id=$1`, full)
	e.exec(`UPDATE membership_charges SET disputed = true WHERE id=$1`, disputed)
	e.exec(`UPDATE membership_charges SET refunded_cents = 400 WHERE id=$1`, partial)

	s := e.run("2026-10").Summary
	// Partial: (1000 − 400) − 59 = 541; site 81; distributable 460.
	if got := e.int(`SELECT amount_cents FROM monthly_allocations WHERE charge_id=$1`, partial); got != 460 {
		t.Fatalf("partial refund allocated %d", got)
	}
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations WHERE charge_id = ANY($1)`, []uuid.UUID{full, disputed}); n != 0 {
		t.Fatalf("refunded or disputed charges were allocated: %d rows", n)
	}
	if s.Charges != 2 || s.ExcludedCharges != 2 || s.ExcludedCents != 2000 || s.PartialRefundCharges != 1 ||
		s.PartialRefundCents != 400 || s.ChargedCents != 1600 || s.ProcessingCents != 118 ||
		s.SiteShareCents != 81+141 || s.DistributedCents != 460+800 {
		t.Fatalf("summary %+v", s)
	}
	if s.ChargedCents != s.ProcessingCents+s.SiteShareCents+s.DistributedCents+s.UnallocatedCents {
		t.Fatalf("summary does not add up: %+v", s)
	}

	// Excluded charges are settled: a later month finds nothing to reverse.
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	s = e.run("2026-11").Summary
	if s.ReversedCharges != 0 {
		t.Fatalf("excluded charge reversed later: %+v", s)
	}
	// A partial refund that arrives after the close is not clawed back.
	e.exec(`UPDATE membership_charges SET refunded_cents = 300 WHERE refunded_cents = 0 AND NOT disputed AND month = '2026-10-01'`)
	e.now = time.Date(2027, 1, 5, 6, 0, 0, 0, time.UTC)
	if s = e.run("2026-12").Summary; s.ReversedCharges != 0 {
		t.Fatalf("late partial refund reversed: %+v", s)
	}
}

func TestInactiveMemberSplitsBySiteWideListening(t *testing.T) {
	e := newEnv(t)
	a, b := e.artist("a"), e.artist("b")
	active, inactive := e.user(), e.user()
	e.charge(active, "2026-10", 1000, 59)
	inactiveCharge := e.charge(inactive, "2026-10", 1000, 59)
	e.listen(active, a, "2026-10", 3000)
	e.listen(active, b, "2026-10", 500)
	// Listening by someone who was not charged still counts towards the site-wide share.
	e.listen(e.user(), b, "2026-10", 500)
	e.exec(`UPDATE membership_charges SET processing_fee_estimated = true WHERE id=$1`, inactiveCharge)

	s := e.run("2026-10").Summary
	// Site-wide: A 3000, B 1000. $8.00 → B 200, A 600.
	var amount, seconds int64
	var kind string
	e.scan(`SELECT amount_cents, seconds, kind FROM monthly_allocations WHERE charge_id=$1 AND artist_id=$2`,
		[]any{inactiveCharge, a.ID}, &amount, &seconds, &kind)
	if amount != 600 || seconds != 0 || kind != "inactive_split" {
		t.Fatalf("A: %d %d %s", amount, seconds, kind)
	}
	if got := e.int(`SELECT amount_cents FROM monthly_allocations WHERE charge_id=$1 AND artist_id=$2`, inactiveCharge, b.ID); got != 200 {
		t.Fatalf("B: %d", got)
	}
	if s.InactiveSplitCents != 800 || s.ListeningCents != 800 || s.DistributedCents != 1600 || s.EstimatedFeeCharges != 1 {
		t.Fatalf("summary %+v", s)
	}
}

func TestNobodyListenedStaysWithSite(t *testing.T) {
	e := newEnv(t)
	e.artist("a")
	e.charge(e.user(), "2026-10", 1000, 59)
	e.charge(e.user(), "2026-10", 1000, 59)
	s := e.run("2026-10").Summary
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations`); n != 0 {
		t.Fatalf("%d allocations", n)
	}
	if s.UnallocatedCharges != 2 || s.UnallocatedCents != 1600 || s.DistributedCents != 0 || s.Charges != 2 {
		t.Fatalf("summary %+v", s)
	}
	if s.ChargedCents != s.ProcessingCents+s.SiteShareCents+s.DistributedCents+s.UnallocatedCents {
		t.Fatalf("summary does not add up: %+v", s)
	}
}

func TestRunGuards(t *testing.T) {
	e := newEnv(t)
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)

	// A month that has not ended is refused, to the last second.
	e.now = time.Date(2026, 10, 31, 23, 59, 59, 0, time.UTC)
	if _, err := e.m.RunMonth(context.Background(), month("2026-10")); !errors.Is(err, ErrMonthNotEnded) {
		t.Fatalf("got %v", err)
	}
	if _, err := e.m.RunMonth(context.Background(), month("2026-11")); !errors.Is(err, ErrMonthNotEnded) {
		t.Fatalf("got %v", err)
	}

	// The standby site does nothing at all.
	e.now = time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	e.cfg.SiteActive = false
	res := e.run("2026-10")
	if res.Skipped == "" || res.ClosedNow {
		t.Fatalf("%+v", res)
	}
	if n := e.int(`SELECT (SELECT COUNT(*) FROM monthly_closes) + (SELECT COUNT(*) FROM monthly_allocations) + (SELECT COUNT(*) FROM payouts)`); n != 0 {
		t.Fatalf("inactive site wrote %d rows", n)
	}

	// A rules file that exists but is broken stops the run before it writes.
	e.cfg.SiteActive = true
	e.rulesFile(`{"single_artist": {"min_secs": 5}}`)
	if _, err := e.m.RunMonth(context.Background(), month("2026-10")); err == nil || !strings.Contains(err.Error(), "abuse rules") {
		t.Fatalf("got %v", err)
	}
	if n := e.int(`SELECT COUNT(*) FROM monthly_closes`); n != 0 {
		t.Fatal("month closed despite broken rules file")
	}
}
