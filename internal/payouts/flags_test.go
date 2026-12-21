package payouts

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/danotchuuy/radio/internal/web"
)

const strictSingleArtist = `{"single_artist": {"min_seconds": 1000, "min_artist_share": 9000},
	"shared_address": {"disabled": true}, "new_accounts": {"disabled": true}}`

func (e *env) openFlags() []uuid.UUID {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT id FROM fraud_flags WHERE status='open' ORDER BY created_at, id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			e.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func (e *env) resolve(flag uuid.UUID, outcome string) *FlagResolution {
	e.t.Helper()
	admin := e.user()
	res, err := e.m.ResolveFlag(context.Background(), flag, admin, outcome)
	if err != nil {
		e.t.Fatalf("resolve: %v", err)
	}
	return res
}

// Held money is left out of the payout, then paid once the flag is cleared.
func TestHeldAllocationsExcludedThenReleased(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	e.rulesFile(strictSingleArtist)
	a, b := e.artist("a"), e.artist("b")
	looper, normal := e.user(), e.user()
	e.charge(looper, "2026-10", 1000, 59)
	e.charge(normal, "2026-10", 1000, 59)
	e.listen(looper, a, "2026-10", 5000) // all of it to one artist
	e.listen(normal, a, "2026-10", 600)
	e.listen(normal, b, "2026-10", 600)

	res := e.run("2026-10")
	if res.Summary.Flags != 1 || res.Summary.HeldCents != 800 {
		t.Fatalf("summary %+v", res.Summary)
	}
	flags := e.openFlags()
	if len(flags) != 1 {
		t.Fatalf("%d flags", len(flags))
	}
	var flagUser, flagArtist uuid.UUID
	var reason string
	e.scan(`SELECT user_id, artist_id, reason FROM fraud_flags WHERE id=$1`, []any{flags[0]}, &flagUser, &flagArtist, &reason)
	if flagUser != looper || flagArtist != a.ID || reason != reasonSingleArtist {
		t.Fatalf("flag %s %s %s", flagUser, flagArtist, reason)
	}
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations WHERE status='held' AND user_id=$1 AND artist_id=$2 AND amount_cents=800`, looper, a.ID); n != 1 {
		t.Fatal("the looper's allocation is not held")
	}
	// A is paid only the unflagged $4.00.
	if e.tr.movedTo(a.Account) != 400 || e.tr.movedTo(b.Account) != 400 {
		t.Fatalf("moved A %d B %d", e.tr.movedTo(a.Account), e.tr.movedTo(b.Account))
	}
	if e.balance(a) != 0 {
		t.Fatalf("held money counted in balance: %d", e.balance(a))
	}
	// Repeat runs leave the hold alone and open no second flag.
	e.run("2026-10")
	if len(e.openFlags()) != 1 || e.tr.movedTo(a.Account) != 400 {
		t.Fatal("repeat run touched the hold")
	}

	out := e.resolve(flags[0], "cleared")
	if out.ReleasedCents != 800 {
		t.Fatalf("%+v", out)
	}
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations WHERE status='released' AND amount_cents=800`); n != 1 {
		t.Fatal("not released")
	}
	if e.balance(a) != 800 {
		t.Fatalf("balance %d", e.balance(a))
	}
	if n := e.int(`SELECT COUNT(*) FROM audit_entries WHERE action='flag.cleared' AND subject_id=$1 AND actor='admin' AND actor_user_id IS NOT NULL`, flags[0].String()); n != 1 {
		t.Fatal("no audit entry for the resolution")
	}
	// October's payout to A already went out, so the released money is paid by the next month's run.
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	e.run("2026-11")
	if e.tr.movedTo(a.Account) != 1200 || e.balance(a) != 0 {
		t.Fatalf("moved %d balance %d", e.tr.movedTo(a.Account), e.balance(a))
	}

	// A flag is resolved once.
	if _, err := e.m.ResolveFlag(context.Background(), flags[0], e.user(), "confirmed"); err == nil || err.(*web.Error).Status != http.StatusConflict {
		t.Fatalf("second resolution: %v", err)
	}
	if _, err := e.m.ResolveFlag(context.Background(), uuid.New(), e.user(), "cleared"); err != web.ErrNotFound {
		t.Fatalf("unknown flag: %v", err)
	}
	if _, err := e.m.ResolveFlag(context.Background(), flags[0], e.user(), "maybe"); err == nil || err.(*web.Error).Status != http.StatusUnprocessableEntity {
		t.Fatalf("bad outcome: %v", err)
	}
}

// Confirmed: the held amount goes to the member's other artists by their seconds.
func TestConfirmedFlagReturnsToOtherArtists(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100000
	e.rulesFile(strictSingleArtist)
	a, b, c := e.artist("a"), e.artist("b"), e.artist("c")
	u := e.user()
	charge := e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 9500)
	e.listen(u, b, "2026-10", 300)
	e.listen(u, c, "2026-10", 200)
	e.run("2026-10")
	// $8.00: B 24, C 16, A the remaining 760, which is held.
	if e.balance(a) != 0 || e.balance(b) != 24 || e.balance(c) != 16 {
		t.Fatalf("before: %d %d %d", e.balance(a), e.balance(b), e.balance(c))
	}
	before := e.int(`SELECT SUM(amount_cents)::bigint FROM monthly_allocations WHERE charge_id=$1 AND status <> 'returned'`, charge)

	out := e.resolve(e.openFlags()[0], "confirmed")
	want := FlagResolution{Outcome: "confirmed", ReturnedCents: 760, ReallocatedCents: 760}
	if *out != want {
		t.Fatalf("got %+v want %+v", out, want)
	}
	// 760 by 300:200 → C 304, B the remaining 456.
	if got := e.allocated(b, "2026-10", "returned"); got != 456 {
		t.Fatalf("B returned %d", got)
	}
	if got := e.allocated(c, "2026-10", "returned"); got != 304 {
		t.Fatalf("C returned %d", got)
	}
	if e.balance(a) != 0 || e.balance(b) != 480 || e.balance(c) != 320 {
		t.Fatalf("after: %d %d %d", e.balance(a), e.balance(b), e.balance(c))
	}
	// The original row is kept, marked returned, amount untouched.
	var status string
	var amount int64
	e.scan(`SELECT status, amount_cents FROM monthly_allocations WHERE charge_id=$1 AND artist_id=$2 AND kind='listening'`,
		[]any{charge, a.ID}, &status, &amount)
	if status != "returned" || amount != 760 {
		t.Fatalf("original row %s %d", status, amount)
	}
	// The member's fee is still fully accounted for.
	after := e.int(`SELECT SUM(amount_cents)::bigint FROM monthly_allocations WHERE charge_id=$1 AND status <> 'returned'`, charge)
	if before != 800 || after != 800 {
		t.Fatalf("charge total before %d after %d", before, after)
	}
	var details []byte
	e.scan(`SELECT details FROM fraud_flags WHERE status='confirmed'`, nil, &details)
	var d struct {
		Resolution FlagResolution `json:"resolution"`
	}
	if err := json.Unmarshal(details, &d); err != nil || d.Resolution != want {
		t.Fatalf("flag details %s", details)
	}

	// If the charge is later refunded, everything it now pays is reversed,
	// including the returned amounts.
	e.exec(`UPDATE membership_charges SET refunded_cents = amount_cents WHERE id=$1`, charge)
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	e.run("2026-11")
	if e.balance(a) != 0 || e.balance(b) != 0 || e.balance(c) != 0 {
		t.Fatalf("after refund: %d %d %d", e.balance(a), e.balance(b), e.balance(c))
	}
}

// Confirmed, and the member listened to nobody else: the money stays with the site.
func TestConfirmedFlagWithNoOtherArtists(t *testing.T) {
	e := newEnv(t)
	e.rulesFile(strictSingleArtist)
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 5000)
	e.run("2026-10")

	out := e.resolve(e.openFlags()[0], "confirmed")
	want := FlagResolution{Outcome: "confirmed", ReturnedCents: 800, KeptBySiteCents: 800}
	if *out != want {
		t.Fatalf("got %+v want %+v", out, want)
	}
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations`); n != 1 {
		t.Fatalf("%d rows", n)
	}
	if e.balance(a) != 0 {
		t.Fatalf("balance %d", e.balance(a))
	}
}

// Two flags on one charge, and a refund that overtakes an open flag.
func TestOverlappingFlags(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100000
	a, b, c := e.artist("a"), e.artist("b"), e.artist("c")
	u := e.user()
	charge := e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 300)
	e.listen(u, b, "2026-10", 200)
	e.listen(u, c, "2026-10", 100)
	e.run("2026-10") // B 267, C 133, A 400

	allocID := func(a testArtist) uuid.UUID {
		var id uuid.UUID
		e.scan(`SELECT id FROM monthly_allocations WHERE charge_id=$1 AND artist_id=$2 AND kind='listening'`, []any{charge, a.ID}, &id)
		return id
	}
	flag := func(a testArtist, ids ...uuid.UUID) uuid.UUID {
		details, _ := json.Marshal(map[string]any{"allocation_ids": ids})
		var id uuid.UUID
		e.scan(`INSERT INTO fraud_flags (month, artist_id, reason, details) VALUES ('2026-10-01', $1, 'manual', $2) RETURNING id`,
			[]any{a.ID, details}, &id)
		e.exec(`UPDATE monthly_allocations SET status='held' WHERE id = ANY($1)`, ids)
		return id
	}
	// Two open flags name A's allocation; a third names B's.
	fa1, fa2, fb := flag(a, allocID(a)), flag(a, allocID(a)), flag(b, allocID(b))

	// Clearing one of two flags on the same allocation leaves it held.
	if out := e.resolve(fa1, "cleared"); out.ReleasedCents != 0 {
		t.Fatalf("%+v", out)
	}
	if e.balance(a) != 0 {
		t.Fatal("released while another flag is open")
	}
	// Confirming the other returns A's 400. B is itself held, so only C receives it.
	if out := e.resolve(fa2, "confirmed"); out.ReallocatedCents != 400 || out.KeptBySiteCents != 0 {
		t.Fatalf("%+v", out)
	}
	if e.balance(c) != 533 || e.balance(b) != 0 {
		t.Fatalf("C %d B %d", e.balance(c), e.balance(b))
	}
	// A second confirmation on the same charge cannot add to the returned rows: it stays with the site.
	if out := e.resolve(fb, "confirmed"); out.ReturnedCents != 267 || out.KeptBySiteCents != 267 || out.ReallocatedCents != 0 {
		t.Fatalf("%+v", out)
	}
	if e.balance(a) != 0 || e.balance(b) != 0 || e.balance(c) != 533 {
		t.Fatalf("%d %d %d", e.balance(a), e.balance(b), e.balance(c))
	}
}

func TestRefundWhileFlagOpenCancelsTheHold(t *testing.T) {
	e := newEnv(t)
	e.rulesFile(strictSingleArtist)
	a := e.artist("a")
	u := e.user()
	charge := e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 5000)
	e.run("2026-10")
	flag := e.openFlags()[0]

	e.exec(`UPDATE membership_charges SET disputed = true WHERE id=$1`, charge)
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	s := e.run("2026-11").Summary
	// Nothing was payable, so there is nothing to take back: the hold is cancelled.
	if s.ReversedCharges != 1 || s.ReversedCents != 0 || s.VoidedHeldCents != 800 {
		t.Fatalf("summary %+v", s)
	}
	if n := e.int(`SELECT COUNT(*) FROM monthly_allocations WHERE kind='reversal'`); n != 0 {
		t.Fatal("reversal row for money never payable")
	}
	// Clearing the flag afterwards cannot bring the money back.
	if out := e.resolve(flag, "cleared"); out.ReleasedCents != 0 {
		t.Fatalf("%+v", out)
	}
	if e.balance(a) != 0 {
		t.Fatalf("balance %d", e.balance(a))
	}
}

func TestSharedAddressAndNewAccountRulesEndToEnd(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100000
	e.rulesFile(`{"single_artist": {"disabled": true},
		"shared_address": {"min_accounts": 3, "min_artist_share": 8000},
		"new_accounts": {"max_account_age_days": 30, "max_accounts": 2, "min_income_share": 6000, "min_income_cents": 500}}`)
	farm, fresh, honest := e.artist("farm"), e.artist("fresh"), e.artist("honest")
	at := month("2026-10").Add(72 * time.Hour)
	ip := []byte{1, 2, 3}

	// Three accounts at one address, all feeding "farm".
	for i := 0; i < 3; i++ {
		u := e.user()
		e.charge(u, "2026-10", 1000, 59)
		e.listenAt(u, farm, farm.Track, at, 1000, ip)
	}
	// Two accounts at another address feeding "honest": under the threshold.
	for i := 0; i < 2; i++ {
		u := e.user()
		e.charge(u, "2026-10", 1000, 59)
		e.listenAt(u, honest, honest.Track, at, 1000, []byte{9})
	}
	// "fresh" earns from two accounts created in the month and one old one.
	for i := 0; i < 2; i++ {
		u := e.userCreated(month("2026-10").Add(24 * time.Hour))
		e.charge(u, "2026-10", 1000, 59)
		e.listenAt(u, fresh, fresh.Track, at, 1000, nil)
	}
	old := e.user()
	e.charge(old, "2026-10", 1000, 59)
	e.listenAt(old, fresh, fresh.Track, at, 1000, nil)

	s := e.run("2026-10").Summary
	if s.Flags != 2 || s.HeldCents != 3*800+2*800 {
		t.Fatalf("summary %+v", s)
	}
	got := map[string]uuid.UUID{}
	rows, err := e.pool.Query(context.Background(), `SELECT reason, artist_id FROM fraud_flags WHERE user_id IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var reason string
		var artist uuid.UUID
		if err := rows.Scan(&reason, &artist); err != nil {
			t.Fatal(err)
		}
		got[reason] = artist
	}
	rows.Close()
	want := map[string]uuid.UUID{reasonSharedAddress: farm.ID, reasonNewAccounts: fresh.ID}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("flags %v", got)
	}
	// farm: all held. fresh: the old account's $8 stays payable. honest: untouched.
	if e.balance(farm) != 0 || e.balance(fresh) != 800 || e.balance(honest) != 1600 {
		t.Fatalf("balances %d %d %d", e.balance(farm), e.balance(fresh), e.balance(honest))
	}
}
