package payouts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/testdb"
	"github.com/danotchuuy/radio/internal/web"
)

// fakeTransfer stands in for the payment provider. Like the real one it is
// idempotent on the key: a repeated key returns the first transfer and moves
// no more money.
type fakeTransfer struct {
	mu     sync.Mutex
	calls  []transferCall
	moved  map[string]transferCall    // by idempotency key: money that actually moved
	before func(c transferCall) error // return an error to refuse before moving money
	after  func(c transferCall)       // runs after the money moved (panic here = crash)
}

type transferCall struct {
	Destination string
	AmountCents int64
	Key         string
	Description string
}

func (f *fakeTransfer) CreateTransfer(ctx context.Context, dest string, amount int64, key, desc string) (string, error) {
	f.mu.Lock()
	c := transferCall{dest, amount, key, desc}
	f.calls = append(f.calls, c)
	before, after := f.before, f.after
	f.mu.Unlock()
	if before != nil {
		if err := before(c); err != nil {
			return "", err
		}
	}
	f.mu.Lock()
	if f.moved == nil {
		f.moved = map[string]transferCall{}
	}
	if prev, ok := f.moved[key]; ok {
		if prev != c {
			f.mu.Unlock()
			return "", fmt.Errorf("idempotency key %s reused with different arguments", key)
		}
	} else {
		f.moved[key] = c
	}
	f.mu.Unlock()
	if after != nil {
		after(c)
	}
	return "tr_" + key, nil
}

func (f *fakeTransfer) movedTo(dest string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sum int64
	for _, c := range f.moved {
		if c.Destination == dest {
			sum += c.AmountCents
		}
	}
	return sum
}

func (f *fakeTransfer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	cfg  *config.Config
	m    *Module
	tr   *fakeTransfer
	now  time.Time
	n    int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, pool: testdb.New(t), tr: &fakeTransfer{}}
	e.cfg = &config.Config{
		SiteActive: true, SiteName: "Test Site", SiteShareBPS: 1500, PayoutMinCents: 1000,
		PayoutDayOfMonth: 5, MediaBaseURL: "https://media.test",
	}
	e.m = New(&app.Deps{Cfg: e.cfg, Pool: e.pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, e.tr)
	e.now = time.Date(2026, 11, 5, 6, 0, 0, 0, time.UTC)
	e.m.now = func() time.Time { return e.now }
	return e
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *env) scan(sql string, args []any, dest ...any) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(dest...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *env) int(sql string, args ...any) int64 {
	e.t.Helper()
	var n int64
	e.scan(sql, args, &n)
	return n
}

func (e *env) user() uuid.UUID {
	return e.userCreated(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
}

func (e *env) userCreated(at time.Time) uuid.UUID {
	e.t.Helper()
	e.n++
	var id uuid.UUID
	e.scan(`INSERT INTO users (email, created_at) VALUES ($1, $2) RETURNING id`,
		[]any{fmt.Sprintf("u%d@example.test", e.n), at}, &id)
	return id
}

type testArtist struct {
	ID, UserID, Track uuid.UUID
	Account           string
}

// artist creates a payable artist with one track.
func (e *env) artist(name string) testArtist {
	e.t.Helper()
	a := testArtist{UserID: e.user(), Account: "acct_" + name}
	e.scan(`INSERT INTO artists (user_id, slug, name, image_key, stripe_account_id, payouts_enabled)
	        VALUES ($1, $2, $3, $4, $5, true) RETURNING id`,
		[]any{a.UserID, name, strings.ToUpper(name), "img-" + name, a.Account}, &a.ID)
	a.Track = e.track(a, name+" song")
	return a
}

func (e *env) track(a testArtist, title string) uuid.UUID {
	e.t.Helper()
	var id uuid.UUID
	e.scan(`INSERT INTO tracks (artist_id, title, status) VALUES ($1, $2, 'live') RETURNING id`, []any{a.ID, title}, &id)
	return id
}

func month(s string) time.Time {
	t, err := parseMonth(s)
	if err != nil {
		panic(err)
	}
	return t
}

func (e *env) charge(user uuid.UUID, m string, amount, fee int64) uuid.UUID {
	e.t.Helper()
	e.n++
	var id uuid.UUID
	e.scan(`INSERT INTO membership_charges (user_id, stripe_invoice_id, amount_cents, processing_fee_cents, charged_at, month)
	        VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		[]any{user, fmt.Sprintf("in_%d", e.n), amount, fee, month(m).Add(36 * time.Hour), month(m)}, &id)
	return id
}

// listen records credited listening on the artist's first track, mid-month.
func (e *env) listen(user uuid.UUID, a testArtist, m string, seconds int) {
	e.listenAt(user, a, a.Track, month(m).Add(10*24*time.Hour), seconds, nil)
}

func (e *env) listenAt(user uuid.UUID, a testArtist, track uuid.UUID, at time.Time, seconds int, ip []byte) {
	e.t.Helper()
	e.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, last_heartbeat_at, seconds_listened, credited_seconds, ip_hash)
	        VALUES ($1, $2, $3, $4, $4, $5, $5, $6)`, user, track, a.ID, at, seconds, ip)
}

func (e *env) run(m string) *RunResult {
	e.t.Helper()
	res, err := e.m.RunMonth(context.Background(), month(m))
	if err != nil {
		e.t.Fatalf("run %s: %v", m, err)
	}
	return res
}

// allocated is the sum of an artist's allocations of one kind in one month.
func (e *env) allocated(a testArtist, m, kind string) int64 {
	return e.int(`SELECT COALESCE(SUM(amount_cents),0)::bigint FROM monthly_allocations WHERE artist_id=$1 AND month=$2 AND kind=$3`,
		a.ID, month(m), kind)
}

func (e *env) balance(a testArtist) int64 {
	e.t.Helper()
	return e.int(`SELECT (COALESCE((SELECT SUM(amount_cents) FROM monthly_allocations WHERE artist_id=$1 AND status IN ('final','released')),0)
	   - COALESCE((SELECT SUM(amount_cents) FROM payouts WHERE artist_id=$1 AND status IN ('paid','pending')),0))::bigint`, a.ID)
}

func (e *env) payout(a testArtist, m string) (status string, amount int64, ok bool) {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT status, amount_cents FROM payouts WHERE artist_id=$1 AND month=$2`, a.ID, month(m))
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		return "", 0, false
	}
	if err := rows.Scan(&status, &amount); err != nil {
		e.t.Fatal(err)
	}
	return status, amount, true
}

// ledger is a text dump of everything the run writes, for before/after comparison.
func (e *env) ledger() string {
	e.t.Helper()
	var sb strings.Builder
	for _, q := range []string{
		`SELECT row_to_json(x)::text FROM (SELECT * FROM monthly_closes ORDER BY month) x`,
		`SELECT row_to_json(x)::text FROM (SELECT * FROM monthly_allocations ORDER BY id) x`,
		`SELECT row_to_json(x)::text FROM (SELECT * FROM payouts ORDER BY id) x`,
		`SELECT row_to_json(x)::text FROM (SELECT * FROM fraud_flags ORDER BY id) x`,
		`SELECT row_to_json(x)::text FROM (SELECT * FROM membership_charges ORDER BY id) x`,
		`SELECT row_to_json(x)::text FROM (SELECT * FROM audit_entries ORDER BY id) x`,
	} {
		rows, err := e.pool.Query(context.Background(), q)
		if err != nil {
			e.t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				e.t.Fatal(err)
			}
			sb.WriteString(s + "\n")
		}
		rows.Close()
	}
	return sb.String()
}

// rulesFile writes private thresholds for the test and points the config at them.
func (e *env) rulesFile(json string) {
	e.t.Helper()
	path := e.t.TempDir() + "/rules.json"
	if err := writeFile(path, json); err != nil {
		e.t.Fatal(err)
	}
	e.cfg.AbuseRulesFile = path
}

// request calls the module's routes as the given identity.
func (e *env) request(id web.Identity, method, path, body string) (int, map[string]any, string) {
	e.t.Helper()
	mux := http.NewServeMux()
	e.m.Routes(mux)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(web.WithIdentity(req.Context(), id))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	raw := rec.Body.String()
	var out map[string]any
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			e.t.Fatalf("%s %s: body is not JSON: %q", method, path, raw)
		}
	}
	return rec.Code, out, raw
}

func writeFile(path, content string) error { return os.WriteFile(path, []byte(content), 0o600) }

func asErr[T any](err error, target *T) bool { return errors.As(err, target) }
