package accounts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/mail"
	"github.com/danotchuuy/radio/internal/testdb"
)

const testSiteName = "Test Site Name"

type env struct {
	t    *testing.T
	m    *Module
	pool *pgxpool.Pool
	srv  *httptest.Server
	cfg  *config.Config
	rec  *mail.Recorder
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testdb.New(t)
	cfg := &config.Config{
		DevMode:            true,
		SiteActive:         true,
		SiteName:           testSiteName,
		SiteTagline:        "a tagline",
		PublicBaseURL:      "http://localhost:8080",
		SupportEmail:       "support@example.test",
		CopyrightEmail:     "copyright@example.test",
		LegalEntityName:    "Example Entity",
		BrandAccentColor:   "#123456",
		BrandAssetsDir:     filepath.Join(t.TempDir(), "brand"),
		MediaBaseURL:       "https://media.example.test",
		TermsVersion:       "2026-01",
		IPHashSalt:         "salt",
		SessionTTL:         30 * 24 * time.Hour,
		SignInLinkTTL:      15 * time.Minute,
		FreshConfirmWindow: 10 * time.Minute,
	}
	if err := os.Mkdir(cfg.BrandAssetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := &mail.Recorder{}
	m := New(&app.Deps{Cfg: cfg, Pool: pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	// DevMode is on for plain-http cookies; the confirmation steps are still tested.
	m.skipConfirmation = false
	m.SetSender(rec)
	m.limits = linkLimits{perAddress: 100, perIP: 1000, window: time.Hour}
	mux := http.NewServeMux()
	m.Routes(mux)
	// Stand-ins for routes owned by other packages, to observe the CSRF rule.
	for _, p := range []string{"POST /api/stripe/webhook", "POST /api/ses/notifications", "POST /api/other", "POST /elsewhere"} {
		mux.HandleFunc(p, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	}
	srv := httptest.NewServer(m.Middleware(mux))
	t.Cleanup(srv.Close)
	return &env{t: t, m: m, pool: pool, srv: srv, cfg: cfg, rec: rec}
}

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), q, args...); err != nil {
		e.t.Fatal(err)
	}
}

type client struct {
	e      *env
	http   *http.Client
	csrf   bool
	ua     string
	bearer string            // sent as Authorization: Bearer
	header map[string]string // sent with every request
}

func (e *env) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e: e, csrf: true, http: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// do sends a request and decodes the JSON body into out (when non-nil).
func (c *client) do(method, path string, body, out any) *http.Response {
	c.e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.e.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.e.srv.URL+path, rd)
	if err != nil {
		c.e.t.Fatal(err)
	}
	if c.csrf {
		req.Header.Set("X-Requested-With", "radio")
	}
	if c.ua != "" {
		req.Header.Set("User-Agent", c.ua)
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	for k, v := range c.header {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			c.e.t.Fatalf("%s %s: decode %q: %v", method, path, raw, err)
		}
	}
	return resp
}

func (c *client) want(status int, method, path string, body, out any) *http.Response {
	c.e.t.Helper()
	resp := c.do(method, path, body, out)
	if resp.StatusCode != status {
		c.e.t.Fatalf("%s %s: status %d, want %d", method, path, resp.StatusCode, status)
	}
	return resp
}

type errBody struct {
	Error struct{ Code, Message string }
}

type M = map[string]any

var tokenRE = regexp.MustCompile(`/auth/link\?token=([A-Za-z0-9_-]+)`)

// lastToken pulls the link token out of the newest email to an address.
func (e *env) lastToken(address string) string {
	e.t.Helper()
	msg, ok := e.rec.Last(address)
	if !ok {
		e.t.Fatalf("no email to %s", address)
	}
	if !strings.HasPrefix(msg.Text[strings.Index(msg.Text, "http"):], e.cfg.PublicBaseURL+"/auth/link?token=") {
		e.t.Fatalf("link does not point at the public base URL: %s", msg.Text)
	}
	mt := tokenRE.FindStringSubmatch(msg.Text)
	if mt == nil || !strings.Contains(msg.HTML, mt[1]) {
		e.t.Fatalf("no link in email to %s: %s", address, msg.Text)
	}
	return mt[1]
}

// signIn runs the whole email-link flow for an address.
func (c *client) signIn(email string) meJSON {
	c.e.t.Helper()
	c.want(202, "POST", "/api/auth/email/start", M{"email": email}, nil)
	var out finishJSON
	c.want(200, "POST", "/api/auth/email/finish", M{"token": c.e.lastToken(email)}, &out)
	if out.Me.User == nil || out.Purpose != "sign_in" {
		c.e.t.Fatalf("sign-in finish: %+v", out)
	}
	return out.Me
}

// confirm makes the client's session fresh through an emailed confirm link.
func (c *client) confirm(email string) {
	c.e.t.Helper()
	c.want(202, "POST", "/api/auth/confirm/start", nil, nil)
	var out finishJSON
	c.want(200, "POST", "/api/auth/email/finish", M{"token": c.e.lastToken(email)}, &out)
	if out.Purpose != "confirm" || out.Me.User == nil || out.Me.User.FreshUntil == nil {
		c.e.t.Fatalf("confirm finish: %+v", out)
	}
}

func (c *client) me() *userJSON {
	c.e.t.Helper()
	var me meJSON
	c.want(200, "GET", "/api/me", nil, &me)
	return me.User
}

func TestEmailLinkSignIn(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	if c.me() != nil {
		t.Fatal("anonymous /api/me returned a user")
	}

	// A new address: the first sign-in creates the account.
	resp := c.want(202, "POST", "/api/auth/email/start", M{"email": " Ann@Example.test ", "next": "/library?tab=1"}, nil)
	if len(resp.Cookies()) != 0 {
		t.Fatal("start set a cookie")
	}
	if e.count(`SELECT count(*) FROM users`) != 0 {
		t.Fatal("start created the account before the link was used")
	}
	msg, _ := e.rec.Last("ann@example.test")
	if !strings.Contains(msg.Subject, testSiteName) {
		t.Fatalf("subject: %q", msg.Subject)
	}
	token := e.lastToken("ann@example.test")

	// Only the hash of the token is stored; the IP is stored hashed with the salt.
	var tokenHash, ipHash []byte
	var expires time.Time
	if err := e.pool.QueryRow(context.Background(),
		`SELECT token_hash, ip_hash, expires_at FROM sign_in_links`).Scan(&tokenHash, &ipHash, &expires); err != nil {
		t.Fatal(err)
	}
	wantHash := sha256.Sum256([]byte(token))
	wantIP := sha256.Sum256([]byte("salt127.0.0.1"))
	if !bytes.Equal(tokenHash, wantHash[:]) || !bytes.Equal(ipHash, wantIP[:]) {
		t.Fatal("link row does not hold sha256(token) and sha256(salt+ip)")
	}
	if raw, _ := base64.RawURLEncoding.DecodeString(token); len(raw) != 32 {
		t.Fatalf("token is %d bytes", len(raw))
	}
	if e.count(`SELECT count(*) FROM sign_in_links WHERE payload::text LIKE '%' || $1 || '%'`, token) != 0 {
		t.Fatal("token stored in payload")
	}
	if d := time.Until(expires); d < 14*time.Minute || d > 16*time.Minute {
		t.Fatalf("link expires in %v", d)
	}

	// A GET of the API never consumes anything; finish does.
	var out finishJSON
	resp = c.want(200, "POST", "/api/auth/email/finish", M{"token": token}, &out)
	u := out.Me.User
	if out.Purpose != "sign_in" || out.Next != "/library?tab=1" || out.Pending || u == nil ||
		u.Email != "ann@example.test" || u.IsAdmin || u.ArtistID != nil || u.Membership != nil || u.FreshUntil != nil {
		t.Fatalf("finish: %+v %+v", out, u)
	}
	var ck *http.Cookie
	for _, k := range resp.Cookies() {
		if k.Name == "radio_session" {
			ck = k
		}
	}
	if ck == nil || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Secure || ck.Path != "/" || ck.MaxAge != 30*24*3600 {
		t.Fatalf("cookie: %+v", ck)
	}
	if e.count(`SELECT count(*) FROM sessions WHERE token_hash = $1`, hashToken(ck.Value)) != 1 {
		t.Fatal("session row does not hold sha256 of the cookie")
	}
	if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider = 'email' AND provider_user_id = 'ann@example.test'`, u.ID) != 1 {
		t.Fatal("no email identity")
	}
	if got := c.me(); got == nil || got.ID != u.ID {
		t.Fatal("not signed in after finish")
	}

	// Single use: the same token is dead, for this browser and any other.
	var eb errBody
	c.want(422, "POST", "/api/auth/email/finish", M{"token": token}, &eb)
	e.client().want(422, "POST", "/api/auth/email/finish", M{"token": token}, &eb)
	if eb.Error.Code != "invalid" {
		t.Fatalf("code %q", eb.Error.Code)
	}
	e.client().want(422, "POST", "/api/auth/email/finish", M{"token": "nonsense"}, nil)
	e.client().want(422, "POST", "/api/auth/email/finish", M{"token": ""}, nil)

	// The existing address signs in to the same account from another browser.
	c2 := e.client()
	if again := c2.signIn("ANN@example.test"); again.User.ID != u.ID {
		t.Fatal("second sign-in made another account")
	}
	if e.count(`SELECT count(*) FROM users`) != 1 || e.count(`SELECT count(*) FROM sign_in_identities`) != 1 {
		t.Fatal("duplicate user or identity")
	}

	// Display name, then logout ends the session on the server.
	var me meJSON
	c.want(200, "PATCH", "/api/me", M{"displayName": " Ann B "}, &me)
	if me.User.DisplayName != "Ann B" {
		t.Fatalf("name %q", me.User.DisplayName)
	}
	c.want(422, "PATCH", "/api/me", M{"displayName": "  "}, nil)
	c.want(204, "POST", "/api/auth/logout", nil, nil)
	if c.me() != nil {
		t.Fatal("still signed in after logout")
	}
	c.want(401, "POST", "/api/auth/logout", nil, nil)
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/me", nil)
	req.AddCookie(&http.Cookie{Name: "radio_session", Value: ck.Value})
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	json.NewDecoder(r2.Body).Decode(&me)
	r2.Body.Close()
	if me.User != nil {
		t.Fatal("logged-out token still works")
	}
	if c2.me() == nil {
		t.Fatal("logout ended another session")
	}
}

func TestLinkExpiryAndConcurrentUse(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	c.want(202, "POST", "/api/auth/email/start", M{"email": "late@example.test"}, nil)
	token := e.lastToken("late@example.test")
	e.exec(`UPDATE sign_in_links SET expires_at = now() - interval '1 second'`)
	c.want(422, "POST", "/api/auth/email/finish", M{"token": token}, nil)
	if e.count(`SELECT count(*) FROM users`) != 0 || c.me() != nil {
		t.Fatal("an expired link signed someone in")
	}

	// Many simultaneous uses of one token: exactly one wins.
	c.want(202, "POST", "/api/auth/email/start", M{"email": "race@example.test"}, nil)
	token = e.lastToken("race@example.test")
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, _ := json.Marshal(M{"token": token})
			req, _ := http.NewRequest("POST", e.srv.URL+"/api/auth/email/finish", bytes.NewReader(b))
			req.Header.Set("X-Requested-With", "radio")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			resp.Body.Close()
			mu.Lock()
			codes[resp.StatusCode]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[200] != 1 || codes[422] != 7 || e.count(`SELECT count(*) FROM sessions`) != 1 {
		t.Fatalf("concurrent finishes: %v", codes)
	}
}

func TestNoAccountEnumeration(t *testing.T) {
	e := newEnv(t)
	e.client().signIn("known@example.test")
	e.rec.Reset()

	read := func(email string) (int, string, http.Header) {
		c := e.client()
		b, _ := json.Marshal(M{"email": email})
		req, _ := http.NewRequest("POST", e.srv.URL+"/api/auth/email/start", bytes.NewReader(b))
		req.Header.Set("X-Requested-With", "radio")
		resp, err := c.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		resp.Header.Del("Date")
		return resp.StatusCode, string(body), resp.Header
	}
	s1, b1, h1 := read("known@example.test")
	s2, b2, h2 := read("stranger@example.test")
	if s1 != 202 || s2 != 202 || b1 != b2 || len(h1) != len(h2) {
		t.Fatalf("responses differ: %d %q %v / %d %q %v", s1, b1, h1, s2, b2, h2)
	}
	m1, ok1 := e.rec.Last("known@example.test")
	m2, ok2 := e.rec.Last("stranger@example.test")
	if !ok1 || !ok2 || m1.Subject != m2.Subject {
		t.Fatal("known and unknown addresses did not get the same email")
	}
	// Neither row names a user, and no account exists for the stranger yet.
	if e.count(`SELECT count(*) FROM sign_in_links WHERE user_id IS NOT NULL`) != 0 ||
		e.count(`SELECT count(*) FROM users WHERE email = 'stranger@example.test'`) != 0 {
		t.Fatal("start treated the addresses differently in the database")
	}
	// A failing mail transport does not change the answer either.
	e.rec.Err = io.ErrUnexpectedEOF
	if s, _, _ := read("known@example.test"); s != 202 {
		t.Fatalf("status with mail down: %d", s)
	}
	e.rec.Err = mail.ErrSuppressed
	if s, _, _ := read("known@example.test"); s != 202 {
		t.Fatalf("status for suppressed address: %d", s)
	}
}

func TestLinkRateLimits(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	e.m.limits = linkLimits{perAddress: 2, perIP: 5, window: time.Hour}

	for i := 0; i < 4; i++ { // the third and fourth are silently dropped
		c.want(202, "POST", "/api/auth/email/start", M{"email": "busy@example.test"}, nil)
	}
	if n := len(e.rec.To("busy@example.test")); n != 2 {
		t.Fatalf("emails to one address: %d, want 2", n)
	}
	if e.count(`SELECT count(*) FROM sign_in_links`) != 2 {
		t.Fatal("limited requests stored links")
	}

	// Other addresses from the same IP until the IP limit: then 429.
	for _, a := range []string{"a@example.test", "b@example.test", "c@example.test"} {
		c.want(202, "POST", "/api/auth/email/start", M{"email": a}, nil)
	}
	var eb errBody
	c.want(429, "POST", "/api/auth/email/start", M{"email": "d@example.test"}, &eb)
	if eb.Error.Code != "rate_limited" {
		t.Fatalf("code %q", eb.Error.Code)
	}
	if _, ok := e.rec.Last("d@example.test"); ok {
		t.Fatal("mail sent past the IP limit")
	}

	// The limit lives in the table: a second module (the other site, or this
	// one after a restart) sees the same counts.
	other := New(e.m.d)
	other.SetSender(e.rec)
	other.limits = e.m.limits
	mux := http.NewServeMux()
	other.Routes(mux)
	srv2 := httptest.NewServer(other.Middleware(mux))
	defer srv2.Close()
	req, _ := http.NewRequest("POST", srv2.URL+"/api/auth/email/start", strings.NewReader(`{"email":"e@example.test"}`))
	req.Header.Set("X-Requested-With", "radio")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Fatalf("second module: status %d", resp.StatusCode)
	}

	// Another IP is unaffected; old rows fall out of the window.
	e.m.SetClientIP(func(*http.Request) string { return "203.0.113.9" })
	c.want(202, "POST", "/api/auth/email/start", M{"email": "d@example.test"}, nil)
	e.m.SetClientIP(remoteIP)
	e.exec(`UPDATE sign_in_links SET created_at = now() - interval '2 hours'`)
	c.want(202, "POST", "/api/auth/email/start", M{"email": "busy@example.test"}, nil)
	if n := len(e.rec.To("busy@example.test")); n != 3 {
		t.Fatalf("emails after the window: %d", n)
	}

	// Confirm links are limited too, and say so (the caller is signed in).
	e.m.limits = linkLimits{perAddress: 100, perIP: 1000, window: time.Hour}
	c.signIn("conf@example.test")
	e.m.limits = linkLimits{perAddress: 1, perIP: 1000, window: time.Hour}
	c.want(429, "POST", "/api/auth/confirm/start", nil, nil)
}

func TestNextPathValidation(t *testing.T) {
	for _, good := range []string{"/", "/library", "/a/b?x=1&y=2#frag", "/artists/the-band"} {
		if !validNext(good) {
			t.Errorf("rejected %q", good)
		}
	}
	bad := []string{"", "library", "//evil.example.test", "/\\evil.example.test", "\\/evil.example.test",
		"https://evil.example.test", "http:/evil", "javascript:alert(1)", "/ok\r\nLocation: x", "/a\\b",
		"///evil.example.test", "/\tevil", " /x", "/" + strings.Repeat("a", 2000), "//", "/\x00"}
	for _, b := range bad {
		if validNext(b) {
			t.Errorf("accepted %q", b)
		}
	}

	e := newEnv(t)
	c := e.client()
	for _, b := range []string{"https://evil.example.test/", "//evil.example.test", "/\\evil.example.test", "relative"} {
		c.want(422, "POST", "/api/auth/email/start", M{"email": "n@example.test", "next": b}, nil)
	}
	if len(e.rec.Messages()) != 0 {
		t.Fatal("mail sent for a rejected next")
	}
	c.want(422, "POST", "/api/auth/email/start", M{"email": "not-an-email"}, nil)

	// A stored next that is not a site path (tampered row) falls back to "/".
	c.want(202, "POST", "/api/auth/email/start", M{"email": "n@example.test", "next": "/fine"}, nil)
	e.exec(`UPDATE sign_in_links SET payload = '{"next":"https://evil.example.test"}'`)
	var out finishJSON
	c.want(200, "POST", "/api/auth/email/finish", M{"token": e.lastToken("n@example.test")}, &out)
	if out.Next != "/" {
		t.Fatalf("next %q", out.Next)
	}
}

// fakeProvider plays Google (ID token) and Discord (user endpoint).
type fakeProvider struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	// What the "person" at the provider looks like.
	sub, email, name string
	verified         bool
	// Per issued code: the PKCE challenge and nonce seen at authorization.
	challenge, nonce string
	// Overrides for the ID token, to forge bad ones.
	iss, aud  string
	expOffset time.Duration
	tokenHits int
	// Twitch: the access token Helix accepts now, per-channel subscription
	// tiers ("1000"...) of the person, and the channels they follow.
	twitchAccess string
	twitchSubs   map[string]string
	twitchFollow []string
	refreshHits  int
	// Patreon: the access and (single-use) refresh tokens it accepts now, the
	// person's memberships, and their own page and its tiers ("" for none).
	patreonAccess, patreonRefresh string
	patreonMembers                []M
	patreonCampaign               string
	patreonTiers                  []M
}

func newFakeProvider(t *testing.T, e *env) *fakeProvider {
	f := &fakeProvider{t: t, verified: true, expOffset: time.Hour, twitchAccess: "at-1", twitchSubs: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.tokenHits++
		r.ParseForm()
		if r.Form.Get("grant_type") == "refresh_token" && r.Form.Get("client_id") == "p-client" {
			if r.Form.Get("client_secret") != "p-secret" || r.Form.Get("refresh_token") != f.patreonRefresh {
				http.Error(w, `{"error":"invalid_grant"}`, 400)
				return
			}
			f.refreshHits++
			f.patreonAccess, f.patreonRefresh = fmt.Sprintf("pat-r%d", f.refreshHits), fmt.Sprintf("prt-r%d", f.refreshHits)
			json.NewEncoder(w).Encode(M{"access_token": f.patreonAccess, "refresh_token": f.patreonRefresh, "expires_in": 3600,
				"scope": "identity identity.memberships campaigns", "token_type": "Bearer"})
			return
		}
		if r.Form.Get("grant_type") == "refresh_token" {
			if r.Form.Get("client_id") != "t-client" || r.Form.Get("client_secret") != "t-secret" || r.Form.Get("refresh_token") != "rt-1" {
				http.Error(w, `{"status":400,"message":"Invalid refresh token"}`, 400)
				return
			}
			f.refreshHits++
			f.twitchAccess = fmt.Sprintf("at-r%d", f.refreshHits)
			json.NewEncoder(w).Encode(M{"access_token": f.twitchAccess, "refresh_token": "rt-1", "expires_in": 3600,
				"scope": []string{"user:read:subscriptions", "user:read:follows"}, "token_type": "bearer"})
			return
		}
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		id, secret := r.Form.Get("client_id"), r.Form.Get("client_secret")
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "good-code" ||
			!((id == "g-client" && secret == "g-secret") || (id == "d-client" && secret == "d-secret") || (id == "t-client" && secret == "t-secret") || (id == "p-client" && secret == "p-secret")) ||
			!strings.HasSuffix(r.Form.Get("redirect_uri"), "/callback") ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		iss, aud := f.iss, f.aud
		if iss == "" {
			iss = f.srv.URL
		}
		if aud == "" {
			aud = "g-client"
		}
		claims, _ := json.Marshal(M{"iss": iss, "aud": aud, "exp": time.Now().Add(f.expOffset).Unix(),
			"nonce": f.nonce, "sub": f.sub, "email": f.email, "email_verified": f.verified, "name": f.name})
		enc := base64.RawURLEncoding.EncodeToString
		body := M{"access_token": "at-1", "token_type": "Bearer",
			"id_token": enc([]byte(`{"alg":"RS256"}`)) + "." + enc(claims) + "." + enc([]byte("sig"))}
		switch id {
		case "t-client": // Twitch lists the scopes granted
			f.twitchAccess = "at-1"
			body["refresh_token"], body["expires_in"] = "rt-1", 3600
			body["scope"] = []string{"user:read:subscriptions", "user:read:follows"}
		case "d-client": // Discord gives them as one string
			body["scope"] = "identify email"
		case "p-client": // so does Patreon, whose refresh tokens work once
			f.patreonAccess, f.patreonRefresh = "pat-1", "prt-1"
			body["access_token"], body["refresh_token"], body["expires_in"] = "pat-1", "prt-1", 3600
			body["scope"] = "identity identity.memberships campaigns"
		}
		json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("GET /users/@me", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer at-1" {
			http.Error(w, "{}", 401)
			return
		}
		json.NewEncoder(w).Encode(M{"id": f.sub, "email": f.email, "verified": f.verified, "global_name": f.name})
	})
	mux.HandleFunc("GET /helix/users", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		auth := r.Header.Get("Authorization")
		if (auth != "Bearer at-1" && auth != "Bearer "+f.twitchAccess) || r.Header.Get("Client-Id") != "t-client" {
			http.Error(w, "{}", 401)
			return
		}
		json.NewEncoder(w).Encode(M{"data": []M{{"id": f.sub, "login": "pat", "display_name": f.name}}})
	})
	twitchAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+f.twitchAccess || r.Header.Get("Client-Id") != "t-client" {
			http.Error(w, `{"status":401}`, 401)
			return false
		}
		return true
	}
	patreonAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+f.patreonAccess || r.Header.Get("User-Agent") == "" {
			http.Error(w, `{"errors":[{"status":"401"}]}`, 401)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /patreon/v2/identity", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !patreonAuth(w, r) {
			return
		}
		body := M{"data": M{"id": f.sub, "type": "user"}}
		if q := r.URL.Query(); q.Get("include") == "memberships,memberships.campaign" &&
			q.Get("fields[member]") == "patron_status,currently_entitled_amount_cents,is_free_trial" {
			included := []M{}
			for i, mem := range f.patreonMembers {
				included = append(included,
					M{"type": "member", "id": fmt.Sprint("mem-", i), "attributes": M{"patron_status": mem["status"],
						"currently_entitled_amount_cents": mem["cents"], "is_free_trial": mem["trial"]},
						"relationships": M{"campaign": M{"data": M{"id": mem["campaign"], "type": "campaign"}}}},
					M{"type": "campaign", "id": mem["campaign"]})
			}
			body["included"] = included
		}
		json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("GET /patreon/v2/campaigns", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !patreonAuth(w, r) {
			return
		}
		if f.patreonCampaign == "" {
			json.NewEncoder(w).Encode(M{"data": []M{}})
			return
		}
		json.NewEncoder(w).Encode(M{"data": []M{{"id": f.patreonCampaign, "type": "campaign"}}, "included": f.patreonTiers})
	})
	mux.HandleFunc("GET /helix/subscriptions/user", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !twitchAuth(w, r) {
			return
		}
		tier, ok := f.twitchSubs[r.URL.Query().Get("broadcaster_id")]
		if !ok {
			http.Error(w, `{"status":404}`, 404)
			return
		}
		json.NewEncoder(w).Encode(M{"data": []M{{"broadcaster_id": r.URL.Query().Get("broadcaster_id"), "tier": tier, "is_gift": false}}})
	})
	mux.HandleFunc("GET /helix/channels/followed", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !twitchAuth(w, r) {
			return
		}
		// One channel per page, to exercise the cursor.
		i := 0
		if c := r.URL.Query().Get("after"); c != "" {
			fmt.Sscan(c, &i)
		}
		data := []M{}
		next := ""
		if i < len(f.twitchFollow) {
			data = append(data, M{"broadcaster_id": f.twitchFollow[i]})
			if i+1 < len(f.twitchFollow) {
				next = fmt.Sprint(i + 1)
			}
		}
		json.NewEncoder(w).Encode(M{"data": data, "pagination": M{"cursor": next}})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	ep := providerEndpoints{AuthURL: f.srv.URL + "/authorize", TokenURL: f.srv.URL + "/token",
		UserURL: f.srv.URL + "/users/@me", Issuers: []string{f.srv.URL}}
	e.m.google, e.m.discord = ep, ep
	e.m.twitch = providerEndpoints{AuthURL: ep.AuthURL, TokenURL: ep.TokenURL, UserURL: f.srv.URL + "/helix/users", APIURL: f.srv.URL + "/helix"}
	e.m.patreon = providerEndpoints{AuthURL: ep.AuthURL, TokenURL: ep.TokenURL, UserURL: f.srv.URL + "/patreon/v2/identity", APIURL: f.srv.URL + "/patreon/v2"}
	// Nothing may leave the machine: every provider call goes to the fake.
	e.m.httpClient = f.srv.Client()
	e.cfg.GoogleClientID, e.cfg.GoogleClientSecret = "g-client", "g-secret"
	e.cfg.DiscordClientID, e.cfg.DiscordClientSecret = "d-client", "d-secret"
	e.cfg.TwitchClientID, e.cfg.TwitchClientSecret = "t-client", "t-secret"
	e.cfg.PatreonClientID, e.cfg.PatreonClientSecret = "p-client", "p-secret"
	return f
}

// begin calls the start route and "visits" the provider: it records the PKCE
// challenge and nonce as the provider would and returns the state.
func (f *fakeProvider) begin(c *client, provider, query string) string {
	f.t.Helper()
	resp := c.want(302, "GET", "/api/auth/oauth/"+provider+"/start"+query, nil, nil)
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), f.srv.URL+"/authorize?") {
		f.t.Fatalf("start redirected to %q", resp.Header.Get("Location"))
	}
	q := loc.Query()
	wantScope, wantClient := "openid email profile", "g-client"
	switch provider {
	case "discord":
		wantScope, wantClient = "identify email", "d-client"
	case "twitch":
		wantScope, wantClient = "user:read:subscriptions user:read:follows", "t-client"
	case "patreon":
		wantScope, wantClient = "identity identity.memberships campaigns", "p-client"
	}
	if q.Get("response_type") != "code" || q.Get("client_id") != wantClient || q.Get("scope") != wantScope ||
		q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 || len(q.Get("state")) < 40 ||
		q.Get("redirect_uri") != c.e.cfg.PublicBaseURL+"/api/auth/oauth/"+provider+"/callback" ||
		(provider == "google" && q.Get("nonce") == "") {
		f.t.Fatalf("authorization request: %v", q)
	}
	var ck *http.Cookie
	for _, k := range resp.Cookies() {
		if k.Name == "radio_oauth" {
			ck = k
		}
	}
	if ck == nil || !ck.HttpOnly || ck.Path != "/api/auth/oauth" || ck.MaxAge <= 0 || ck.MaxAge > 900 {
		f.t.Fatalf("state cookie: %+v", ck)
	}
	f.mu.Lock()
	f.challenge, f.nonce = q.Get("code_challenge"), q.Get("nonce")
	f.mu.Unlock()
	return q.Get("state")
}

// finish calls the callback as the provider's redirect would, and returns
// where the site sends the browser next.
func (f *fakeProvider) finish(c *client, provider, state string) string {
	f.t.Helper()
	resp := c.want(302, "GET", "/api/auth/oauth/"+provider+"/callback?code=good-code&state="+url.QueryEscape(state), nil, nil)
	return resp.Header.Get("Location")
}

func TestOAuthSignIn(t *testing.T) {
	for _, provider := range []string{"google", "discord"} {
		t.Run(provider, func(t *testing.T) {
			e := newEnv(t)
			f := newFakeProvider(t, e)
			f.sub, f.email, f.name = "sub-1", "Pat@Example.test", "Pat P"

			// New verified address: nothing is created until the address is confirmed.
			c := e.client()
			if loc := f.finish(c, provider, f.begin(c, provider, "?next=/library")); loc != "/auth/welcome" {
				t.Fatalf("redirected to %q", loc)
			}
			if c.me() != nil || e.count(`SELECT count(*) FROM users`) != 0 {
				t.Fatal("an account was created before the address was confirmed")
			}
			var pending map[string]string
			c.want(200, "GET", "/api/auth/signup", nil, &pending)
			if pending["email"] != "pat@example.test" || pending["provider"] != provider || pending["name"] != "Pat P" {
				t.Fatalf("pending sign-up: %v", pending)
			}
			var done finishJSON
			c.want(200, "POST", "/api/auth/signup", M{"email": "PAT@example.test"}, &done)
			if done.Next != "/library" || done.Purpose != "sign_up" || done.Me.User == nil {
				t.Fatalf("sign-up: %+v", done)
			}
			c.want(404, "GET", "/api/auth/signup", nil, nil) // used up
			u := c.me()
			if u == nil || u.Email != "pat@example.test" || u.DisplayName != "Pat P" || u.FreshUntil != nil {
				t.Fatalf("me: %+v", u)
			}
			if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider = $2 AND provider_user_id = 'sub-1'`, u.ID, provider) != 1 ||
				e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider = 'email'`, u.ID) != 1 {
				t.Fatal("identities not recorded")
			}

			// Returning: matched by (provider, subject) even if the address at the provider changed.
			f.email = "pat-new@example.test"
			c2 := e.client()
			if loc := f.finish(c2, provider, f.begin(c2, provider, "")); loc != "/" {
				t.Fatalf("redirected to %q", loc)
			}
			if got := c2.me(); got == nil || got.ID != u.ID || got.Email != "pat@example.test" {
				t.Fatalf("returning sign-in: %+v", got)
			}
			if e.count(`SELECT count(*) FROM users`) != 1 {
				t.Fatal("returning sign-in created an account")
			}

			// Attach to the existing account with the same verified address.
			owner := e.client().signIn("sam@example.test")
			f.sub, f.email = "sub-sam", "SAM@example.test"
			c3 := e.client()
			f.finish(c3, provider, f.begin(c3, provider, ""))
			if got := c3.me(); got == nil || got.ID != owner.User.ID {
				t.Fatalf("not attached to the account with that address: %+v", got)
			}
			if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1`, owner.User.ID) != 2 {
				t.Fatal("provider identity not attached")
			}

			// Unverified email: refused, nothing created.
			f.sub, f.email, f.verified = "sub-unv", "unverified@example.test", false
			c4 := e.client()
			if loc := f.finish(c4, provider, f.begin(c4, provider, "")); loc != "/auth/error?code=email_unverified" {
				t.Fatalf("unverified: redirected to %q", loc)
			}
			if c4.me() != nil || e.count(`SELECT count(*) FROM users WHERE email = 'unverified@example.test'`) != 0 {
				t.Fatal("unverified email signed in")
			}
			// ... and cannot take over an existing account with that address either.
			f.sub, f.email = "sub-attacker", "sam@example.test"
			f.finish(c4, provider, f.begin(c4, provider, ""))
			if c4.me() != nil || e.count(`SELECT count(*) FROM sign_in_identities WHERE provider_user_id = 'sub-attacker'`) != 0 {
				t.Fatal("unverified address attached to an existing account")
			}
			f.verified = true

			// State mismatch, replay, missing cookie, cross-provider, tampered cookie.
			f.sub, f.email = "sub-x", "x@example.test"
			c5 := e.client()
			state := f.begin(c5, provider, "")
			hits := f.tokenHits
			if loc := f.finish(c5, provider, "wrong-state"); loc != "/auth/error?code=invalid_state" {
				t.Fatalf("state mismatch: %q", loc)
			}
			if loc := f.finish(c5, provider, state); loc != "/auth/error?code=invalid_state" {
				t.Fatalf("cookie reusable after a failed attempt: %q", loc)
			}
			if loc := f.finish(e.client(), provider, state); loc != "/auth/error?code=invalid_state" {
				t.Fatalf("no cookie: %q", loc)
			}
			other := "discord"
			if provider == "discord" {
				other = "google"
			}
			state = f.begin(c5, provider, "")
			if loc := f.finish(c5, other, state); loc != "/auth/error?code=invalid_state" {
				t.Fatalf("cross-provider: %q", loc)
			}
			state = f.begin(c5, provider, "")
			su, _ := url.Parse(e.srv.URL + "/api/auth/oauth/x")
			for _, k := range c5.http.Jar.Cookies(su) {
				if k.Name == "radio_oauth" {
					body, _, _ := strings.Cut(k.Value, ".")
					k.Value, k.Path = body+".AAAA", "/api/auth/oauth"
					c5.http.Jar.SetCookies(su, []*http.Cookie{k})
				}
			}
			if loc := f.finish(c5, provider, state); loc != "/auth/error?code=invalid_state" {
				t.Fatalf("forged cookie signature: %q", loc)
			}
			if f.tokenHits != hits || c5.me() != nil {
				t.Fatal("a bad state reached the token endpoint")
			}

			// PKCE mismatch: the provider saw a different challenge than our verifier makes.
			state = f.begin(c5, provider, "")
			// Always a different first character (a fixed "A" was the same 1 time in 64).
			first := "A"
			if f.challenge[0] == 'A' {
				first = "B"
			}
			f.challenge = first + f.challenge[1:]
			if loc := f.finish(c5, provider, state); loc != "/auth/error?code=provider_error" {
				t.Fatalf("PKCE mismatch: %q", loc)
			}
			// The person declined at the provider.
			f.begin(c5, provider, "")
			resp := c5.want(302, "GET", "/api/auth/oauth/"+provider+"/callback?error=access_denied&state="+url.QueryEscape(f.begin(c5, provider, "")), nil, nil)
			if resp.Header.Get("Location") != "/auth/error?code=provider_denied" {
				t.Fatalf("denied: %q", resp.Header.Get("Location"))
			}
			if c5.me() != nil || e.count(`SELECT count(*) FROM users WHERE email = 'x@example.test'`) != 0 {
				t.Fatal("failed flows signed someone in")
			}

			// An off-site next is ignored (an existing identity, so it signs straight in).
			f.sub = "sub-1"
			c6 := e.client()
			if loc := f.finish(c6, provider, f.begin(c6, provider, "?next=https://evil.example.test/")); loc != "/" {
				t.Fatalf("open redirect: %q", loc)
			}
			if loc := f.finish(c6, provider, f.begin(c6, provider, "?next=//evil.example.test")); loc != "/" {
				t.Fatalf("open redirect: %q", loc)
			}
		})
	}
}

func TestGoogleIDTokenChecks(t *testing.T) {
	e := newEnv(t)
	f := newFakeProvider(t, e)
	f.sub, f.email = "sub-1", "g@example.test"
	try := func(name string) {
		t.Helper()
		c := e.client()
		if loc := f.finish(c, "google", f.begin(c, "google", "")); loc != "/auth/error?code=provider_error" || c.me() != nil {
			t.Errorf("%s: redirected to %q", name, loc)
		}
	}
	f.iss = "https://evil.example.test"
	try("wrong issuer")
	f.iss, f.aud = "", "someone-elses-client"
	try("wrong audience")
	f.aud, f.expOffset = "", -time.Minute
	try("expired")
	f.expOffset = time.Hour

	// Wrong nonce: the token was minted for a different authorization.
	c := e.client()
	state := f.begin(c, "google", "")
	f.nonce = "another-nonce"
	if loc := f.finish(c, "google", state); loc != "/auth/error?code=provider_error" || c.me() != nil {
		t.Errorf("wrong nonce: %q", loc)
	}
	if e.count(`SELECT count(*) FROM users`) != 0 {
		t.Fatal("a bad ID token created an account")
	}
	c = e.client()
	if loc := f.finish(c, "google", f.begin(c, "google", "")); loc != "/auth/welcome" {
		t.Fatalf("good token refused: %q", loc)
	}
}

func TestOAuthLinkMode(t *testing.T) {
	e := newEnv(t)
	f := newFakeProvider(t, e)
	c := e.client()
	me := c.signIn("link@example.test")

	// Link mode needs a session.
	anon := e.client()
	resp := anon.want(302, "GET", "/api/auth/oauth/google/start?link=1", nil, nil)
	if resp.Header.Get("Location") != "/auth/error?code=unauthenticated" {
		t.Fatalf("anonymous link: %q", resp.Header.Get("Location"))
	}

	// The provider address differs from the account's: link mode attaches anyway.
	f.sub, f.email = "g-sub", "other-address@example.test"
	if loc := f.finish(c, "google", f.begin(c, "google", "?link=1&next=/settings")); loc != "/settings" {
		t.Fatalf("link: %q", loc)
	}
	if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider = 'google' AND provider_user_id = 'g-sub'`, me.User.ID) != 1 ||
		e.count(`SELECT count(*) FROM users`) != 1 || e.count(`SELECT count(*) FROM sessions`) != 1 {
		t.Fatal("link mode did not attach to the current account only")
	}
	var ids struct{ Items []identityJSON }
	c.want(200, "GET", "/api/me/identities", nil, &ids)
	if len(ids.Items) != 2 || ids.Items[0].Provider != "email" || ids.Items[1].Provider != "google" || ids.Items[1].LinkedAt.IsZero() {
		t.Fatalf("identities: %+v", ids.Items)
	}
	// Linking the same identity again is a no-op.
	if loc := f.finish(c, "google", f.begin(c, "google", "?link=1")); loc != "/" {
		t.Fatalf("relink: %q", loc)
	}
	// The Google identity now signs in to this account.
	c2 := e.client()
	f.finish(c2, "google", f.begin(c2, "google", ""))
	if got := c2.me(); got == nil || got.ID != me.User.ID {
		t.Fatal("linked identity does not sign in to the account")
	}

	// Someone else cannot link an identity that belongs to this account.
	c3 := e.client()
	other := c3.signIn("someone@example.test")
	if loc := f.finish(c3, "google", f.begin(c3, "google", "?link=1")); loc != "/auth/error?code=conflict" {
		t.Fatalf("linking a taken identity: %q", loc)
	}
	// Nor a second identity from a provider they already linked.
	f.sub = "g-sub-2"
	f.finish(c3, "google", f.begin(c3, "google", "?link=1"))
	f.sub = "g-sub-3"
	if loc := f.finish(c3, "google", f.begin(c3, "google", "?link=1")); loc != "/auth/error?code=conflict" {
		t.Fatalf("second identity of one provider: %q", loc)
	}
	if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1`, other.User.ID) != 2 {
		t.Fatal("identities of the other account")
	}
	// Signing out between start and callback cancels the link.
	state := f.begin(c3, "google", "?link=1")
	c3.want(204, "POST", "/api/auth/logout", nil, nil)
	if loc := f.finish(c3, "google", state); loc != "/auth/error?code=unauthenticated" {
		t.Fatalf("link after logout: %q", loc)
	}
}

func TestOAuthNotConfigured(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	for _, p := range []string{"google", "discord", "facebook"} {
		c.want(404, "GET", "/api/auth/oauth/"+p+"/start", nil, nil)
		c.want(404, "GET", "/api/auth/oauth/"+p+"/callback?code=x&state=y", nil, nil)
	}
	// Only one configured: the other stays 404 and the site lists what exists.
	e.cfg.DiscordClientID, e.cfg.DiscordClientSecret = "d-client", "d-secret"
	c.want(404, "GET", "/api/auth/oauth/google/start", nil, nil)
	c.want(302, "GET", "/api/auth/oauth/discord/start", nil, nil)
	var site siteJSON
	c.want(200, "GET", "/api/site", nil, &site)
	if strings.Join(site.SignInMethods, ",") != "email,discord" {
		t.Fatalf("signInMethods: %v", site.SignInMethods)
	}
	e.cfg.DiscordClientSecret = ""
	c.want(404, "GET", "/api/auth/oauth/discord/start", nil, nil)
}

func TestSessionsListEndAndSliding(t *testing.T) {
	e := newEnv(t)
	c1 := e.client()
	c1.ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:140.0) Gecko/20100101 Firefox/140.0"
	me := c1.signIn("s@example.test")
	c2 := e.client()
	c2.ua = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"
	c2.signIn("s@example.test")
	stranger := e.client()
	stranger.signIn("stranger@example.test")

	var list struct{ Items []sessionJSON }
	c1.want(200, "GET", "/api/me/sessions", nil, &list)
	if len(list.Items) != 2 {
		t.Fatalf("sessions: %+v", list.Items)
	}
	var mine, theirs sessionJSON
	for _, s := range list.Items {
		if s.Current {
			mine = s
		} else {
			theirs = s
		}
	}
	if mine.Device != "Firefox on Windows" || theirs.Device != "Safari on iPhone" || mine.ID == theirs.ID ||
		mine.CreatedAt.IsZero() || mine.LastUsedAt.IsZero() {
		t.Fatalf("sessions: %+v", list.Items)
	}
	e.client().want(401, "GET", "/api/me/sessions", nil, nil)

	// Only own sessions can be ended.
	stranger.want(404, "DELETE", "/api/me/sessions/"+mine.ID.String(), nil, nil)
	c1.want(404, "DELETE", "/api/me/sessions/not-a-uuid", nil, nil)
	c1.want(404, "DELETE", "/api/me/sessions/"+uuid.NewString(), nil, nil)
	c1.want(204, "DELETE", "/api/me/sessions/"+theirs.ID.String(), nil, nil)
	if c2.me() != nil {
		t.Fatal("ended session still works")
	}
	if c1.me() == nil || stranger.me() == nil {
		t.Fatal("ending one session ended others")
	}

	// Sliding expiry: a session used after the touch interval is extended and
	// the cookie re-issued; within the interval nothing is written.
	read := func() (lastUsed, expires time.Time) {
		if err := e.pool.QueryRow(context.Background(), `SELECT last_used_at, expires_at FROM sessions WHERE id = $1`,
			mine.ID).Scan(&lastUsed, &expires); err != nil {
			t.Fatal(err)
		}
		return
	}
	e.exec(`UPDATE sessions SET last_used_at = now() - interval '10 minutes', expires_at = now() + interval '1 hour' WHERE id = $1`, mine.ID)
	resp := c1.want(200, "GET", "/api/me", nil, nil)
	lastUsed, expires := read()
	if time.Since(lastUsed) > time.Minute || time.Until(expires) < 29*24*time.Hour {
		t.Fatalf("not extended: last used %v, expires %v", lastUsed, expires)
	}
	reissued := false
	for _, k := range resp.Cookies() {
		reissued = reissued || (k.Name == "radio_session" && k.MaxAge == 30*24*3600)
	}
	if !reissued {
		t.Fatal("cookie not re-issued when the session was extended")
	}
	resp = c1.want(200, "GET", "/api/me", nil, nil)
	if l2, e2 := read(); !l2.Equal(lastUsed) || !e2.Equal(expires) || len(resp.Cookies()) != 0 {
		t.Fatal("session written again inside the touch interval")
	}

	// Unused past its lifetime: anonymous, and the cleanup job removes it
	// along with links a day past expiry (but not fresher ones).
	e.exec(`UPDATE sessions SET expires_at = now() - interval '1 second' WHERE id = $1`, mine.ID)
	if c1.me() != nil {
		t.Fatal("expired session accepted")
	}
	e.exec(`UPDATE sign_in_links SET expires_at = now() - interval '25 hours' WHERE email = 's@example.test'`)
	links := e.count(`SELECT count(*) FROM sign_in_links`)
	w := &cleanupWorker{m: e.m}
	e.cfg.SiteActive = false
	if err := w.Work(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM sessions WHERE id = $1`, mine.ID) != 1 {
		t.Fatal("the standby site cleaned up")
	}
	e.cfg.SiteActive = true
	if err := w.Work(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM sessions WHERE user_id = $1`, me.User.ID) != 0 ||
		e.count(`SELECT count(*) FROM sessions`) != 1 ||
		e.count(`SELECT count(*) FROM sign_in_links`) != links-2 ||
		e.count(`SELECT count(*) FROM sign_in_links WHERE email = 's@example.test'`) != 0 {
		t.Fatal("cleanup removed the wrong rows")
	}
	if len(e.m.Periodic()) != 1 || (CleanupArgs{}).Kind() == "" {
		t.Fatal("periodic job not declared")
	}

	for ua, want := range map[string]string{
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36":         "Chrome on Mac",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36 Edg/140.0.0.0": "Edge on Windows",
		"Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36":         "Chrome on Android",
		"Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0":                                                        "Firefox on Linux",
		"curl/8.5.0": "curl",
		"":           "Unknown device",
	} {
		if got := describeDevice(ua); got != want {
			t.Errorf("describeDevice(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestFreshConfirmation(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	me := c.signIn("fresh@example.test")
	other := e.client() // the same person's second browser
	other.signIn("fresh@example.test")

	// A new session is not fresh: both guarded routes refuse.
	var eb errBody
	c.want(403, "DELETE", "/api/me", nil, &eb)
	if eb.Error.Code != "confirmation_required" {
		t.Fatalf("code %q", eb.Error.Code)
	}
	c.want(403, "POST", "/api/me/email", M{"newEmail": "new@example.test"}, &eb)
	if eb.Error.Code != "confirmation_required" {
		t.Fatalf("code %q", eb.Error.Code)
	}
	e.client().want(401, "DELETE", "/api/me", nil, nil)
	e.client().want(401, "POST", "/api/auth/confirm/start", nil, nil)
	if e.count(`SELECT count(*) FROM users WHERE deleted_at IS NOT NULL`) != 0 {
		t.Fatal("deleted without confirmation")
	}

	// Confirm: the link is opened in a browser that is not signed in at all.
	e.rec.Reset()
	c.want(202, "POST", "/api/auth/confirm/start", nil, nil)
	msg, _ := e.rec.Last("fresh@example.test")
	if !strings.Contains(msg.Subject, "Confirm") {
		t.Fatalf("subject %q", msg.Subject)
	}
	if e.count(`SELECT count(*) FROM sign_in_links WHERE purpose = 'confirm' AND user_id = $1 AND session_id IS NOT NULL`, me.User.ID) != 1 {
		t.Fatal("confirm link is not bound to the session")
	}
	var out finishJSON
	phone := e.client()
	resp := phone.want(200, "POST", "/api/auth/email/finish", M{"token": e.lastToken("fresh@example.test")}, &out)
	if out.Purpose != "confirm" || out.Me.User != nil || len(resp.Cookies()) != 0 || phone.me() != nil {
		t.Fatalf("a confirm link signed the opener in: %+v", out)
	}

	// Only the session that asked is fresh.
	u := c.me()
	if u.FreshUntil == nil || time.Until(*u.FreshUntil) < 9*time.Minute || time.Until(*u.FreshUntil) > 10*time.Minute {
		t.Fatalf("freshUntil: %v", u.FreshUntil)
	}
	if other.me().FreshUntil != nil {
		t.Fatal("another session of the same account became fresh")
	}
	other.want(403, "DELETE", "/api/me", nil, nil)

	// Freshness runs out.
	e.exec(`UPDATE sessions SET confirmed_at = now() - interval '11 minutes' WHERE confirmed_at IS NOT NULL`)
	if c.me().FreshUntil != nil {
		t.Fatal("freshUntil reported after the window")
	}
	c.want(403, "DELETE", "/api/me", nil, nil)

	// A confirm link for a session that has since ended does nothing.
	c.want(202, "POST", "/api/auth/confirm/start", nil, nil)
	token := e.lastToken("fresh@example.test")
	c.want(204, "POST", "/api/auth/logout", nil, nil)
	other.want(422, "POST", "/api/auth/email/finish", M{"token": token}, nil)
	if other.me().FreshUntil != nil {
		t.Fatal("stale confirm link made a session fresh")
	}
}

func TestDeleteAccount(t *testing.T) {
	e := newEnv(t)
	f := newFakeProvider(t, e)
	c := e.client()
	me := c.signIn("gone@example.test")
	c2 := e.client()
	c2.signIn("gone@example.test")
	f.sub, f.email = "g-gone", "gone@example.test"
	f.finish(c, "google", f.begin(c, "google", "?link=1"))
	c.want(200, "POST", "/api/artist", M{"name": "Gone", "slug": "gone", "acceptTerms": true}, nil)
	e.exec(`INSERT INTO membership_charges (user_id, stripe_invoice_id, amount_cents, charged_at, month)
		VALUES ($1, 'in_1', 800, now(), date_trunc('month', now())::date)`, me.User.ID)
	c2.want(202, "POST", "/api/auth/email/start", M{"email": "gone@example.test"}, nil) // a pending link

	var hooked uuid.UUID
	e.m.SetDeletionHook(func(_ context.Context, id uuid.UUID) error { hooked = id; return nil })

	c.want(403, "DELETE", "/api/me", nil, nil)
	if hooked != uuid.Nil {
		t.Fatal("hook ran without confirmation")
	}
	c.confirm("gone@example.test")

	// A failing hook (billing could not cancel) aborts the deletion.
	e.m.SetDeletionHook(func(context.Context, uuid.UUID) error { return io.ErrUnexpectedEOF })
	c.want(500, "DELETE", "/api/me", nil, nil)
	if c.me() == nil {
		t.Fatal("deleted although the hook failed")
	}
	e.m.SetDeletionHook(func(_ context.Context, id uuid.UUID) error { hooked = id; return nil })

	c.want(204, "DELETE", "/api/me", nil, nil)
	if hooked != me.User.ID {
		t.Fatal("deletion hook not called")
	}
	var email, name string
	var deletedAt *time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT email, display_name, deleted_at FROM users WHERE id = $1`,
		me.User.ID).Scan(&email, &name, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if deletedAt == nil || strings.Contains(email, "gone@") || name != "" {
		t.Fatalf("not scrubbed: %q %q %v", email, name, deletedAt)
	}
	if e.count(`SELECT count(*) FROM sessions WHERE user_id = $1`, me.User.ID) != 0 ||
		e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1`, me.User.ID) != 0 ||
		e.count(`SELECT count(*) FROM sign_in_links WHERE user_id = $1 OR email = 'gone@example.test'`, me.User.ID) != 0 {
		t.Fatal("sessions, identities or links left behind")
	}
	if e.count(`SELECT count(*) FROM membership_charges WHERE user_id = $1`, me.User.ID) != 1 ||
		e.count(`SELECT count(*) FROM artists WHERE user_id = $1`, me.User.ID) != 1 ||
		e.count(`SELECT count(*) FROM audit_entries WHERE action = 'account.delete' AND subject_id = $1 AND details::text NOT LIKE '%gone@%'`, me.User.ID.String()) != 1 {
		t.Fatal("ledger rows or audit entry wrong")
	}
	if c.me() != nil || c2.me() != nil {
		t.Fatal("a session survived deletion")
	}

	// The address and the Google identity are free: both make a NEW account.
	again := e.client().signIn("gone@example.test")
	if again.User.ID == me.User.ID {
		t.Fatal("sign-in revived the deleted account")
	}
}

func TestChangeEmail(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	me := c.signIn("old@example.test")
	other := e.client()
	other.signIn("old@example.test")
	e.client().signIn("taken@example.test")
	c.confirm("old@example.test")

	c.want(422, "POST", "/api/me/email", M{"newEmail": "nope"}, nil)
	c.want(422, "POST", "/api/me/email", M{"newEmail": "OLD@example.test"}, nil)
	var eb errBody
	c.want(409, "POST", "/api/me/email", M{"newEmail": "Taken@example.test"}, &eb)
	if eb.Error.Code != "conflict" {
		t.Fatalf("code %q", eb.Error.Code)
	}

	e.rec.Reset()
	c.want(202, "POST", "/api/me/email", M{"newEmail": "New@Example.test"}, nil)
	oldMsg, ok1 := e.rec.Last("old@example.test")
	_, ok2 := e.rec.Last("new@example.test")
	if !ok1 || !ok2 || len(e.rec.Messages()) != 2 || !strings.Contains(oldMsg.Text, "new@example.test") {
		t.Fatal("links were not sent to both addresses")
	}
	oldToken, newToken := e.lastToken("old@example.test"), e.lastToken("new@example.test")
	if oldToken == newToken {
		t.Fatal("both addresses got the same token")
	}

	// One link alone changes nothing (opened by someone not signed in).
	var out finishJSON
	e.client().want(200, "POST", "/api/auth/email/finish", M{"token": newToken}, &out)
	if out.Purpose != "email_change_new" || !out.Pending || out.Me.User != nil {
		t.Fatalf("first link: %+v", out)
	}
	if c.me().Email != "old@example.test" {
		t.Fatal("email changed with one link")
	}
	e.client().want(422, "POST", "/api/auth/email/finish", M{"token": newToken}, nil) // single use

	// The second link completes it.
	out = finishJSON{}
	c.want(200, "POST", "/api/auth/email/finish", M{"token": oldToken}, &out)
	if out.Purpose != "email_change_old" || out.Pending || out.Me.User == nil || out.Me.User.Email != "new@example.test" {
		t.Fatalf("second link: %+v %+v", out, out.Me.User)
	}
	if e.count(`SELECT count(*) FROM users WHERE id = $1 AND email = 'new@example.test'`, me.User.ID) != 1 ||
		e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider = 'email' AND provider_user_id = 'new@example.test'`, me.User.ID) != 1 {
		t.Fatal("user or email identity not updated")
	}
	if e.count(`SELECT count(*) FROM audit_entries WHERE action = 'account.email_change' AND subject_id = $1`, me.User.ID.String()) != 1 {
		t.Fatal("no audit entry")
	}
	// Other sessions end; the one that asked stays.
	if other.me() != nil || c.me() == nil {
		t.Fatal("sessions after email change")
	}
	// Sign-in follows the address: new one is this account, old one a new account.
	if got := e.client().signIn("new@example.test"); got.User.ID != me.User.ID {
		t.Fatal("new address does not sign in to the account")
	}
	if got := e.client().signIn("old@example.test"); got.User.ID == me.User.ID {
		t.Fatal("old address still signs in to the account")
	}

	// If the new address gets an account before both links are used: 409, no change.
	c.confirm("new@example.test")
	c.want(202, "POST", "/api/me/email", M{"newEmail": "third@example.test"}, nil)
	oldToken, newToken = e.lastToken("new@example.test"), e.lastToken("third@example.test")
	e.client().signIn("third@example.test")
	c.want(200, "POST", "/api/auth/email/finish", M{"token": oldToken}, &out)
	c.want(409, "POST", "/api/auth/email/finish", M{"token": newToken}, nil)
	if c.me().Email != "new@example.test" {
		t.Fatal("email changed to a taken address")
	}

	// Links from a superseded request stop working once the address changes.
	c.want(202, "POST", "/api/me/email", M{"newEmail": "fourth@example.test"}, nil)
	staleOld := e.lastToken("new@example.test")
	c.want(202, "POST", "/api/me/email", M{"newEmail": "fifth@example.test"}, nil)
	c.want(200, "POST", "/api/auth/email/finish", M{"token": e.lastToken("new@example.test")}, nil)
	out = finishJSON{}
	c.want(200, "POST", "/api/auth/email/finish", M{"token": e.lastToken("fifth@example.test")}, &out)
	if out.Pending || c.me().Email != "fifth@example.test" {
		t.Fatal("second change did not apply")
	}
	c.want(422, "POST", "/api/auth/email/finish", M{"token": staleOld}, nil)
	c.want(422, "POST", "/api/auth/email/finish", M{"token": e.lastToken("fourth@example.test")}, nil)
	if c.me().Email != "fifth@example.test" {
		t.Fatal("a stale link changed the address")
	}
}

func TestIdentityRemoval(t *testing.T) {
	e := newEnv(t)
	f := newFakeProvider(t, e)
	c := e.client()
	me := c.signIn("id@example.test")

	// The last identity cannot be removed.
	var eb errBody
	c.want(409, "DELETE", "/api/me/identities/email", nil, &eb)
	if eb.Error.Code != "conflict" {
		t.Fatalf("code %q", eb.Error.Code)
	}
	c.want(404, "DELETE", "/api/me/identities/google", nil, nil) // not linked
	c.want(404, "DELETE", "/api/me/identities/passkey", nil, nil)
	e.client().want(401, "DELETE", "/api/me/identities/email", nil, nil)

	f.sub, f.email = "g-id", "id@example.test"
	f.finish(c, "google", f.begin(c, "google", "?link=1"))

	// With Google linked, email can go; then Google is the last one.
	c.want(204, "DELETE", "/api/me/identities/email", nil, nil)
	c.want(409, "DELETE", "/api/me/identities/google", nil, nil)
	var ids struct{ Items []identityJSON }
	c.want(200, "GET", "/api/me/identities", nil, &ids)
	if len(ids.Items) != 1 || ids.Items[0].Provider != "google" {
		t.Fatalf("identities: %+v", ids.Items)
	}

	// Email sign-in is now off for the account: asking still answers 202 and
	// sends a notice without a link; nothing can sign in by email.
	e.rec.Reset()
	anon := e.client()
	anon.want(202, "POST", "/api/auth/email/start", M{"email": "id@example.test"}, nil)
	msg, ok := e.rec.Last("id@example.test")
	if !ok || tokenRE.MatchString(msg.Text) || tokenRE.MatchString(msg.HTML) || !strings.Contains(msg.Text, "turned off") {
		t.Fatalf("notice: %v %q", ok, msg.Text)
	}
	// Even a link issued before the removal is refused.
	e.exec(`INSERT INTO sign_in_links (email, token_hash, expires_at) VALUES ('id@example.test', $1, now() + interval '5 minutes')`, hashToken("planted"))
	anon.want(422, "POST", "/api/auth/email/finish", M{"token": "planted"}, nil)
	if anon.me() != nil || e.count(`SELECT count(*) FROM users`) != 1 {
		t.Fatal("email link signed in although email sign-in is off")
	}
	// Google still works.
	c2 := e.client()
	f.finish(c2, "google", f.begin(c2, "google", ""))
	if got := c2.me(); got == nil || got.ID != me.User.ID {
		t.Fatal("google sign-in broken")
	}

	// The signed-in owner can turn email back on by asking for a link.
	c.want(202, "POST", "/api/auth/email/start", M{"email": "id@example.test"}, nil)
	var out finishJSON
	c.want(200, "POST", "/api/auth/email/finish", M{"token": e.lastToken("id@example.test")}, &out)
	if out.Me.User == nil || out.Me.User.ID != me.User.ID ||
		e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1`, me.User.ID) != 2 {
		t.Fatal("email not linked again")
	}
	if got := e.client().signIn("id@example.test"); got.User.ID != me.User.ID {
		t.Fatal("email sign-in not restored")
	}
	c.want(204, "DELETE", "/api/me/identities/google", nil, nil)
	c.want(409, "DELETE", "/api/me/identities/email", nil, nil)
}

func TestSecureCookiesOutsideDevMode(t *testing.T) {
	e := newEnv(t)
	e.cfg.DevMode = false
	e.cfg.GoogleClientID, e.cfg.GoogleClientSecret = "g-client", "g-secret"
	c := e.client()
	c.want(202, "POST", "/api/auth/email/start", M{"email": "s@example.test"}, nil)
	resp := c.want(200, "POST", "/api/auth/email/finish", M{"token": e.lastToken("s@example.test")}, nil)
	resp2 := c.want(302, "GET", "/api/auth/oauth/google/start", nil, nil)
	for _, k := range append(resp.Cookies(), resp2.Cookies()...) {
		if !k.Secure || !k.HttpOnly {
			t.Fatalf("cookie %s is not Secure and HttpOnly", k.Name)
		}
	}
	if len(resp.Cookies()) != 1 || len(resp2.Cookies()) != 1 {
		t.Fatal("expected one cookie from each")
	}
}

func TestNoSenderConfigured(t *testing.T) {
	e := newEnv(t)
	e.m.sender = noSender{}
	c := e.client()
	// Still 202 (and logged): the answer never depends on the mail system.
	c.want(202, "POST", "/api/auth/email/start", M{"email": "x@example.test"}, nil)
}

func TestCSRFRule(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	c.csrf = false

	var eb errBody
	c.want(403, "POST", "/api/auth/email/start", M{"email": "c@example.test"}, &eb)
	if eb.Error.Code != "forbidden" {
		t.Fatalf("code %q", eb.Error.Code)
	}
	if e.count(`SELECT count(*) FROM sign_in_links`) != 0 || len(e.rec.Messages()) != 0 {
		t.Fatal("a request without the header had an effect")
	}
	c.want(403, "POST", "/api/auth/email/finish", M{"token": "x"}, nil)
	c.want(403, "POST", "/api/other", nil, nil)
	c.want(403, "PATCH", "/api/me", M{}, nil)
	c.want(403, "DELETE", "/api/me", M{}, nil)

	c.want(204, "POST", "/api/stripe/webhook", nil, nil)    // exempt
	c.want(204, "POST", "/api/ses/notifications", nil, nil) // exempt
	c.want(204, "POST", "/elsewhere", nil, nil)             // not under /api
	c.want(200, "GET", "/api/me", nil, nil)                 // safe method
	c.want(200, "GET", "/api/site", nil, nil)

	// A wrong value is as bad as none.
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/other", nil)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("wrong header value: %d", resp.StatusCode)
	}
}

func TestArtistProfile(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	me := c.signIn("artist@example.test")

	c.want(403, "GET", "/api/artist", nil, nil)
	e.client().want(401, "GET", "/api/artist", nil, nil)
	e.client().want(401, "POST", "/api/artist", M{"name": "N", "slug": "nnn", "acceptTerms": true}, nil)

	c.want(422, "POST", "/api/artist", M{"name": "The Band", "slug": "the-band", "acceptTerms": false}, nil)
	c.want(422, "POST", "/api/artist", M{"name": "The Band", "slug": "the-band"}, nil)
	for _, bad := range []string{"ab", "-band", "band-", "the--band", "the band", "bänd", "a/b", strings.Repeat("a", 41)} {
		c.want(422, "POST", "/api/artist", M{"name": "The Band", "slug": bad, "acceptTerms": true}, nil)
	}

	before := time.Now().Add(-time.Minute)
	var a artistJSON
	c.want(200, "POST", "/api/artist", M{"name": " The Band ", "slug": "The-Band", "acceptTerms": true}, &a)
	if a.Slug != "the-band" || a.Name != "The Band" || a.Bio != "" || len(a.Links) != 0 || a.ImageURL != nil ||
		a.TermsAcceptedAt == nil || a.TermsAcceptedAt.Before(before) || a.StripeConnected || a.PayoutsEnabled || a.PayoutsPaused {
		t.Fatalf("created artist: %+v", a)
	}
	var version string
	var userID uuid.UUID
	if err := e.pool.QueryRow(context.Background(),
		`SELECT terms_version, user_id FROM artists WHERE id = $1`, a.ID).Scan(&version, &userID); err != nil {
		t.Fatal(err)
	}
	if version != e.cfg.TermsVersion || userID != me.User.ID {
		t.Fatalf("terms_version %q user %s", version, userID)
	}
	var action, details string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT action, details::text FROM audit_entries WHERE subject_type = 'artist' AND subject_id = $1 AND actor_user_id = $2`,
		a.ID.String(), me.User.ID).Scan(&action, &details); err != nil {
		t.Fatal(err)
	}
	if action != "artist.create" || !strings.Contains(details, e.cfg.TermsVersion) {
		t.Fatalf("audit %q %s", action, details)
	}

	var got meJSON
	c.want(200, "GET", "/api/me", nil, &got)
	if got.User.ArtistID == nil || *got.User.ArtistID != a.ID {
		t.Fatal("me.artistId not set")
	}
	c.want(409, "POST", "/api/artist", M{"name": "Again", "slug": "again", "acceptTerms": true}, nil)

	// Slug uniqueness is case-insensitive.
	c2 := e.client()
	c2.signIn("second@example.test")
	var eb errBody
	c2.want(409, "POST", "/api/artist", M{"name": "Copy", "slug": "THE-band", "acceptTerms": true}, &eb)
	if eb.Error.Code != "conflict" {
		t.Fatalf("code %q", eb.Error.Code)
	}

	var p artistJSON
	c.want(200, "PATCH", "/api/artist", M{"bio": "line one\nline two",
		"links": []M{{"label": "Site", "url": "https://example.test/band"}}}, &p)
	if p.Name != "The Band" || p.Bio != "line one\nline two" || len(p.Links) != 1 || p.Links[0].URL != "https://example.test/band" {
		t.Fatalf("patched artist: %+v", p)
	}
	c.want(200, "PATCH", "/api/artist", M{"name": "The Band II"}, &p)
	if p.Name != "The Band II" || p.Bio == "" || len(p.Links) != 1 {
		t.Fatalf("partial patch lost fields: %+v", p)
	}
	c.want(422, "PATCH", "/api/artist", M{"links": []M{{"label": "x", "url": "javascript:alert(1)"}}}, nil)

	// Platforms come from the address; a known one needs no label.
	c.want(200, "PATCH", "/api/artist", M{"links": []M{
		{"label": "", "url": "https://www.twitch.tv/theband"},
		{"label": "Live sessions", "url": "https://youtube.com/@theband"},
		{"label": "Shop", "url": "https://shop.example.test/"},
	}}, &p)
	if len(p.Links) != 3 || p.Links[0].Label != "Twitch" || p.Links[0].Platform != "twitch" ||
		p.Links[1].Label != "Live sessions" || p.Links[1].Platform != "youtube" || p.Links[2].Platform != "website" {
		t.Fatalf("platform links: %+v", p.Links)
	}
	if e.count(`SELECT count(*) FROM artists WHERE id = $1 AND links::text LIKE '%platform%'`, a.ID) != 0 {
		t.Fatal("the platform was stored")
	}
	c.want(422, "PATCH", "/api/artist", M{"links": []M{{"label": "", "url": "https://shop.example.test/"}}}, nil)
	c.want(422, "PATCH", "/api/artist", M{"links": []M{{"label": strings.Repeat("x", 41), "url": "https://bsky.app/profile/x"}}}, nil)
	c.want(200, "PATCH", "/api/artist", M{"links": []M{{"label": "Site", "url": "https://example.test/band"}}}, &p)
	c.want(422, "PATCH", "/api/artist", M{"name": ""}, nil)
	c.want(400, "PATCH", "/api/artist", M{"slug": "new-slug"}, nil) // unknown field

	if _, err := e.pool.Exec(context.Background(),
		`UPDATE artists SET image_key = 'art/abc.jpg', stripe_account_id = 'acct_1' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	c.want(200, "GET", "/api/artist", nil, &p)
	if p.ImageURL == nil || *p.ImageURL != "https://media.example.test/art/abc.jpg" || !p.StripeConnected {
		t.Fatalf("artist: %+v", p)
	}
}

func TestMembershipInMeAndIdentity(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	me := c.signIn("member@example.test")
	ctx := context.Background()

	set := func(status string, grace *time.Time) meJSON {
		t.Helper()
		_, err := e.pool.Exec(ctx, `INSERT INTO memberships (user_id, stripe_customer_id, status, grace_until, current_period_end, cancel_at_period_end)
			VALUES ($1, 'cus_1', $2, $3, now() + interval '10 days', true)
			ON CONFLICT (user_id) DO UPDATE SET status = $2, grace_until = $3`, me.User.ID, status, grace)
		if err != nil {
			t.Fatal(err)
		}
		var out meJSON
		c.want(200, "GET", "/api/me", nil, &out)
		if out.User.Membership == nil || out.User.Membership.Status != status {
			t.Fatalf("membership: %+v", out.User.Membership)
		}
		return out
	}
	future, past := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	if m := set("active", nil).User.Membership; !m.Active || !m.CancelAtPeriodEnd || m.CurrentPeriodEnd == nil {
		t.Fatalf("active: %+v", m)
	}
	if set("past_due", &future).User.Membership.Active != true {
		t.Fatal("past_due inside grace should be active")
	}
	if set("past_due", &past).User.Membership.Active {
		t.Fatal("past_due after grace should be inactive")
	}
	if set("past_due", nil).User.Membership.Active || set("canceled", nil).User.Membership.Active || set("incomplete", &future).User.Membership.Active {
		t.Fatal("inactive statuses reported active")
	}

	now := time.Now()
	active := "active"
	pastDue := "past_due"
	if !memberActive(&active, nil, now) || !memberActive(&pastDue, &future, now) || memberActive(&pastDue, &past, now) || memberActive(nil, nil, now) {
		t.Fatal("memberActive")
	}
}

func TestAdminAudit(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	me := c.signIn("admin@example.test")

	e.client().want(401, "GET", "/api/admin/audit", nil, nil)
	var eb errBody
	c.want(403, "GET", "/api/admin/audit", nil, &eb)
	if eb.Error.Code != "forbidden" {
		t.Fatalf("code %q", eb.Error.Code)
	}

	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE users SET is_admin = true WHERE id = $1`, me.User.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := e.pool.Exec(ctx, `INSERT INTO audit_entries (actor, action, details) VALUES ('system', $1, '{"n":1}')`,
			"test."+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	type page struct {
		Items []auditJSON
		Next  string
	}
	var p1, p2, p3 page
	c.want(200, "GET", "/api/admin/audit?limit=2", nil, &p1)
	if len(p1.Items) != 2 || p1.Items[0].Action != "test.e" || p1.Next == "" || string(p1.Items[0].Details) != `{"n":1}` ||
		p1.Items[0].ActorUserID != nil || p1.Items[0].Actor != "system" {
		t.Fatalf("page 1: %+v", p1)
	}
	c.want(200, "GET", "/api/admin/audit?limit=2&cursor="+p1.Next, nil, &p2)
	c.want(200, "GET", "/api/admin/audit?limit=2&cursor="+p2.Next, nil, &p3)
	if len(p2.Items) != 2 || p2.Items[0].Action != "test.c" || len(p3.Items) != 1 || p3.Items[0].Action != "test.a" || p3.Next != "" {
		t.Fatalf("pages: %+v %+v", p2, p3)
	}
	c.want(422, "GET", "/api/admin/audit?cursor=abc", nil, nil)
}

func TestSiteAndBrandFiles(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	dir := e.cfg.BrandAssetsDir
	if err := os.WriteFile(filepath.Join(dir, "logo.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "icon.png"), []byte("\x89PNG\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(filepath.Dir(dir), "secret.txt")
	if err := os.WriteFile(secret, []byte("top secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	var site siteJSON
	c.want(200, "GET", "/api/site", nil, &site)
	if site.Name != testSiteName || site.Tagline != "a tagline" || site.BaseURL != e.cfg.PublicBaseURL ||
		site.SupportEmail != e.cfg.SupportEmail || site.CopyrightEmail != e.cfg.CopyrightEmail ||
		site.LegalEntityName != "Example Entity" || site.AccentColor != "#123456" ||
		site.LogoURL != "/api/site/brand/logo.svg" || site.IconURL != "/api/site/brand/icon.png" ||
		site.MediaBaseURL != e.cfg.MediaBaseURL || site.TermsVersion != e.cfg.TermsVersion ||
		site.MinimumAge != 13 || len(site.SignInMethods) != 1 || site.SignInMethods[0] != "email" {
		t.Fatalf("site: %+v", site)
	}
	if site.MembershipPriceCents != nil {
		t.Fatal("price should be null without a lookup")
	}
	var raw M
	c.want(200, "GET", "/api/site", nil, &raw)
	if v, ok := raw["membershipPriceCents"]; !ok || v != nil {
		t.Fatalf("membershipPriceCents: %v", raw)
	}
	e.m.SetPriceLookup(func(context.Context) (int64, string, bool) { return 800, "usd", true })
	c.want(200, "GET", "/api/site", nil, &site)
	if site.MembershipPriceCents == nil || *site.MembershipPriceCents != 800 || site.Currency != "usd" {
		t.Fatalf("price: %+v", site)
	}

	get := func(rawPath string) (int, string, http.Header) {
		t.Helper()
		// Build the request by hand so the client does not clean the path.
		req, err := http.NewRequest("GET", e.srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.URL.Opaque = rawPath
		noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}

	status, body, hdr := get("/api/site/brand/logo.svg")
	if status != 200 || !strings.Contains(body, "<svg") || !strings.HasPrefix(hdr.Get("Content-Type"), "image/svg+xml") ||
		hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("logo: %d %q %v", status, body, hdr)
	}
	if status, _, _ := get("/api/site/brand/missing.png"); status != 404 {
		t.Fatalf("missing: %d", status)
	}
	for _, p := range []string{
		"/api/site/brand/../secret.txt",
		"/api/site/brand/..%2Fsecret.txt",
		"/api/site/brand/%2e%2e%2fsecret.txt",
		"/api/site/brand/%2e%2e/secret.txt",
		"/api/site/brand/..%5Csecret.txt",
		"/api/site/brand/....//secret.txt",
		"/api/site/brand/sub/../../secret.txt",
		"/api/site/brand/%2Fetc%2Fpasswd",
		"/api/site/brand//etc/passwd",
		"/api/site/brand/..",
		"/api/site/brand/.",
		"/api/site/brand/sub",
		"/api/site/brand/link.txt", // symlink leaving the directory
		"/api/site/brand/logo.svg%00.png",
		"/api/site/brand/.hidden",
	} {
		status, body, _ := get(p)
		t.Logf("%s -> %d", p, status)
		if status == 200 || strings.Contains(body, "top secret") || strings.Contains(body, "root:") {
			t.Errorf("%s: status %d body %q", p, status, body)
		}
	}

	e.cfg.BrandAssetsDir = ""
	if status, _, _ := get("/api/site/brand/logo.svg"); status != 404 {
		t.Fatalf("no brand dir: %d", status)
	}
	c.want(200, "GET", "/api/site", nil, &site)
	if site.LogoURL != "" || site.IconURL != "" {
		t.Fatalf("urls without brand dir: %+v", site)
	}
}

func TestSignupWithAnotherAddress(t *testing.T) {
	e := newEnv(t)
	f := newFakeProvider(t, e)
	f.sub, f.email, f.name = "sub-1", "work@example.test", "Pat"
	c := e.client()
	if loc := f.finish(c, "google", f.begin(c, "google", "?next=/library")); loc != "/auth/welcome" {
		t.Fatalf("redirected to %q", loc)
	}

	// An address that already has an account is refused: the provider is never attached to it.
	e.client().signIn("taken@example.test")
	c.want(409, "POST", "/api/auth/signup", M{"email": "taken@example.test"}, nil)
	c.want(422, "POST", "/api/auth/signup", M{"email": "not an address"}, nil)

	var sent map[string]string
	c.want(202, "POST", "/api/auth/signup", M{"email": "Home@Example.test"}, &sent)
	if sent["sentTo"] != "home@example.test" || e.count(`SELECT count(*) FROM users WHERE email = 'home@example.test'`) != 0 {
		t.Fatalf("sent: %v", sent)
	}
	token := e.lastToken("home@example.test")

	// Opened in another browser: refused, and the link still works where it belongs.
	other := e.client()
	other.want(422, "POST", "/api/auth/email/finish", M{"token": token}, nil)
	if other.me() != nil || e.count(`SELECT count(*) FROM users WHERE email = 'home@example.test'`) != 0 {
		t.Fatal("a sign-up link worked in another browser")
	}

	var out finishJSON
	c.want(200, "POST", "/api/auth/email/finish", M{"token": token}, &out)
	if out.Purpose != "sign_up" || out.Next != "/library" || out.Me.User == nil || out.Me.User.Email != "home@example.test" || out.Me.User.DisplayName != "Pat" {
		t.Fatalf("finish: %+v", out)
	}
	if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider IN ('google','email')`, out.Me.User.ID) != 2 {
		t.Fatal("identities not recorded")
	}
	c.want(404, "GET", "/api/auth/signup", nil, nil)

	// Google now signs in to that account.
	c2 := e.client()
	if loc := f.finish(c2, "google", f.begin(c2, "google", "")); loc != "/" || c2.me() == nil || c2.me().ID != out.Me.User.ID {
		t.Fatalf("returning: %q", loc)
	}
}

func TestSignupCookieIsNeeded(t *testing.T) {
	e := newEnv(t)
	newFakeProvider(t, e)
	c := e.client()
	c.want(404, "GET", "/api/auth/signup", nil, nil)
	c.want(404, "POST", "/api/auth/signup", M{"email": "a@example.test"}, nil)
	// An OAuth state cookie, though signed with the same key, is not a sign-up.
	sealed, err := e.m.sealState(oauthState{Provider: "google", Expires: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	su, _ := url.Parse(e.srv.URL + "/api/auth/signup")
	c.http.Jar.SetCookies(su, []*http.Cookie{{Name: "radio_signup", Value: sealed, Path: "/api/auth"}})
	c.want(404, "GET", "/api/auth/signup", nil, nil)
}

func TestTwitchLinksAndSignsInButNeverCreates(t *testing.T) {
	e := newEnv(t)
	f := newFakeProvider(t, e)
	f.sub, f.name = "tw-1", "PatStreams"

	// Not linked: no account is created or matched.
	c := e.client()
	if loc := f.finish(c, "twitch", f.begin(c, "twitch", "")); loc != "/auth/error?code=not_linked" {
		t.Fatalf("unlinked: %q", loc)
	}
	if c.me() != nil || e.count(`SELECT count(*) FROM users`) != 0 {
		t.Fatal("twitch created an account")
	}

	// Linked from a signed-in account, then used to sign in.
	owner := e.client()
	me := owner.signIn("pat@example.test")
	if loc := f.finish(owner, "twitch", f.begin(owner, "twitch", "?link=1&next=/account")); loc != "/account" {
		t.Fatalf("link: %q", loc)
	}
	if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider = 'twitch' AND provider_user_id = 'tw-1'`, me.User.ID) != 1 {
		t.Fatal("twitch identity not linked")
	}
	c2 := e.client()
	if loc := f.finish(c2, "twitch", f.begin(c2, "twitch", "?next=/library")); loc != "/library" {
		t.Fatalf("sign in: %q", loc)
	}
	if got := c2.me(); got == nil || got.ID != me.User.ID {
		t.Fatal("twitch did not sign in to the linked account")
	}

	// Someone else cannot link the same Twitch account.
	thief := e.client()
	thief.signIn("thief@example.test")
	if loc := f.finish(thief, "twitch", f.begin(thief, "twitch", "?link=1")); loc != "/auth/error?code=conflict" {
		t.Fatalf("second link: %q", loc)
	}

	// It can be removed like any other method.
	owner.want(204, "DELETE", "/api/me/identities/twitch", nil, nil)
	c3 := e.client()
	if loc := f.finish(c3, "twitch", f.begin(c3, "twitch", "")); loc != "/auth/error?code=not_linked" {
		t.Fatalf("removed twitch: %q", loc)
	}
}

func TestDevModeSkipsConfirmation(t *testing.T) {
	e := newEnv(t)
	e.m.skipConfirmation = true
	c := e.client()
	me := c.signIn("dev@example.test")
	e.rec.Reset()

	// The email change applies at once, with no links sent.
	var out struct{ Me meJSON }
	c.want(200, "POST", "/api/me/email", M{"newEmail": "Dev2@example.test"}, &out)
	if out.Me.User == nil || out.Me.User.Email != "dev2@example.test" || len(e.rec.Messages()) != 0 {
		t.Fatalf("change: %+v, %d messages", out.Me.User, len(e.rec.Messages()))
	}
	if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider = 'email' AND provider_user_id = 'dev2@example.test'`, me.User.ID) != 1 {
		t.Fatal("the email identity did not follow the change")
	}
	// Taken addresses are still refused.
	e.client().signIn("taken@example.test")
	c.want(409, "POST", "/api/me/email", M{"newEmail": "taken@example.test"}, nil)

	// Every session counts as confirmed, so deleting needs no link either.
	if u := c.me(); u == nil || u.FreshUntil == nil {
		t.Fatal("session not shown as fresh")
	}
	c.want(204, "DELETE", "/api/me", nil, nil)
	if e.count(`SELECT count(*) FROM users WHERE id = $1 AND deleted_at IS NOT NULL`, me.User.ID) != 1 || len(e.rec.To("dev2@example.test")) != 0 {
		t.Fatal("account not deleted without confirmation")
	}
}

func TestTwitchSubscriberAccess(t *testing.T) {
	e := newEnv(t)
	f := newFakeProvider(t, e)
	ctx := context.Background()
	now := time.Now()
	e.m.now = func() time.Time { return now }

	// The artist: access needs a linked Twitch account, which is the channel.
	art := e.client()
	art.signIn("artist@example.test")
	var a artistJSON
	art.want(200, "POST", "/api/artist", M{"name": "The Band", "slug": "the-band", "acceptTerms": true}, &a)
	if a.TwitchLinked || a.TwitchTier != nil {
		t.Fatalf("new artist: %+v", a)
	}
	art.want(409, "PATCH", "/api/artist", M{"twitchTier": 2}, nil)
	art.want(409, "GET", "/api/artist/twitch/channel", nil, nil)
	f.sub = "tw-artist"
	if loc := f.finish(art, "twitch", f.begin(art, "twitch", "?link=1&next=/artist")); loc != "/artist" {
		t.Fatalf("artist link: %q", loc)
	}
	var channel struct{ Login, DisplayName, URL string }
	art.want(200, "GET", "/api/artist/twitch/channel", nil, &channel)
	if channel.Login != "pat" || channel.URL != "https://www.twitch.tv/pat" {
		t.Fatalf("channel: %+v", channel)
	}
	for _, bad := range []any{0, 4, "2", 1.5} {
		art.want(422, "PATCH", "/api/artist", M{"twitchTier": bad}, nil)
	}
	art.want(200, "PATCH", "/api/artist", M{"twitchTier": 2}, &a)
	if !a.TwitchLinked || a.TwitchTier == nil || *a.TwitchTier != 2 {
		t.Fatalf("access on: %+v", a)
	}
	art.want(200, "PATCH", "/api/artist", M{"bio": "hello"}, &a) // other fields leave it alone
	if a.TwitchTier == nil || *a.TwitchTier != 2 {
		t.Fatalf("after a bio change: %+v", a)
	}
	if e.count(`SELECT count(*) FROM artists WHERE id = $1 AND twitch_broadcaster_id = 'tw-artist'`, a.ID) != 1 {
		t.Fatal("channel not recorded")
	}

	// A listener with no Twitch: nothing to check.
	fan := e.client()
	fanMe := fan.signIn("fan@example.test")
	fanID := fanMe.User.ID
	if u := fan.me(); u.Twitch != nil {
		t.Fatalf("twitch before linking: %+v", u.Twitch)
	}
	if tier, err := e.m.TwitchTier(ctx, fanID, a.ID, "tw-artist"); err != nil || tier != 0 {
		t.Fatalf("unlinked tier %d, %v", tier, err)
	}
	fan.want(409, "POST", "/api/me/twitch/subscriptions/refresh", nil, nil)

	// Linked: the tokens are kept sealed, and checks work.
	f.sub = "tw-fan"
	f.twitchSubs["tw-artist"] = "1000"
	f.twitchFollow = []string{"someone-else", "tw-artist"}
	if loc := f.finish(fan, "twitch", f.begin(fan, "twitch", "?link=1&next=/account")); loc != "/account" {
		t.Fatalf("fan link: %q", loc)
	}
	if u := fan.me(); u.Twitch == nil || !u.Twitch.CanCheckSubscriptions {
		t.Fatalf("twitch after linking: %+v", u.Twitch)
	}
	var sealed []byte
	if err := e.pool.QueryRow(ctx, `SELECT access_token || refresh_token FROM provider_tokens WHERE provider = 'twitch' AND user_id = $1`, fanID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("at-1")) || bytes.Contains(sealed, []byte("rt-1")) {
		t.Fatal("tokens stored in the clear")
	}
	if tier, err := e.m.TwitchTier(ctx, fanID, a.ID, "tw-artist"); err != nil || tier != 1 {
		t.Fatalf("tier %d, %v", tier, err)
	}
	// Within the hour the stored answer stands; after it Twitch is asked again.
	f.mu.Lock()
	f.twitchSubs["tw-artist"] = "3000"
	f.mu.Unlock()
	if tier, _ := e.m.TwitchTier(ctx, fanID, a.ID, "tw-artist"); tier != 1 {
		t.Fatalf("cached tier %d", tier)
	}
	now = now.Add(2 * time.Hour)
	// The access token has expired by now: it is refreshed first.
	if tier, err := e.m.TwitchTier(ctx, fanID, a.ID, "tw-artist"); err != nil || tier != 3 {
		t.Fatalf("rechecked tier %d, %v", tier, err)
	}
	if f.refreshHits != 1 {
		t.Fatalf("refreshes: %d", f.refreshHits)
	}
	// A different channel than the one checked is not trusted.
	if tier, _ := e.m.TwitchTier(ctx, fanID, a.ID, "other-channel"); tier != 0 {
		t.Fatalf("other channel tier %d", tier)
	}
	// "Not subscribed" is asked again after five minutes, not an hour.
	f.mu.Lock()
	delete(f.twitchSubs, "tw-artist")
	f.mu.Unlock()
	now = now.Add(2 * time.Hour)
	if tier, _ := e.m.TwitchTier(ctx, fanID, a.ID, "tw-artist"); tier != 0 {
		t.Fatalf("ended subscription tier %d", tier)
	}
	f.mu.Lock()
	f.twitchSubs["tw-artist"] = "3000"
	f.mu.Unlock()
	now = now.Add(6 * time.Minute)
	if tier, _ := e.m.TwitchTier(ctx, fanID, a.ID, "tw-artist"); tier != 3 {
		t.Fatalf("resubscribed tier %d", tier)
	}
	e.exec(`DELETE FROM twitch_subscriptions`)

	// A whole check finds the followed artist, through two pages of follows.
	var subs twitchSubscriptionsJSON
	fan.want(200, "POST", "/api/me/twitch/subscriptions/refresh", nil, &subs)
	if len(subs.Items) != 1 || subs.Items[0].Artist.Slug != "the-band" || subs.Items[0].Tier != 3 || subs.CheckedAt == nil {
		t.Fatalf("subscriptions: %+v", subs)
	}
	// Asked again at once: the last check is returned without asking Twitch.
	f.mu.Lock()
	delete(f.twitchSubs, "tw-artist")
	f.mu.Unlock()
	fan.want(200, "POST", "/api/me/twitch/subscriptions/refresh", nil, &subs)
	if len(subs.Items) != 1 {
		t.Fatalf("rate limited check: %+v", subs)
	}
	now = now.Add(2 * time.Minute)
	fan.want(200, "POST", "/api/me/twitch/subscriptions/refresh", nil, &subs)
	if len(subs.Items) != 0 {
		t.Fatalf("after the subscription ended: %+v", subs)
	}
	fan.want(200, "GET", "/api/me/twitch/subscriptions", nil, &subs)
	if len(subs.Items) != 0 || subs.CheckedAt == nil {
		t.Fatalf("listed: %+v", subs)
	}

	// Revoked at Twitch: the refresh fails, the tokens are dropped.
	e.exec(`UPDATE provider_tokens SET expires_at = now() - interval '1 day'`)
	f.mu.Lock()
	f.twitchAccess = "revoked"
	f.mu.Unlock()
	e.exec(`UPDATE provider_tokens SET refresh_token = $1 WHERE user_id = $2`, mustSeal(t, e.m, fanID, "refresh", "rt-revoked"), fanID)
	now = now.Add(2 * time.Hour)
	if tier, err := e.m.TwitchTier(ctx, fanID, a.ID, "tw-artist"); err != nil || tier != 0 {
		t.Fatalf("revoked tier %d, %v", tier, err)
	}
	if u := fan.me(); u.Twitch == nil || u.Twitch.CanCheckSubscriptions {
		t.Fatalf("after revoking: %+v", u.Twitch)
	}

	// Tokens sealed with a key this deployment no longer has are dropped.
	f.mu.Lock()
	f.twitchAccess = "at-1"
	f.mu.Unlock()
	c1 := e.client()
	f.finish(c1, "twitch", f.begin(c1, "twitch", ""))
	e.exec(`DELETE FROM twitch_subscriptions`)
	e.m.tokenKey = bytes.Repeat([]byte{7}, 32)
	if tier, err := e.m.TwitchTier(ctx, fanID, a.ID, "tw-artist"); err != nil || tier != 0 {
		t.Fatalf("unreadable tokens tier %d, %v", tier, err)
	}
	if u := fan.me(); u.Twitch == nil || u.Twitch.CanCheckSubscriptions {
		t.Fatalf("after a key change: %+v", u.Twitch)
	}

	// Signing in with Twitch stores fresh tokens again.
	c2 := e.client()
	if loc := f.finish(c2, "twitch", f.begin(c2, "twitch", "")); loc != "/" {
		t.Fatalf("sign in: %q", loc)
	}
	if u := fan.me(); u.Twitch == nil || !u.Twitch.CanCheckSubscriptions {
		t.Fatalf("after signing in: %+v", u.Twitch)
	}

	// Unlinking forgets everything; for the artist it turns access off.
	e.exec(`INSERT INTO twitch_subscriptions (user_id, artist_id, broadcaster_id, tier, checked_at)
	        VALUES ($1, $2, 'tw-artist', 1, now())`, fanID, a.ID)
	if e.count(`SELECT count(*) FROM twitch_subscriptions WHERE user_id = $1`, fanID) != 1 {
		t.Fatal("expected a stored answer before unlinking")
	}
	fan.want(204, "DELETE", "/api/me/identities/twitch", nil, nil)
	if e.count(`SELECT count(*) FROM provider_tokens WHERE provider = 'twitch' AND user_id = $1`, fanID)+e.count(`SELECT count(*) FROM twitch_subscriptions WHERE user_id = $1`, fanID) != 0 {
		t.Fatal("twitch data kept after unlinking")
	}
	art.want(204, "DELETE", "/api/me/identities/twitch", nil, nil)
	art.want(200, "GET", "/api/artist", nil, &a)
	if a.TwitchLinked || a.TwitchTier != nil {
		t.Fatalf("artist after unlinking: %+v", a)
	}
}

func mustSeal(t *testing.T, m *Module, userID uuid.UUID, field, plain string) []byte {
	t.Helper()
	b, err := m.sealToken(userID, field, plain)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTwitchTokensDeletedWithAccount(t *testing.T) {
	e := newEnv(t)
	f := newFakeProvider(t, e)
	e.m.skipConfirmation = true
	c := e.client()
	me := c.signIn("fan@example.test")
	f.sub = "tw-fan"
	f.finish(c, "twitch", f.begin(c, "twitch", "?link=1"))
	if e.count(`SELECT count(*) FROM provider_tokens WHERE provider = 'twitch' AND user_id = $1`, me.User.ID) != 1 {
		t.Fatal("tokens not stored")
	}
	c.want(204, "DELETE", "/api/me", nil, nil)
	if e.count(`SELECT count(*) FROM provider_tokens WHERE provider = 'twitch' AND user_id = $1`, me.User.ID) != 0 {
		t.Fatal("tokens kept after deleting the account")
	}
}

func TestPatreonAccess(t *testing.T) {
	e := newEnv(t)
	f := newFakeProvider(t, e)
	ctx := context.Background()
	now := time.Now()
	e.m.now = func() time.Time { return now }

	// Never a way to sign in.
	var site map[string]any
	e.client().want(200, "GET", "/api/site", nil, &site)
	if site["patreon"] != true || strings.Contains(fmt.Sprint(site["signInMethods"]), "patreon") {
		t.Fatalf("site: patreon %v, methods %v", site["patreon"], site["signInMethods"])
	}
	e.client().want(404, "GET", "/api/auth/oauth/patreon/start", nil, nil)

	// The artist links the account that owns their Patreon page.
	art := e.client()
	art.signIn("artist@example.test")
	var a artistJSON
	art.want(200, "POST", "/api/artist", M{"name": "The Band", "slug": "the-band", "acceptTerms": true}, &a)
	if a.PatreonLinked || a.PatreonMinCents != nil {
		t.Fatalf("new artist: %+v", a)
	}
	art.want(409, "PATCH", "/api/artist", M{"patreonMinCents": 500}, nil)
	art.want(409, "GET", "/api/artist/patreon/tiers", nil, nil)
	f.sub, f.patreonCampaign = "pa-artist", "camp-1"
	f.patreonTiers = []M{
		{"type": "tier", "id": "t-free", "attributes": M{"title": "Free", "amount_cents": 0, "published": true}},
		{"type": "tier", "id": "t-10", "attributes": M{"title": "Fan", "amount_cents": 1000, "published": true}},
		{"type": "tier", "id": "t-3", "attributes": M{"title": "Supporter", "amount_cents": 300, "published": true}},
		{"type": "tier", "id": "t-old", "attributes": M{"title": "Old", "amount_cents": 2000, "published": false}},
	}
	if loc := f.finish(art, "patreon", f.begin(art, "patreon", "?link=1&next=/artist")); loc != "/artist" {
		t.Fatalf("artist link: %q", loc)
	}
	var tiers struct{ Items []patreonTier }
	art.want(200, "GET", "/api/artist/patreon/tiers", nil, &tiers)
	if len(tiers.Items) != 2 || tiers.Items[0].Title != "Supporter" || tiers.Items[0].AmountCents != 300 || tiers.Items[1].ID != "t-10" {
		t.Fatalf("tiers: %+v", tiers.Items)
	}
	for _, bad := range []any{0, -5, 2000000, "500", 2.5} {
		art.want(422, "PATCH", "/api/artist", M{"patreonMinCents": bad}, nil)
	}
	art.want(200, "PATCH", "/api/artist", M{"patreonMinCents": 500}, &a)
	if !a.PatreonLinked || a.PatreonMinCents == nil || *a.PatreonMinCents != 500 {
		t.Fatalf("access on: %+v", a)
	}
	if e.count(`SELECT count(*) FROM artists WHERE id = $1 AND patreon_campaign_id = 'camp-1'`, a.ID) != 1 {
		t.Fatal("page not recorded")
	}

	// Another artist whose Patreon account has no page.
	art2 := e.client()
	art2.signIn("other@example.test")
	art2.want(200, "POST", "/api/artist", M{"name": "Other", "slug": "other-band", "acceptTerms": true}, nil)
	f.sub, f.patreonCampaign = "pa-other", ""
	f.finish(art2, "patreon", f.begin(art2, "patreon", "?link=1"))
	art2.want(409, "GET", "/api/artist/patreon/tiers", nil, nil)
	art2.want(409, "PATCH", "/api/artist", M{"patreonMinCents": 1}, nil)

	// A patron links their account.
	fan := e.client()
	fanID := fan.signIn("fan@example.test").User.ID
	f.sub = "pa-fan"
	f.patreonMembers = []M{
		{"campaign": "camp-1", "status": "active_patron", "cents": 500, "trial": false},
		{"campaign": "camp-elsewhere", "status": "active_patron", "cents": 300, "trial": false},
	}
	if loc := f.finish(fan, "patreon", f.begin(fan, "patreon", "?link=1&next=/account")); loc != "/account" {
		t.Fatalf("fan link: %q", loc)
	}
	if u := fan.me(); u.Patreon == nil || !u.Patreon.CanCheckMemberships || u.Twitch != nil {
		t.Fatalf("me after linking: %+v %+v", u.Patreon, u.Twitch)
	}
	if cents, err := e.m.PatronCents(ctx, fanID, a.ID, "camp-1"); err != nil || cents != 500 {
		t.Fatalf("cents %d, %v", cents, err)
	}
	var ms patreonMembershipsJSON
	fan.want(200, "POST", "/api/me/patreon/memberships/refresh", nil, &ms)
	if len(ms.Items) != 1 || ms.Items[0].Artist.Slug != "the-band" || ms.Items[0].AmountCents != 500 || ms.CheckedAt == nil {
		t.Fatalf("memberships: %+v", ms)
	}

	// Declined payments and free trials do not count; "none" is asked again after five minutes.
	for _, c := range []struct {
		status string
		trial  bool
		want   int
	}{{"declined_patron", false, 0}, {"active_patron", true, 0}, {"former_patron", false, 0}, {"active_patron", false, 500}} {
		f.mu.Lock()
		f.patreonMembers[0]["status"], f.patreonMembers[0]["trial"] = c.status, c.trial
		f.mu.Unlock()
		now = now.Add(2 * time.Hour) // past every stored answer; the token also needs a refresh
		if cents, err := e.m.PatronCents(ctx, fanID, a.ID, "camp-1"); err != nil || cents != c.want {
			t.Fatalf("%s trial %v: %d, %v", c.status, c.trial, cents, err)
		}
	}
	// Each refresh used the newest single-use refresh token.
	if f.refreshHits < 4 {
		t.Fatalf("refreshes: %d", f.refreshHits)
	}

	// Removing Patreon is always allowed, but it never counts as a way in.
	solo := e.client()
	soloMe := solo.signIn("solo@example.test")
	f.sub = "pa-solo"
	f.finish(solo, "patreon", f.begin(solo, "patreon", "?link=1"))
	solo.want(409, "DELETE", "/api/me/identities/email", nil, nil)
	solo.want(204, "DELETE", "/api/me/identities/patreon", nil, nil)
	if e.count(`SELECT count(*) FROM provider_tokens WHERE user_id = $1`, soloMe.User.ID) != 0 {
		t.Fatal("patreon tokens kept after unlinking")
	}

	// Unlinking forgets the fan's answers; for the artist it turns access off.
	if e.count(`SELECT count(*) FROM patreon_memberships WHERE user_id = $1`, fanID) == 0 {
		t.Fatal("expected stored answers before unlinking")
	}
	fan.want(204, "DELETE", "/api/me/identities/patreon", nil, nil)
	if e.count(`SELECT count(*) FROM patreon_memberships WHERE user_id = $1`, fanID)+
		e.count(`SELECT count(*) FROM provider_tokens WHERE user_id = $1`, fanID) != 0 {
		t.Fatal("patreon data kept after unlinking")
	}
	art.want(204, "DELETE", "/api/me/identities/patreon", nil, nil)
	art.want(200, "GET", "/api/artist", nil, &a)
	if a.PatreonLinked || a.PatreonMinCents != nil {
		t.Fatalf("artist after unlinking: %+v", a)
	}
}

func TestManifestAndAppIcons(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	var mf manifestJSON
	c.want(200, "GET", "/manifest.webmanifest", nil, &mf)
	if mf.Name != testSiteName || mf.StartURL != "/" || mf.Display != "standalone" || mf.ThemeColor != "#123456" {
		t.Fatalf("manifest: %+v", mf)
	}
	srcs := map[string]bool{}
	for _, ic := range mf.Icons {
		srcs[ic.Src+" "+ic.Sizes+" "+ic.Purpose] = true
	}
	for _, want := range []string{"/app-icon-192.png 192x192 ", "/app-icon-512.png 512x512 ", "/app-icon-512.png 512x512 maskable"} {
		if !srcs[want] {
			t.Fatalf("icons %v lack %q", srcs, want)
		}
	}
	for path, size := range map[string]int{"/app-icon-192.png": 192, "/app-icon-512.png": 512, "/apple-touch-icon.png": 180} {
		resp, err := http.Get(e.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(resp.Body)
		resp.Body.Close()
		if err != nil || img.Bounds().Dx() != size || img.Bounds().Dy() != size {
			t.Fatalf("%s: %v %v", path, err, img)
		}
		// Corner in the accent colour, centre dot white.
		if r, g, b, _ := img.At(1, 1).RGBA(); r>>8 != 0x12 || g>>8 != 0x34 || b>>8 != 0x56 {
			t.Fatalf("%s corner = %x %x %x", path, r>>8, g>>8, b>>8)
		}
		if r, _, _, _ := img.At(size/2, size/2).RGBA(); r>>8 != 0xff {
			t.Fatalf("%s centre not white", path)
		}
	}

	// The site's own icons win.
	dir := e.cfg.BrandAssetsDir
	for _, f := range []string{"icon-192.png", "icon-512.png", "icon.svg"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c.want(200, "GET", "/manifest.webmanifest", nil, &mf)
	srcs = map[string]bool{}
	for _, ic := range mf.Icons {
		srcs[ic.Src+" "+ic.Sizes] = true
	}
	for _, want := range []string{"/api/site/brand/icon-192.png 192x192", "/api/site/brand/icon-512.png 512x512", "/api/site/brand/icon.svg any"} {
		if !srcs[want] {
			t.Fatalf("icons %v lack %q", srcs, want)
		}
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(e.srv.URL + "/app-icon-192.png")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/api/site/brand/icon-192.png" {
		t.Fatalf("own icon: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if shortName("A Rather Long Listening Room") != "A" || shortName("Harbourlights Radio") != "Harbourlight" || shortName("Short") != "Short" {
		t.Fatal("shortName")
	}
}
