package access

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/testdb"
	"github.com/danotchuuy/radio/internal/web"
)

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	m    *Module
	mux  *http.ServeMux
	now  time.Time
}

type obj = map[string]any

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testdb.New(t)
	e := &env{t: t, pool: pool, mux: http.NewServeMux(), now: time.Now()}
	e.m = New(&app.Deps{Cfg: &config.Config{MediaBaseURL: "https://media.test"}, Pool: pool})
	e.m.now = func() time.Time { return e.now }
	e.m.Routes(e.mux)
	return e
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("exec %s: %v", sql, err)
	}
}

func (e *env) user(email string) web.Identity {
	e.t.Helper()
	id := uuid.New()
	if email == "" {
		email = id.String() + "@example.test"
	}
	e.exec(`INSERT INTO users (id, email) VALUES ($1, $2)`, id, email)
	return web.Identity{UserID: id}
}

func (e *env) artist(slug string) web.Identity {
	e.t.Helper()
	u := e.user("")
	u.ArtistID = uuid.New()
	e.exec(`INSERT INTO artists (id, user_id, slug, name, terms_accepted_at) VALUES ($1, $2, $3, $4, now())`, u.ArtistID, u.UserID, slug, strings.ToUpper(slug))
	return u
}

func (e *env) do(who web.Identity, method, path string, body, out any) int {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req = req.WithContext(web.WithIdentity(req.Context(), who))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if out != nil && rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			e.t.Fatalf("%s %s: decode %q: %v", method, path, rec.Body.String(), err)
		}
	}
	return rec.Code
}

func (e *env) want(code, got int, what string) {
	e.t.Helper()
	if got != code {
		e.t.Fatalf("%s: status %d, want %d", what, got, code)
	}
}

func (e *env) has(who web.Identity, artist web.Identity) bool {
	e.t.Helper()
	ok, err := e.m.HasAccess(context.Background(), who.UserID, artist.ArtistID)
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func at(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func TestCodes(t *testing.T) {
	e := newEnv(t)
	a, other := e.artist("alpha"), e.artist("beta")
	fan, fan2, fan3 := e.user(""), e.user(""), e.user("")
	week := e.now.Add(7 * 24 * time.Hour)

	for _, bad := range []obj{
		{"maxUses": 0, "accessDays": 30, "expiresAt": at(week)},
		{"maxUses": 1001, "accessDays": 30, "expiresAt": at(week)},
		{"maxUses": 5, "accessDays": 0, "expiresAt": at(week)},
		{"maxUses": 5, "accessDays": 366, "expiresAt": at(week)},
		{"maxUses": 5, "accessDays": 30, "expiresAt": at(e.now.Add(-time.Hour))},
		{"maxUses": 5, "accessDays": 30, "expiresAt": at(e.now.Add(400 * 24 * time.Hour))},
		{"maxUses": 5, "accessDays": 30, "expiresAt": "soon"},
		{"maxUses": 5, "accessDays": 30, "expiresAt": at(week), "label": strings.Repeat("x", 61)},
	} {
		e.want(422, e.do(a, "POST", "/api/artist/access/codes", bad, nil), "bad code")
	}
	var c codeJSON
	e.want(200, e.do(a, "POST", "/api/artist/access/codes", obj{"label": "YouTube members", "maxUses": 2, "accessDays": 30, "expiresAt": at(week)}, &c), "create")
	if len(c.Code) != 11 || c.Code[5] != '-' || c.State != "open" || c.Uses != 0 || strings.ContainsAny(c.Code, "01OIL") {
		t.Fatalf("code %+v", c)
	}

	// Redeeming, in any case and with spaces.
	var got accessJSON
	typed := " " + strings.ToLower(strings.ReplaceAll(c.Code, "-", " ")) + " "
	e.want(200, e.do(fan, "POST", "/api/me/access/redeem", obj{"code": typed}, &got), "redeem")
	if got.Artist.Slug != "alpha" || got.ExpiresAt.Sub(e.now) < 29*24*time.Hour {
		t.Fatalf("redeemed %+v", got)
	}
	if !e.has(fan, a) || e.has(fan, other) || e.has(fan2, a) {
		t.Fatal("access after redeeming is wrong")
	}
	// Again: same answer, no second use.
	e.want(200, e.do(fan, "POST", "/api/me/access/redeem", obj{"code": c.Code}, nil), "redeem again")
	e.want(409, e.do(a, "POST", "/api/me/access/redeem", obj{"code": c.Code}, nil), "own code")
	e.want(200, e.do(fan2, "POST", "/api/me/access/redeem", obj{"code": c.Code}, nil), "second use")
	e.want(404, e.do(fan3, "POST", "/api/me/access/redeem", obj{"code": c.Code}, nil), "used up")
	var codes struct{ Items []codeJSON }
	e.want(200, e.do(a, "GET", "/api/artist/access/codes", nil, &codes), "list")
	if len(codes.Items) != 1 || codes.Items[0].Uses != 2 || codes.Items[0].State != "used_up" {
		t.Fatalf("codes %+v", codes.Items)
	}
	e.want(200, e.do(other, "GET", "/api/artist/access/codes", nil, &codes), "other's list")
	if len(codes.Items) != 0 {
		t.Fatal("another artist sees the codes")
	}

	// The artist sees the redemptions by code, not by address.
	var grants struct{ Items []grantJSON }
	e.want(200, e.do(a, "GET", "/api/artist/access/grants", nil, &grants), "grants")
	if len(grants.Items) != 2 || grants.Items[0].Email != nil || grants.Items[0].Code == nil || *grants.Items[0].Code != c.Code {
		t.Fatalf("grants %+v", grants.Items)
	}

	// The listener's own list.
	var mine struct{ Items []accessJSON }
	e.want(200, e.do(fan, "GET", "/api/me/access", nil, &mine), "mine")
	if len(mine.Items) != 1 || mine.Items[0].Artist.Name != "ALPHA" {
		t.Fatalf("mine %+v", mine.Items)
	}

	// Revoking the code ends the access it gave; another artist can't.
	e.want(404, e.do(other, "DELETE", "/api/artist/access/codes/"+c.ID.String(), nil, nil), "other revokes")
	e.want(200, e.do(a, "DELETE", "/api/artist/access/codes/"+c.ID.String(), nil, &c), "revoke")
	if c.State != "revoked" || e.has(fan, a) || e.has(fan2, a) {
		t.Fatalf("after revoke: %+v", c)
	}
	e.want(404, e.do(fan, "POST", "/api/me/access/redeem", obj{"code": c.Code}, nil), "revoked code")

	// Access ends on time; an expired code can't be redeemed.
	var c2 codeJSON
	e.want(200, e.do(a, "POST", "/api/artist/access/codes", obj{"maxUses": 10, "accessDays": 1, "expiresAt": at(e.now.Add(48 * time.Hour))}, &c2), "c2")
	e.want(200, e.do(fan3, "POST", "/api/me/access/redeem", obj{"code": c2.Code}, nil), "c2 redeem")
	e.exec(`UPDATE access_grants SET expires_at = now() - interval '1 second' WHERE user_id = $1`, fan3.UserID)
	if e.has(fan3, a) {
		t.Fatal("expired grant still works")
	}
	e.exec(`UPDATE access_codes SET expires_at = now() - interval '1 second' WHERE id = $1`, c2.ID)
	e.want(404, e.do(fan2, "POST", "/api/me/access/redeem", obj{"code": c2.Code}, nil), "expired code")

	// At most 20 open codes.
	e.exec(`DELETE FROM access_codes`)
	for i := range 20 {
		e.want(200, e.do(a, "POST", "/api/artist/access/codes", obj{"maxUses": 1, "accessDays": 1, "expiresAt": at(week)}, nil), "code "+string(rune('a'+i)))
	}
	e.want(409, e.do(a, "POST", "/api/artist/access/codes", obj{"maxUses": 1, "accessDays": 1, "expiresAt": at(week)}, nil), "21st code")
}

func TestGuessingIsLimited(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	fan := e.user("")
	var c codeJSON
	e.want(200, e.do(a, "POST", "/api/artist/access/codes", obj{"maxUses": 5, "accessDays": 5, "expiresAt": at(e.now.Add(time.Hour))}, &c), "create")
	for i := range maxFailedAttempts {
		e.want(404, e.do(fan, "POST", "/api/me/access/redeem", obj{"code": "ABCDE-FGHJ" + string(codeAlphabet[i])}, nil), "guess")
	}
	e.want(429, e.do(fan, "POST", "/api/me/access/redeem", obj{"code": c.Code}, nil), "right code after ten wrong")
	e.now = e.now.Add(61 * time.Minute)
	e.exec(`UPDATE access_code_attempts SET attempted_at = attempted_at - interval '61 minutes'`)
	e.exec(`UPDATE access_codes SET expires_at = now() + interval '1 day'`)
	e.want(200, e.do(fan, "POST", "/api/me/access/redeem", obj{"code": c.Code}, nil), "after an hour")
	for _, junk := range []string{"", "short", "0OOOO-11111", strings.Repeat("A", 500)} {
		e.want(404, e.do(e.user(""), "POST", "/api/me/access/redeem", obj{"code": junk}, nil), "junk "+junk)
	}
}

func TestManualGrants(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	known := e.user("Fan@Example.com")
	month := e.now.Add(30 * 24 * time.Hour)

	for _, bad := range []obj{
		{"emails": []string{}, "expiresAt": at(month)},
		{"emails": []string{"not an address"}, "expiresAt": at(month)},
		{"emails": []string{"a@b"}, "expiresAt": at(month)},
		{"emails": []string{"a@b.com"}, "expiresAt": at(e.now.Add(-time.Minute))},
	} {
		e.want(422, e.do(a, "POST", "/api/artist/access/grants", bad, nil), "bad grant")
	}
	var res struct{ Added, Updated int }
	e.want(200, e.do(a, "POST", "/api/artist/access/grants", obj{"emails": []string{" fan@example.COM ", "later@example.org", "fan@example.com"}, "note": "YouTube", "expiresAt": at(month)}, &res), "grant")
	if res.Added != 2 || res.Updated != 0 {
		t.Fatalf("grant result %+v", res)
	}
	if !e.has(known, a) {
		t.Fatal("granted address has no access")
	}
	// Someone who signs up later with a granted address has access.
	later := e.user("later@example.org")
	if !e.has(later, a) {
		t.Fatal("later sign-up has no access")
	}
	// Granting again moves the expiry instead of adding a row.
	e.want(200, e.do(a, "POST", "/api/artist/access/grants", obj{"emails": []string{"fan@example.com"}, "expiresAt": at(month.Add(24 * time.Hour))}, &res), "regrant")
	if res.Added != 0 || res.Updated != 1 {
		t.Fatalf("regrant %+v", res)
	}
	var grants struct{ Items []grantJSON }
	e.want(200, e.do(a, "GET", "/api/artist/access/grants", nil, &grants), "list")
	if len(grants.Items) != 2 {
		t.Fatalf("grants %+v", grants.Items)
	}
	var fanGrant grantJSON
	for _, g := range grants.Items {
		if g.Email != nil && *g.Email == "fan@example.com" {
			fanGrant = g
		}
	}
	if !fanGrant.ExpiresAt.Equal(month.Add(24 * time.Hour).Truncate(time.Second)) {
		t.Fatalf("expiry %v", fanGrant.ExpiresAt)
	}
	e.want(204, e.do(a, "DELETE", "/api/artist/access/grants/"+fanGrant.ID.String(), nil, nil), "revoke")
	e.want(404, e.do(a, "DELETE", "/api/artist/access/grants/"+fanGrant.ID.String(), nil, nil), "revoke twice")
	if e.has(known, a) {
		t.Fatal("revoked grant still works")
	}
	e.want(200, e.do(a, "GET", "/api/artist/access/grants?ended=1", nil, &grants), "with ended")
	if len(grants.Items) != 2 {
		t.Fatalf("with ended %+v", grants.Items)
	}

	// A suspended artist's access is not listed to the listener.
	e.exec(`UPDATE artists SET suspended_at = now() WHERE id = $1`, a.ArtistID)
	var mine struct{ Items []accessJSON }
	e.want(200, e.do(later, "GET", "/api/me/access", nil, &mine), "mine")
	if len(mine.Items) != 0 {
		t.Fatal("suspended artist listed")
	}

	// Deleting an account forgets its redemptions.
	if err := e.m.ForgetUser(context.Background(), later.UserID); err != nil {
		t.Fatal(err)
	}
}

func TestNewCodeAlphabet(t *testing.T) {
	seen := map[string]bool{}
	for range 2000 {
		c, err := newCode()
		if err != nil || len(c) != codeLength || seen[c] {
			t.Fatalf("code %q %v", c, err)
		}
		seen[c] = true
		for _, r := range c {
			if !strings.ContainsRune(codeAlphabet, r) {
				t.Fatalf("code %q has %q", c, r)
			}
		}
	}
}
