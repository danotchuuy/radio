package accounts

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const testScheme = "com.example.radio"

// verifier is a valid PKCE verifier (43 or more unreserved characters).
const testVerifier = "test-verifier-0123456789-abcdefghijklmnopqrstuvwxyz"

// clock lets a test move the module's time.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }

func withClock(e *env) *clock {
	c := &clock{t: time.Now()}
	e.m.now = c.now
	return c
}

func appEnv(t *testing.T) *env {
	e := newEnv(t)
	e.cfg.AppAuthCallbackScheme = testScheme
	return e
}

// appStart is the start query an app sends.
func appStart(verifier string) string {
	return "?app=1&code_challenge=" + pkceChallenge(verifier) + "&code_challenge_method=S256"
}

// appCode pulls the one-time code out of the app callback URL.
func appCode(t *testing.T, loc string) string {
	t.Helper()
	prefix := testScheme + "://auth/callback?"
	if !strings.HasPrefix(loc, prefix) {
		t.Fatalf("not sent to the app: %q", loc)
	}
	q, _ := url.ParseQuery(strings.TrimPrefix(loc, prefix))
	if q.Get("code") == "" {
		t.Fatalf("no code in %q", loc)
	}
	return q.Get("code")
}

func (e *env) exchange(status int, code, verifier, device string) appSessionJSON {
	e.t.Helper()
	var out appSessionJSON
	c := e.client() // an app has no session yet, and sends the CSRF header like the website
	if status == 200 {
		c.want(200, "POST", "/api/auth/app/exchange", M{"code": code, "codeVerifier": verifier, "device": device}, &out)
		if out.SessionToken == "" || out.Me.User == nil {
			e.t.Fatalf("exchange: %+v", out)
		}
	} else {
		var eb errBody
		c.want(status, "POST", "/api/auth/app/exchange", M{"code": code, "codeVerifier": verifier}, &eb)
		if status == 400 && eb.Error.Code != "invalid_grant" {
			e.t.Fatalf("exchange error: %+v", eb)
		}
	}
	return out
}

func (e *env) bearer(token string) *client {
	c := e.client()
	c.csrf, c.bearer = false, token
	return c
}

func TestAppSignInWithProvider(t *testing.T) {
	e := appEnv(t)
	clk := withClock(e)
	f := newFakeProvider(t, e)
	f.sub, f.email, f.name = "sub-1", "pat@example.test", "Pat P"

	// A new account: the welcome step runs in the auth sheet, then hands over a code.
	c := e.client()
	if loc := f.finish(c, "google", f.begin(c, "google", appStart(testVerifier))); loc != "/auth/welcome" {
		t.Fatalf("redirected to %q", loc)
	}
	var pending map[string]any
	c.want(200, "GET", "/api/auth/signup", nil, &pending)
	if pending["app"] != true || pending["email"] != "pat@example.test" {
		t.Fatalf("pending: %v", pending)
	}
	var done map[string]string
	c.want(200, "POST", "/api/auth/signup", M{"email": "pat@example.test"}, &done)
	code := appCode(t, done["appRedirect"])
	if c.me() != nil {
		t.Fatal("the auth sheet got a session cookie")
	}
	// A wrong verifier uses the code up.
	e.exchange(400, code, testVerifier+"x", "")
	e.exchange(400, code, testVerifier, "")

	// Returning: straight back to the app with a code.
	c2 := e.client()
	loc := f.finish(c2, "google", f.begin(c2, "google", appStart(testVerifier)))
	code = appCode(t, loc)
	if strings.Contains(loc, "error") || c2.me() != nil {
		t.Fatalf("callback: %q", loc)
	}
	out := e.exchange(200, code, testVerifier, "Pat’s iPhone")
	if out.Me.User.Email != "pat@example.test" {
		t.Fatalf("me: %+v", out.Me.User)
	}
	e.exchange(400, code, testVerifier, "") // single use

	// The session is a normal one, named after the device.
	app := e.bearer(out.SessionToken)
	var sessions struct{ Items []sessionJSON }
	app.want(200, "GET", "/api/me/sessions", nil, &sessions)
	if len(sessions.Items) != 1 || sessions.Items[0].Device != "Pat’s iPhone" || !sessions.Items[0].Current {
		t.Fatalf("sessions: %+v", sessions.Items)
	}

	// A code lasts a minute.
	c3 := e.client()
	code = appCode(t, f.finish(c3, "google", f.begin(c3, "google", appStart(testVerifier))))
	clk.add(61 * time.Second)
	e.exchange(400, code, testVerifier, "")

	// A failure goes back to the app too, with the /auth/error code.
	f.sub, f.verified = "sub-2", false
	c4 := e.client()
	if loc := f.finish(c4, "google", f.begin(c4, "google", appStart(testVerifier))); loc != testScheme+"://auth/callback?error=email_unverified" {
		t.Fatalf("redirected to %q", loc)
	}
	// A wrong state still goes back to the app: its sealed cookie names it.
	c5 := e.client()
	f.begin(c5, "google", appStart(testVerifier))
	if loc := f.finish(c5, "google", "wrong-state"); loc != testScheme+"://auth/callback?error=invalid_state" {
		t.Fatalf("redirected to %q", loc)
	}
}

func TestAppStartValidation(t *testing.T) {
	e := appEnv(t)
	newFakeProvider(t, e)
	c := e.client()
	for _, q := range []string{
		"?app=1",
		"?app=1&code_challenge=short",
		"?app=1&code_challenge=" + pkceChallenge(testVerifier) + "&code_challenge_method=plain",
		appStart(testVerifier) + "&link=1",
	} {
		c.want(422, "GET", "/api/auth/oauth/google/start"+q, nil, nil)
	}
	e.cfg.AppAuthCallbackScheme = ""
	c.want(404, "GET", "/api/auth/oauth/google/start"+appStart(testVerifier), nil, nil)
	e.exchange(404, "x", testVerifier, "")
	c.want(404, "POST", "/api/auth/email/start", M{"email": "a@example.test", "app": true}, nil)
}

var codeRE = regexp.MustCompile(`code in the app to (?:sign in|finish): (\d{6})`)

func (e *env) lastCode(address string) string {
	e.t.Helper()
	msg, ok := e.rec.Last(address)
	if !ok {
		e.t.Fatalf("no email to %s", address)
	}
	mt := codeRE.FindStringSubmatch(msg.Text)
	if mt == nil || !strings.Contains(msg.HTML, mt[1]) || !strings.Contains(msg.Subject, mt[1]) {
		e.t.Fatalf("no code in email to %s: %s", address, msg.Text)
	}
	return mt[1]
}

func wrongCode(code string) string {
	if code == "000000" {
		return "000001"
	}
	return "000000"
}

// appEmailSignIn signs an app in with an emailed code and returns its session token.
func (e *env) appEmailSignIn(email string) string {
	e.t.Helper()
	c := e.client() // no cookie jar use: the session comes back in the body
	c.want(202, "POST", "/api/auth/email/start", M{"email": email, "app": true}, nil)
	var out appSessionJSON
	c.want(200, "POST", "/api/auth/email/finish", M{"email": email, "code": e.lastCode(email), "app": true, "device": "Test Mac"}, &out)
	if out.SessionToken == "" || out.Me.User == nil {
		e.t.Fatalf("finish: %+v", out)
	}
	return out.SessionToken
}

func TestAppEmailCode(t *testing.T) {
	e := appEnv(t)
	clk := withClock(e)
	c := e.client()
	start := func(email string) string {
		t.Helper()
		c.want(202, "POST", "/api/auth/email/start", M{"email": email, "app": true}, nil)
		return e.lastCode(email)
	}
	finish := func(status int, email, code string) (appSessionJSON, errBody) {
		t.Helper()
		var out appSessionJSON
		var eb errBody
		if status == 200 {
			c.want(200, "POST", "/api/auth/email/finish", M{"email": email, "code": code, "app": true}, &out)
		} else {
			c.want(status, "POST", "/api/auth/email/finish", M{"email": email, "code": code, "app": true}, &eb)
		}
		return out, eb
	}

	// The email carries a code and a link for the website.
	code := start("ada@example.test")
	if tok := e.lastToken("ada@example.test"); tok == "" {
		t.Fatal("no link")
	}
	for i := 0; i < emailCodeAttempts-1; i++ {
		finish(422, "ada@example.test", wrongCode(code))
	}
	out, _ := finish(200, "ADA@example.test", code)
	if out.Me.User.Email != "ada@example.test" {
		t.Fatalf("me: %+v", out.Me.User)
	}
	finish(422, "ada@example.test", code) // used
	if c.me() != nil {
		t.Fatal("a code sign-in set a cookie")
	}

	// Too many wrong tries end the code.
	code = start("ada@example.test")
	for i := 0; i < emailCodeAttempts; i++ {
		finish(422, "ada@example.test", wrongCode(code))
	}
	finish(422, "ada@example.test", code)

	// It expires after ten minutes (the link lasts longer).
	code = start("ada@example.test")
	clk.add(emailCodeTTL + time.Second)
	finish(422, "ada@example.test", code)

	// Nothing says whether an address has an account.
	_, known := finish(422, "ada@example.test", "123456")
	c.want(202, "POST", "/api/auth/email/start", M{"email": "nobody@example.test", "app": true}, nil)
	_, unknown := finish(422, "never-asked@example.test", "123456")
	if known.Error != unknown.Error || known.Error.Code != "invalid" {
		t.Fatalf("errors differ: %+v vs %+v", known, unknown)
	}
	// A brand-new address is signed up by its code, as by its link.
	code = e.lastCode("nobody@example.test")
	if out, _ := finish(200, "nobody@example.test", code); out.Me.User.Email != "nobody@example.test" {
		t.Fatalf("new address: %+v", out.Me.User)
	}

	// A code is only for apps.
	c.want(422, "POST", "/api/auth/email/finish", M{"email": "ada@example.test", "code": "123456"}, nil)
	// An account with email sign-in turned off gets no code.
	e.exec(`DELETE FROM sign_in_identities WHERE provider = 'email' AND provider_user_id = 'ada@example.test'`)
	e.exec(`INSERT INTO sign_in_identities (user_id, provider, provider_user_id) SELECT id, 'google', 'g-ada' FROM users WHERE email = 'ada@example.test'`)
	c.want(202, "POST", "/api/auth/email/start", M{"email": "ada@example.test", "app": true}, nil)
	if msg, _ := e.rec.Last("ada@example.test"); codeRE.MatchString(msg.Text) {
		t.Fatalf("a code was sent for an account with email sign-in off: %s", msg.Text)
	}
}

func TestBearerSessions(t *testing.T) {
	e := appEnv(t)
	clk := withClock(e)
	token := e.appEmailSignIn("bo@example.test")
	app := e.bearer(token)

	// Signed in, with no CSRF header and no cookie.
	if u := app.me(); u == nil || u.Email != "bo@example.test" {
		t.Fatalf("me: %+v", u)
	}
	var me meJSON
	app.want(200, "PATCH", "/api/me", M{"displayName": "Bo"}, &me)
	if me.User.DisplayName != "Bo" {
		t.Fatalf("patch: %+v", me.User)
	}
	// A cookie still needs the CSRF header.
	web := e.client()
	web.signIn("bo@example.test")
	web.csrf = false
	web.want(403, "PATCH", "/api/me", M{"displayName": "X"}, nil)

	// Extending a bearer session sets no cookie.
	clk.add(10 * time.Minute)
	resp := app.want(200, "GET", "/api/me", nil, nil)
	if len(resp.Cookies()) != 0 {
		t.Fatalf("bearer response set cookies: %v", resp.Cookies())
	}

	// A token that is not a session is 401, not an anonymous caller.
	var eb errBody
	resp = e.bearer("not-a-session").want(401, "GET", "/api/me", nil, &eb)
	if eb.Error.Code != "unauthenticated" || resp.Header.Get("WWW-Authenticate") == "" {
		t.Fatalf("bad token: %+v", eb)
	}
	empty := e.client()
	empty.header = map[string]string{"Authorization": "Bearer "}
	empty.want(401, "GET", "/api/me", nil, nil)
	// Off /api the header means nothing.
	if r := e.bearer("not-a-session").do("GET", "/elsewhere", nil, nil); r.StatusCode == 401 {
		t.Fatal("bearer checked outside /api")
	}

	// The website can end the app's session, and the app can end its own.
	var sessions struct{ Items []sessionJSON }
	web.csrf = true
	web.want(200, "GET", "/api/me/sessions", nil, &sessions)
	var appSession string
	for _, s := range sessions.Items {
		if s.Device == "Test Mac" {
			appSession = s.ID.String()
		}
	}
	if appSession == "" {
		t.Fatalf("no app session listed: %+v", sessions.Items)
	}
	web.want(204, "DELETE", "/api/me/sessions/"+appSession, nil, nil)
	app.want(401, "GET", "/api/me", nil, nil)

	app = e.bearer(e.appEmailSignIn("bo@example.test"))
	app.want(204, "POST", "/api/auth/logout", nil, nil)
	app.want(401, "GET", "/api/me", nil, nil)
	if web.me() == nil {
		t.Fatal("logging the app out ended the website's session")
	}
	_ = http.StatusOK
}

func TestAppSignupWithAnotherAddress(t *testing.T) {
	e := appEnv(t)
	f := newFakeProvider(t, e)
	f.sub, f.email, f.name = "sub-1", "work@example.test", "Pat"
	c := e.client()
	f.finish(c, "google", f.begin(c, "google", appStart(testVerifier)))

	var sent map[string]any
	c.want(202, "POST", "/api/auth/signup", M{"email": "home@example.test"}, &sent)
	if sent["code"] != true {
		t.Fatalf("sent: %v", sent)
	}
	msg, _ := e.rec.Last("home@example.test")
	if strings.Contains(msg.Text, "/auth/link") {
		t.Fatalf("an app sign-up email carries a link: %s", msg.Text)
	}
	code := e.lastCode("home@example.test")

	// Only the sheet that started it can finish it.
	e.client().want(404, "POST", "/api/auth/signup/code", M{"email": "home@example.test", "code": code}, nil)
	c.want(422, "POST", "/api/auth/signup/code", M{"email": "home@example.test", "code": wrongCode(code)}, nil)
	var done map[string]string
	c.want(200, "POST", "/api/auth/signup/code", M{"email": "home@example.test", "code": code}, &done)
	out := e.exchange(200, appCode(t, done["appRedirect"]), testVerifier, "iPad")
	if out.Me.User.Email != "home@example.test" || out.Me.User.DisplayName != "Pat" {
		t.Fatalf("me: %+v", out.Me.User)
	}
	if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider IN ('google','email')`, out.Me.User.ID) != 2 {
		t.Fatal("identities not recorded")
	}
	c.want(404, "GET", "/api/auth/signup", nil, nil)
}
