package payouts

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/danotchuuy/radio/internal/web"
)

func member(id uuid.UUID) web.Identity { return web.Identity{UserID: id, MemberActive: true} }
func artistIdentity(a testArtist) web.Identity {
	return web.Identity{UserID: a.UserID, ArtistID: a.ID}
}

// reportWorld: two members and two artists in a closed October, plus live
// listening in November.
type reportWorld struct {
	*env
	a, b   testArtist
	m1, m2 uuid.UUID
}

func newReportWorld(t *testing.T) *reportWorld {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 300
	w := &reportWorld{env: e, a: e.artist("a"), b: e.artist("b"), m1: e.user(), m2: e.user()}
	e.charge(w.m1, "2026-10", 500, 45)
	e.charge(w.m2, "2026-10", 500, 45)
	second := e.track(w.a, "a second song")
	e.listen(w.m1, w.a, "2026-10", 6*3600)
	e.listen(w.m1, w.b, "2026-10", 2*3600)
	e.listenAt(w.m2, w.a, second, month("2026-10").Add(100*time.Hour), 1800, nil)
	e.listenAt(w.m2, w.a, second, month("2026-10").Add(101*time.Hour), 1800, nil)
	e.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, seconds_listened, credited_seconds)
	        VALUES ($1, $2, $3, $4, 20, 0)`, w.m2, w.a.Track, w.a.ID, month("2026-10").Add(102*time.Hour)) // under 30 s: not a play
	e.run("2026-10") // A: 290 + 387 = 677 paid; B: 97 carried
	e.charge(w.m1, "2026-11", 500, 45)
	e.listen(w.m1, w.b, "2026-11", 1234)
	return w
}

func TestMemberReport(t *testing.T) {
	w := newReportWorld(t)
	code, got, raw := w.request(member(w.m1), "GET", "/api/me/allocations?month=2026-10", "")
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	want := map[string]any{
		"month": "2026-10", "closed": true, "feeCents": 500.0, "processingCents": 45.0,
		"siteShareCents": 68.0, "distributedCents": 387.0,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	artists := got["artists"].([]any)
	if len(artists) != 2 {
		t.Fatalf("artists %v", artists)
	}
	first, second := artists[0].(map[string]any), artists[1].(map[string]any)
	if first["amountCents"] != 290.0 || first["seconds"] != 21600.0 || second["amountCents"] != 97.0 || second["seconds"] != 7200.0 {
		t.Fatalf("artists %v", artists)
	}
	card := first["artist"].(map[string]any)
	if card["id"] != w.a.ID.String() || card["slug"] != "a" || card["name"] != "A" || card["imageUrl"] != "https://media.test/art/img-a" {
		t.Fatalf("card %v", card)
	}

	// With no month given, the latest closed month.
	_, got, _ = w.request(member(w.m1), "GET", "/api/me/allocations", "")
	if got["month"] != "2026-10" || got["closed"] != true {
		t.Fatalf("default month: %v", got)
	}
	// A month still open: the fee and listening so far, no amounts.
	_, got, _ = w.request(member(w.m1), "GET", "/api/me/allocations?month=2026-11", "")
	artists = got["artists"].([]any)
	if got["closed"] != false || got["feeCents"] != 500.0 || got["distributedCents"] != 0.0 || got["siteShareCents"] != 0.0 ||
		len(artists) != 1 || artists[0].(map[string]any)["seconds"] != 1234.0 || artists[0].(map[string]any)["amountCents"] != 0.0 {
		t.Fatalf("open month: %v", got)
	}
	// A month with nothing in it.
	_, got, _ = w.request(member(w.m1), "GET", "/api/me/allocations?month=2020-01", "")
	if got["feeCents"] != 0.0 || len(got["artists"].([]any)) != 0 {
		t.Fatalf("empty month: %v", got)
	}
	if code, _, _ := w.request(member(w.m1), "GET", "/api/me/allocations?month=October", ""); code != 422 {
		t.Fatalf("bad month: %d", code)
	}
}

func TestMemberSeesOnlyOwnAllocations(t *testing.T) {
	w := newReportWorld(t)
	// m2 listened only to A; nothing of m1's split (B, 290, 97) may appear.
	_, got, raw := w.request(member(w.m2), "GET", "/api/me/allocations?month=2026-10", "")
	artists := got["artists"].([]any)
	if len(artists) != 1 || artists[0].(map[string]any)["amountCents"] != 387.0 {
		t.Fatalf("m2: %s", raw)
	}
	if strings.Contains(raw, w.b.ID.String()) {
		t.Fatal("another member's artist leaked")
	}
	// The identity comes from the session only: naming someone else changes nothing.
	_, _, raw2 := w.request(member(w.m2), "GET", "/api/me/allocations?month=2026-10&user="+w.m1.String()+"&userId="+w.m1.String(), "")
	if raw2 != raw {
		t.Fatal("query parameters changed whose allocations are shown")
	}
	// A stranger with no charges sees an empty month.
	_, got, _ = w.request(member(w.user()), "GET", "/api/me/allocations?month=2026-10", "")
	if got["feeCents"] != 0.0 || len(got["artists"].([]any)) != 0 {
		t.Fatalf("stranger: %v", got)
	}
	if code, _, _ := w.request(web.Identity{}, "GET", "/api/me/allocations", ""); code != 401 {
		t.Fatalf("anonymous: %d", code)
	}
}

func TestMemberReportAfterConfirmedFlagAndRefund(t *testing.T) {
	e := newEnv(t)
	e.rulesFile(strictSingleArtist)
	a, b := e.artist("a"), e.artist("b")
	u := e.user()
	charge := e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 9500)
	e.listen(u, b, "2026-10", 500)
	e.run("2026-10") // B 40, A 760 held

	_, got, _ := e.request(member(u), "GET", "/api/me/allocations?month=2026-10", "")
	if got["distributedCents"] != 800.0 || len(got["artists"].([]any)) != 2 {
		t.Fatalf("while held: %v", got)
	}
	e.resolve(e.openFlags()[0], "confirmed")
	_, got, _ = e.request(member(u), "GET", "/api/me/allocations?month=2026-10", "")
	artists := got["artists"].([]any)
	if got["distributedCents"] != 800.0 || got["siteShareCents"] != 141.0 || len(artists) != 1 ||
		artists[0].(map[string]any)["amountCents"] != 800.0 || artists[0].(map[string]any)["seconds"] != 500.0 {
		t.Fatalf("after confirmation: %v", got)
	}
	// Refunded and reversed: the charge no longer appears.
	e.exec(`UPDATE membership_charges SET refunded_cents = amount_cents WHERE id=$1`, charge)
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	e.run("2026-11")
	_, got, _ = e.request(member(u), "GET", "/api/me/allocations?month=2026-10", "")
	if got["feeCents"] != 0.0 || got["distributedCents"] != 0.0 || len(got["artists"].([]any)) != 0 {
		t.Fatalf("after refund: %v", got)
	}
}

func TestArtistDashboard(t *testing.T) {
	w := newReportWorld(t)
	code, got, raw := w.request(artistIdentity(w.a), "GET", "/api/artist/dashboard?month=2026-10", "")
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	want := map[string]any{
		"month": "2026-10", "closed": true, "plays": 3.0, "listeners": 2.0, "seconds": 25200.0,
		"earnedCents": 677.0, "heldCents": 0.0, "balanceCents": 0.0, "subscriberPlays": 0.0,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	tracks := got["tracks"].([]any)
	if len(tracks) != 2 {
		t.Fatalf("tracks %v", tracks)
	}
	t0, t1 := tracks[0].(map[string]any), tracks[1].(map[string]any)
	if t0["title"] != "a song" || t0["plays"] != 1.0 || t0["seconds"] != 21600.0 || t0["trackId"] != w.a.Track.String() ||
		t1["title"] != "a second song" || t1["plays"] != 2.0 || t1["seconds"] != 3600.0 {
		t.Fatalf("tracks %v", tracks)
	}
	history := got["history"].([]any)
	if len(history) != 1 {
		t.Fatalf("history %v", history)
	}
	h := history[0].(map[string]any)
	if h["month"] != "2026-10" || h["earnedCents"] != 677.0 || h["listeners"] != 2.0 {
		t.Fatalf("history %v", h)
	}
	// Totals only: no listener can be identified from the response.
	for _, id := range []uuid.UUID{w.m1, w.m2} {
		if strings.Contains(raw, id.String()) {
			t.Fatal("a listener's id is in the artist dashboard")
		}
	}
	for _, key := range []string{"user", "listenerIds", "email", "members"} {
		if _, ok := got[key]; ok {
			t.Fatalf("unexpected field %s", key)
		}
	}

	// B: under the minimum, so the balance is carried; the default month is the
	// current, open one, with live listening and no amounts.
	_, got, _ = w.request(artistIdentity(w.b), "GET", "/api/artist/dashboard", "")
	if got["month"] != "2026-11" || got["closed"] != false || got["plays"] != 1.0 || got["listeners"] != 1.0 ||
		got["seconds"] != 1234.0 || got["earnedCents"] != 0.0 || got["heldCents"] != 0.0 || got["balanceCents"] != 97.0 {
		t.Fatalf("open month: %v", got)
	}
	_, got, _ = w.request(artistIdentity(w.b), "GET", "/api/artist/dashboard?month=2026-10", "")
	if got["earnedCents"] != 97.0 || got["listeners"] != 1.0 || got["plays"] != 1.0 {
		t.Fatalf("B october: %v", got)
	}

	// Twitch subscribers' plays (30 s or more) are counted on their own and
	// change nothing else.
	for _, secs := range []int{45, 20, 300} {
		w.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, seconds_listened, credited_seconds, via_twitch)
		        VALUES ($1, $2, $3, $4, $5, 0, true)`, w.m1, w.a.Track, w.a.ID, month("2026-10").Add(200*time.Hour), secs)
	}
	_, got, _ = w.request(artistIdentity(w.a), "GET", "/api/artist/dashboard?month=2026-10", "")
	if got["subscriberPlays"] != 2.0 || got["plays"] != 3.0 || got["listeners"] != 2.0 || got["earnedCents"] != 677.0 || got["patronPlays"] != 0.0 {
		t.Fatalf("with subscriber plays: %v", got)
	}
	w.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, seconds_listened, credited_seconds, via_patreon)
	        VALUES ($1, $2, $3, $4, 60, 0, true)`, w.m2, w.a.Track, w.a.ID, month("2026-10").Add(201*time.Hour))
	_, got, _ = w.request(artistIdentity(w.a), "GET", "/api/artist/dashboard?month=2026-10", "")
	if got["patronPlays"] != 1.0 || got["subscriberPlays"] != 2.0 || got["plays"] != 3.0 {
		t.Fatalf("with patron plays: %v", got)
	}
}

func TestArtistDashboardShowsHeld(t *testing.T) {
	e := newEnv(t)
	e.rulesFile(strictSingleArtist)
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 5000)
	e.run("2026-10")
	_, got, _ := e.request(artistIdentity(a), "GET", "/api/artist/dashboard?month=2026-10", "")
	if got["earnedCents"] != 0.0 || got["heldCents"] != 800.0 || got["balanceCents"] != 0.0 {
		t.Fatalf("%v", got)
	}
}

func TestArtistSeesOnlyOwnFigures(t *testing.T) {
	w := newReportWorld(t)
	_, _, rawA := w.request(artistIdentity(w.a), "GET", "/api/artist/dashboard?month=2026-10", "")
	_, _, rawB := w.request(artistIdentity(w.b), "GET", "/api/artist/dashboard?month=2026-10&artist="+w.a.ID.String()+"&artistId="+w.a.ID.String(), "")
	if strings.Contains(rawB, w.a.Track.String()) || strings.Contains(rawB, "677") || rawA == rawB {
		t.Fatalf("artist B saw artist A's figures: %s", rawB)
	}

	_, got, _ := w.request(artistIdentity(w.a), "GET", "/api/artist/payouts", "")
	items := got["items"].([]any)
	if len(items) != 1 || got["next"] != "" {
		t.Fatalf("payouts %v", got)
	}
	p := items[0].(map[string]any)
	if p["month"] != "2026-10" || p["amountCents"] != 677.0 || p["status"] != "paid" || p["paidAt"] != "2026-11-05T06:00:00Z" {
		t.Fatalf("payout %v", p)
	}
	if _, ok := p["stripeTransferId"]; ok || len(p) != 5 {
		t.Fatalf("payout carries extra fields: %v", p)
	}
	_, got, _ = w.request(artistIdentity(w.b), "GET", "/api/artist/payouts", "")
	if len(got["items"].([]any)) != 0 {
		t.Fatalf("B sees payouts: %v", got)
	}

	// A member who is not an artist, and a signed-out visitor.
	for _, path := range []string{"/api/artist/dashboard", "/api/artist/payouts"} {
		if code, _, _ := w.request(member(w.m1), "GET", path, ""); code != 403 {
			t.Fatalf("%s as member: %d", path, code)
		}
		if code, _, _ := w.request(web.Identity{}, "GET", path, ""); code != 401 {
			t.Fatalf("%s signed out: %d", path, code)
		}
	}
}

func TestAdminRoutesNeedAdmin(t *testing.T) {
	w := newReportWorld(t)
	routes := []struct{ method, path string }{
		{"GET", "/api/admin/months"},
		{"POST", "/api/admin/months/2026-10/run"},
		{"GET", "/api/admin/flags"},
		{"GET", "/api/admin/payouts"},
		{"POST", "/api/admin/flags/" + uuid.NewString() + "/resolve"},
		{"POST", "/api/admin/payouts/" + uuid.NewString() + "/resolve"},
	}
	for _, r := range routes {
		if code, _, _ := w.request(web.Identity{}, r.method, r.path, `{"outcome":"cleared"}`); code != 401 {
			t.Errorf("%s %s signed out: %d", r.method, r.path, code)
		}
		for _, id := range []web.Identity{member(w.m1), artistIdentity(w.a)} {
			if code, _, _ := w.request(id, r.method, r.path, `{"outcome":"cleared"}`); code != 403 {
				t.Errorf("%s %s as non-admin: %d", r.method, r.path, code)
			}
		}
	}
	if n := w.int(`SELECT COUNT(*) FROM river_job`); n != 0 {
		t.Fatal("a non-admin enqueued a run")
	}
}

func TestAdminMonthsAndFlags(t *testing.T) {
	e := newEnv(t)
	e.rulesFile(strictSingleArtist)
	admin := web.Identity{UserID: e.user(), IsAdmin: true}
	a, b := e.artist("a"), e.artist("b")
	for _, target := range []testArtist{a, b} {
		u := e.user()
		e.charge(u, "2026-10", 1000, 59)
		e.listen(u, target, "2026-10", 5000)
	}
	e.run("2026-10")
	e.now = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	e.run("2026-11")

	_, got, _ := e.request(admin, "GET", "/api/admin/months", "")
	items := got["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["month"] != "2026-11" || items[1].(map[string]any)["month"] != "2026-10" {
		t.Fatalf("months %v", got)
	}
	oct := items[1].(map[string]any)
	if oct["closedAt"] != "2026-11-05T06:00:00Z" || oct["summary"].(map[string]any)["distributed_cents"] != 1600.0 {
		t.Fatalf("october %v", oct)
	}
	// Paging.
	_, got, _ = e.request(admin, "GET", "/api/admin/months?limit=1", "")
	if len(got["items"].([]any)) != 1 || got["next"] != "1" {
		t.Fatalf("page 1 %v", got)
	}
	_, got, _ = e.request(admin, "GET", "/api/admin/months?limit=1&cursor=1", "")
	if len(got["items"].([]any)) != 1 || got["next"] != "" || got["items"].([]any)[0].(map[string]any)["month"] != "2026-10" {
		t.Fatalf("page 2 %v", got)
	}

	_, got, _ = e.request(admin, "GET", "/api/admin/flags?status=open", "")
	flags := got["items"].([]any)
	if len(flags) != 2 {
		t.Fatalf("flags %v", got)
	}
	f := flags[0].(map[string]any)
	if f["month"] != "2026-10" || f["status"] != "open" || f["reason"] != reasonSingleArtist || f["userId"] == nil ||
		f["artist"].(map[string]any)["slug"] == nil || f["details"].(map[string]any)["held_cents"] != 800.0 {
		t.Fatalf("flag %v", f)
	}
	if code, _, _ := e.request(admin, "GET", "/api/admin/flags?status=bogus", ""); code != 422 {
		t.Fatalf("bad status: %d", code)
	}

	// Resolve over HTTP.
	id := f["id"].(string)
	code, got, raw := e.request(admin, "POST", "/api/admin/flags/"+id+"/resolve", `{"outcome":"cleared"}`)
	if code != 200 || got["status"] != "cleared" || got["id"] != id ||
		got["details"].(map[string]any)["resolution"].(map[string]any)["released_cents"] != 800.0 {
		t.Fatalf("resolve: %d %s", code, raw)
	}
	var reviewer uuid.UUID
	e.scan(`SELECT reviewed_by FROM fraud_flags WHERE id=$1`, []any{id}, &reviewer)
	if reviewer != admin.UserID {
		t.Fatal("reviewer not recorded")
	}
	for body, want := range map[string]int{`{"outcome":"cleared"}`: 409, `{"outcome":"nope"}`: 422, `{`: 400} {
		if code, _, _ := e.request(admin, "POST", "/api/admin/flags/"+id+"/resolve", body); code != want {
			t.Errorf("resolve %s: %d, want %d", body, code, want)
		}
	}
	if code, _, _ := e.request(admin, "POST", "/api/admin/flags/"+uuid.NewString()+"/resolve", `{"outcome":"cleared"}`); code != 404 {
		t.Fatalf("unknown flag: %d", code)
	}
	_, got, _ = e.request(admin, "GET", "/api/admin/flags?status=open", "")
	if len(got["items"].([]any)) != 1 {
		t.Fatalf("open flags after resolving one: %v", got)
	}
	_, got, _ = e.request(admin, "GET", "/api/admin/flags", "")
	if len(got["items"].([]any)) != 2 {
		t.Fatalf("all flags: %v", got)
	}
}

func TestAdminRunEnqueuesTheJob(t *testing.T) {
	e := newEnv(t)
	client, err := river.NewClient(riverpgxv5.New(e.pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	e.m.d.River = client
	admin := web.Identity{UserID: e.user(), IsAdmin: true}

	if code, _, raw := e.request(admin, "POST", "/api/admin/months/2026-10/run", ""); code != 202 {
		t.Fatalf("%d %s", code, raw)
	}
	var args []byte
	e.scan(`SELECT args FROM river_job WHERE kind = 'payouts_run'`, nil, &args)
	var got RunArgs
	if err := json.Unmarshal(args, &got); err != nil || got.Month != "2026-10" {
		t.Fatalf("job args %s", args)
	}
	if n := e.int(`SELECT COUNT(*) FROM audit_entries WHERE action='payout.run.requested' AND subject_id='2026-10' AND actor_user_id=$1`, admin.UserID); n != 1 {
		t.Fatal("request not audited")
	}
	// The current month has not ended; nonsense is rejected; the standby refuses.
	for path, want := range map[string]int{"/api/admin/months/2026-11/run": 422, "/api/admin/months/soon/run": 422} {
		if code, _, _ := e.request(admin, "POST", path, ""); code != want {
			t.Errorf("%s: %d, want %d", path, code, want)
		}
	}
	e.cfg.SiteActive = false
	if code, _, _ := e.request(admin, "POST", "/api/admin/months/2026-10/run", ""); code != http.StatusConflict {
		t.Fatalf("standby: %d", code)
	}
	if n := e.int(`SELECT COUNT(*) FROM river_job`); n != 1 {
		t.Fatalf("%d jobs", n)
	}
}

func TestWorker(t *testing.T) {
	e := newEnv(t)
	e.cfg.PayoutMinCents = 100
	a := e.artist("a")
	u := e.user()
	e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)
	w := &runWorker{m: e.m}
	work := func(month string) error {
		return w.Work(context.Background(), &river.Job[RunArgs]{Args: RunArgs{Month: month}})
	}
	closes := func() int64 { return e.int(`SELECT COUNT(*) FROM monthly_closes`) }

	// The daily check does nothing before the payout day...
	e.now = time.Date(2026, 11, 4, 23, 0, 0, 0, time.UTC)
	if err := work(""); err != nil || closes() != 0 {
		t.Fatalf("before the payout day: %v, %d closes", err, closes())
	}
	// ...nor at a site that is not active...
	e.now = time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	e.cfg.SiteActive = false
	if err := work(""); err != nil || closes() != 0 {
		t.Fatalf("inactive site: %v, %d closes", err, closes())
	}
	// ...and from the payout day on it runs the previous month.
	e.cfg.SiteActive = true
	if err := work(""); err != nil {
		t.Fatal(err)
	}
	if closes() != 1 || e.tr.movedTo(a.Account) != 800 {
		t.Fatalf("%d closes, moved %d", closes(), e.tr.movedTo(a.Account))
	}
	// Later checks in the same month repeat harmlessly.
	e.now = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	if err := work(""); err != nil || closes() != 1 || e.tr.callCount() != 1 {
		t.Fatalf("repeat: %v", err)
	}
	// On demand: a month that has not ended and a malformed month are cancelled, not retried.
	for _, m := range []string{"2026-11", "garbage"} {
		if err := work(m); !isCancel(err) {
			t.Fatalf("%s: %v", m, err)
		}
	}
	// A failed transfer makes the job fail so the queue retries it.
	u2 := e.user()
	e.charge(u2, "2026-09", 1000, 59)
	e.listen(u2, a, "2026-09", 100)
	e.tr.before = func(transferCall) error { return context.Canceled }
	if err := work("2026-09"); err == nil {
		t.Fatal("expected an error for an unresolved payout")
	}

	// Wiring.
	workers := river.NewWorkers()
	e.m.Workers(workers)
	if jobs := e.m.Periodic(); len(jobs) != 1 {
		t.Fatalf("%d periodic jobs", len(jobs))
	}
}

func isCancel(err error) bool {
	var c *river.JobCancelError
	return asErr(err, &c)
}

// The ledger guard migration: allocations are append-only.
func TestLedgerGuardTrigger(t *testing.T) {
	e := newEnv(t)
	a := e.artist("a")
	u := e.user()
	charge := e.charge(u, "2026-10", 1000, 59)
	e.listen(u, a, "2026-10", 100)
	e.run("2026-10")
	var id uuid.UUID
	e.scan(`SELECT id FROM monthly_allocations`, nil, &id)

	rejected := func(sql string, args ...any) {
		t.Helper()
		_, err := e.pool.Exec(context.Background(), sql, args...)
		var pgErr *pgconn.PgError
		if !asErr(err, &pgErr) || pgErr.Code != "23001" {
			t.Errorf("%s: expected the guard to reject it, got %v", sql, err)
		}
	}
	rejected(`UPDATE monthly_allocations SET amount_cents = amount_cents + 1 WHERE id=$1`, id)
	rejected(`UPDATE monthly_allocations SET seconds = 1 WHERE id=$1`, id)
	rejected(`UPDATE monthly_allocations SET kind = 'returned' WHERE id=$1`, id)
	rejected(`UPDATE monthly_allocations SET artist_id = $2 WHERE id=$1`, id, e.artist("b").ID)
	rejected(`UPDATE monthly_allocations SET user_id = $2 WHERE id=$1`, id, e.user())
	rejected(`UPDATE monthly_allocations SET month = '2026-09-01' WHERE id=$1`, id)
	rejected(`UPDATE monthly_allocations SET charge_id = $2 WHERE id=$1`, id, e.charge(u, "2026-09", 1, 0))
	rejected(`UPDATE monthly_allocations SET created_at = now() - interval '1 day' WHERE id=$1`, id)
	rejected(`DELETE FROM monthly_allocations WHERE id=$1`, id)
	rejected(`TRUNCATE monthly_allocations`)
	// Status moves only final -> held -> released | returned.
	rejected(`UPDATE monthly_allocations SET status = 'released' WHERE id=$1`, id)
	rejected(`UPDATE monthly_allocations SET status = 'returned' WHERE id=$1`, id)
	e.exec(`UPDATE monthly_allocations SET status = 'held' WHERE id=$1`, id)
	rejected(`UPDATE monthly_allocations SET status = 'final' WHERE id=$1`, id)
	e.exec(`UPDATE monthly_allocations SET status = 'released' WHERE id=$1`, id)
	rejected(`UPDATE monthly_allocations SET status = 'held' WHERE id=$1`, id)
	rejected(`UPDATE monthly_allocations SET status = 'returned' WHERE id=$1`, id)
	// A no-op update and new rows are fine.
	e.exec(`UPDATE monthly_allocations SET status = status WHERE id=$1`, id)
	e.exec(`INSERT INTO monthly_allocations (month, user_id, artist_id, charge_id, kind, amount_cents) VALUES ('2026-10-01', $1, $2, $3, 'reversal', -5)`, u, a.ID, charge)

	var amount int64
	var status string
	e.scan(`SELECT amount_cents, status FROM monthly_allocations WHERE id=$1`, []any{id}, &amount, &status)
	if amount != 800 || status != "released" {
		t.Fatalf("row is %d %s", amount, status)
	}
}
