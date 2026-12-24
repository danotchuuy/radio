package accounts

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/riverqueue/river"
)

const (
	appleServices = "com.example.radio.web"
	appleBundle   = "com.example.radio"
)

// fakeApple stands in for appleid.apple.com: its keys, token and revoke
// endpoints. It checks the client secret's ES256 signature and claims.
type fakeApple struct {
	t   *testing.T
	srv *httptest.Server
	rsa *rsa.PrivateKey
	ec  *ecdsa.PrivateKey

	mu       sync.Mutex
	sub      string
	email    string
	verified any
	nonce    string // the nonce put in identity tokens from the token endpoint
	revoked  []url.Values
	codes    map[string]string // authorization code -> client id it was issued to
}

func newFakeApple(t *testing.T, e *env) *fakeApple {
	t.Helper()
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeApple{t: t, rsa: rk, ec: ek, verified: "true", codes: map[string]string{"web-code": appleServices, "native-code": appleBundle}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/keys", func(w http.ResponseWriter, r *http.Request) {
		enc := base64.RawURLEncoding.EncodeToString
		json.NewEncoder(w).Encode(M{"keys": []M{{"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": enc(rk.N.Bytes()), "e": enc(big.NewInt(int64(rk.E)).Bytes())}}})
	})
	mux.HandleFunc("POST /auth/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		id := r.Form.Get("client_id")
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.secretOK(r.Form.Get("client_secret"), id) || r.Form.Get("grant_type") != "authorization_code" ||
			f.codes[r.Form.Get("code")] != id {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		if id == appleServices && r.Form.Get("redirect_uri") != e.cfg.PublicBaseURL+"/api/auth/oauth/apple/callback" {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		json.NewEncoder(w).Encode(M{"access_token": "apple-at", "refresh_token": "apple-rt-" + id, "expires_in": 3600,
			"token_type": "Bearer", "id_token": f.idToken(f.rsa, id, f.nonce, time.Hour)})
	})
	mux.HandleFunc("POST /auth/revoke", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.secretOK(r.Form.Get("client_secret"), r.Form.Get("client_id")) {
			http.Error(w, `{"error":"invalid_client"}`, 400)
			return
		}
		f.revoked = append(f.revoked, r.Form)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)

	der, err := x509.MarshalPKCS8PrivateKey(ek)
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.AppleTeamID, e.cfg.AppleKeyID = "TEAM123", "KEY123"
	e.cfg.ApplePrivateKey = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	e.cfg.AppleServicesID, e.cfg.AppleBundleIDs = appleServices, []string{appleBundle}
	e.m.apple = providerEndpoints{AuthURL: f.srv.URL + "/auth/authorize", TokenURL: f.srv.URL + "/auth/token",
		JWKSURL: f.srv.URL + "/auth/keys", RevokeURL: f.srv.URL + "/auth/revoke", Issuers: []string{"https://appleid.apple.com"}}
	e.m.httpClient = f.srv.Client()
	return f
}

// secretOK checks an ES256 client secret made by appleClientSecret.
func (f *fakeApple) secretOK(secret, clientID string) bool {
	parts := strings.Split(secret, ".")
	if len(parts) != 3 {
		return false
	}
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	var h struct{ Alg, Kid string }
	var c struct {
		Iss, Aud, Sub string
		Iat, Exp      int64
	}
	if json.Unmarshal(hb, &h) != nil || json.Unmarshal(cb, &c) != nil || len(sig) != 64 {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	ok := ecdsa.Verify(&f.ec.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
	return ok && h.Alg == "ES256" && h.Kid == "KEY123" && c.Iss == "TEAM123" && c.Aud == "https://appleid.apple.com" &&
		c.Sub == clientID && c.Exp > time.Now().Unix() && c.Exp-c.Iat <= 15552000
}

// idToken signs an identity token with key, as Apple would.
func (f *fakeApple) idToken(key *rsa.PrivateKey, aud, nonce string, life time.Duration) string {
	enc := base64.RawURLEncoding.EncodeToString
	h, _ := json.Marshal(M{"alg": "RS256", "kid": "k1"})
	c, _ := json.Marshal(M{"iss": "https://appleid.apple.com", "aud": aud, "exp": time.Now().Add(life).Unix(), "iat": time.Now().Unix(),
		"sub": f.sub, "email": f.email, "email_verified": f.verified, "is_private_email": "true", "nonce": nonce})
	signing := enc(h) + "." + enc(c)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		f.t.Fatal(err)
	}
	return signing + "." + enc(sig)
}

func hashedNonce(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

const rawNonce = "raw-nonce-0123456789abcdef"

// native posts to the native route.
func (f *fakeApple) native(c *client, status int, token string, out any) {
	f.t.Helper()
	c.want(status, "POST", "/api/auth/apple/native", M{"identityToken": token, "authorizationCode": "native-code",
		"nonce": rawNonce, "fullName": M{"givenName": "Ada", "familyName": "Lovelace"}, "device": "Ada’s iPhone"}, out)
}

// webSignIn runs the website flow up to the GET that follows Apple's POST,
// and returns where the site sends the browser.
func (f *fakeApple) webSignIn(c *client, query, user string) string {
	f.t.Helper()
	resp := c.want(302, "GET", "/api/auth/oauth/apple/start"+query, nil, nil)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	q := loc.Query()
	if q.Get("response_mode") != "form_post" || q.Get("scope") != "name email" || q.Get("client_id") != appleServices ||
		q.Get("nonce") == "" || q.Get("code_challenge") != "" || q.Get("redirect_uri") != c.e.cfg.PublicBaseURL+"/api/auth/oauth/apple/callback" {
		f.t.Fatalf("authorization request: %v", q)
	}
	f.mu.Lock()
	f.nonce = q.Get("nonce")
	f.mu.Unlock()

	// Apple's POST arrives with no cookies (they are SameSite=Lax).
	bare := c.e.client()
	form := url.Values{"code": {"web-code"}, "state": {q.Get("state")}}
	if user != "" {
		form.Set("user", user)
	}
	req, _ := http.NewRequest("POST", c.e.srv.URL+"/api/auth/oauth/apple/callback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://appleid.apple.com")
	post, err := bare.http.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	post.Body.Close()
	if post.StatusCode != 303 || post.Header.Get("Location") != "/api/auth/oauth/apple/callback" {
		f.t.Fatalf("form_post answer: %d %q", post.StatusCode, post.Header.Get("Location"))
	}
	// The browser follows the 303 as a top-level GET, with its Lax cookies and the kept answer.
	u, _ := url.Parse(c.e.srv.URL + "/api/auth/oauth/apple/callback")
	c.http.Jar.SetCookies(u, post.Cookies())
	return c.want(302, "GET", "/api/auth/oauth/apple/callback", nil, nil).Header.Get("Location")
}

func TestAppleWebSignInAndLink(t *testing.T) {
	e := newEnv(t)
	f := newFakeApple(t, e)
	f.sub, f.email = "apple-sub-1", "abc123@privaterelay.appleid.com"

	var site siteJSON
	e.client().want(200, "GET", "/api/site", nil, &site)
	if strings.Join(site.SignInMethods, ",") != "email,apple" {
		t.Fatalf("sign-in methods: %v", site.SignInMethods)
	}

	// A new account: the name comes only with this first answer.
	c := e.client()
	loc := f.webSignIn(c, "?next=/library", `{"name":{"firstName":"Ada","lastName":"Lovelace"},"email":"abc123@privaterelay.appleid.com"}`)
	if loc != "/auth/welcome" {
		t.Fatalf("redirected to %q", loc)
	}
	var done finishJSON
	c.want(200, "POST", "/api/auth/signup", M{"email": "abc123@privaterelay.appleid.com"}, &done)
	if done.Me.User == nil || done.Me.User.DisplayName != "Ada Lovelace" || done.Next != "/library" {
		t.Fatalf("sign-up: %+v", done)
	}
	if e.count(`SELECT count(*) FROM provider_tokens WHERE user_id = $1 AND provider = 'apple' AND client_id = $2`, done.Me.User.ID, appleServices) != 1 {
		t.Fatal("apple tokens not kept")
	}

	// Returning: matched by sub.
	c2 := e.client()
	if loc := f.webSignIn(c2, "", ""); loc != "/" || c2.me() == nil || c2.me().ID != done.Me.User.ID {
		t.Fatalf("returning: %q", loc)
	}

	// The answer can be used once, and a wrong state is refused.
	c3 := e.client()
	c3.want(302, "GET", "/api/auth/oauth/apple/callback", nil, nil)
	if c3.me() != nil {
		t.Fatal("signed in with no answer")
	}

	// Linking to a signed-in account (the session cookie comes with the GET).
	owner := e.client()
	ownerMe := owner.signIn("grace@example.test")
	f.sub, f.email = "apple-sub-2", "grace@icloud.example"
	if loc := f.webSignIn(owner, "?link=1&next=/account", ""); loc != "/account" {
		t.Fatalf("link: %q", loc)
	}
	if e.count(`SELECT count(*) FROM sign_in_identities WHERE user_id = $1 AND provider = 'apple' AND provider_user_id = 'apple-sub-2'`, ownerMe.User.ID) != 1 {
		t.Fatal("not linked")
	}

	// Unlinking revokes the tokens.
	owner.want(204, "DELETE", "/api/me/identities/apple", nil, nil)
	if len(f.revoked) != 1 || f.revoked[0].Get("token") != "apple-rt-"+appleServices || f.revoked[0].Get("client_id") != appleServices ||
		f.revoked[0].Get("token_type_hint") != "refresh_token" {
		t.Fatalf("revoked: %v", f.revoked)
	}
}

func TestAppleNative(t *testing.T) {
	e := newEnv(t)
	f := newFakeApple(t, e)
	f.sub, f.email = "apple-native-1", "xyz@privaterelay.appleid.com"
	c := e.client()

	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	for name, tok := range map[string]string{
		"signed by another key": f.idToken(other, appleBundle, hashedNonce(rawNonce), time.Hour),
		"for another app":       f.idToken(f.rsa, "com.other.app", hashedNonce(rawNonce), time.Hour),
		"expired":               f.idToken(f.rsa, appleBundle, hashedNonce(rawNonce), -time.Minute),
		"wrong nonce":           f.idToken(f.rsa, appleBundle, hashedNonce("other"), time.Hour),
		"raw nonce":             f.idToken(f.rsa, appleBundle, rawNonce, time.Hour),
		"not a token":           "abc.def.ghi",
	} {
		var eb errBody
		c.want(401, "POST", "/api/auth/apple/native", M{"identityToken": tok, "authorizationCode": "native-code", "nonce": rawNonce}, &eb)
		if eb.Error.Code != "unauthenticated" {
			t.Fatalf("%s: %+v", name, eb)
		}
	}
	f.verified = false
	f.native(c, 422, f.idToken(f.rsa, appleBundle, hashedNonce(rawNonce), time.Hour), nil)
	f.verified = true // a boolean works as well as "true"

	// A new account: the app gets a ticket and runs the sign-up itself.
	tok := f.idToken(f.rsa, appleBundle, hashedNonce(rawNonce), time.Hour)
	var started struct {
		Signup struct{ Provider, Email, Name, Ticket string }
	}
	f.native(c, 202, tok, &started)
	if started.Signup.Ticket == "" || started.Signup.Email != "xyz@privaterelay.appleid.com" || started.Signup.Name != "Ada Lovelace" {
		t.Fatalf("signup: %+v", started)
	}
	if e.count(`SELECT count(*) FROM users`) != 0 {
		t.Fatal("an account was created before the sign-up")
	}
	app := e.client()
	app.header = map[string]string{signupTicketHeader: started.Signup.Ticket}
	var pending map[string]any
	app.want(200, "GET", "/api/auth/signup", nil, &pending)
	if pending["app"] != true || pending["provider"] != "apple" {
		t.Fatalf("pending: %v", pending)
	}
	var out appSessionJSON
	app.want(200, "POST", "/api/auth/signup", M{"email": "xyz@privaterelay.appleid.com", "device": "Ada’s iPhone"}, &out)
	if out.SessionToken == "" || out.Me.User.DisplayName != "Ada Lovelace" {
		t.Fatalf("sign-up: %+v", out)
	}
	userID := out.Me.User.ID
	if e.count(`SELECT count(*) FROM provider_tokens WHERE user_id = $1 AND provider = 'apple' AND client_id = $2`, userID, appleBundle) != 1 {
		t.Fatal("apple tokens not kept")
	}

	// Returning: straight to a session, matched by sub even with another address.
	f.email = "changed@privaterelay.appleid.com"
	var back appSessionJSON
	f.native(c, 200, f.idToken(f.rsa, appleBundle, hashedNonce(rawNonce), time.Hour), &back)
	if back.Me.User.ID != userID {
		t.Fatalf("returning: %+v", back.Me.User)
	}
	var sessions struct{ Items []sessionJSON }
	e.bearer(back.SessionToken).want(200, "GET", "/api/me/sessions", nil, &sessions)
	if len(sessions.Items) != 2 || sessions.Items[0].Device != "Ada’s iPhone" {
		t.Fatalf("sessions: %+v", sessions.Items)
	}

	// Deleting the account revokes Apple's tokens.
	e.m.skipConfirmation = true
	e.bearer(back.SessionToken).want(204, "DELETE", "/api/me", nil, nil)
	if len(f.revoked) != 1 || f.revoked[0].Get("client_id") != appleBundle || f.revoked[0].Get("token") != "apple-rt-"+appleBundle {
		t.Fatalf("revoked: %v", f.revoked)
	}
	if e.count(`SELECT count(*) FROM provider_tokens WHERE user_id = $1`, userID) != 0 {
		t.Fatal("tokens kept after deletion")
	}
}

func TestAppleRevokeJob(t *testing.T) {
	e := newEnv(t)
	f := newFakeApple(t, e)
	userID := e.client().signIn("job@example.test").User.ID
	args := AppleRevokeArgs{UserID: userID, ClientID: appleBundle, Sealed: mustSeal(t, e.m, userID, sealField("apple", "refresh"), "rt-job")}
	w := &appleRevokeWorker{m: e.m}
	if err := w.Work(context.Background(), &river.Job[AppleRevokeArgs]{Args: args}); err != nil {
		t.Fatal(err)
	}
	if len(f.revoked) != 1 || f.revoked[0].Get("token") != "rt-job" {
		t.Fatalf("revoked: %v", f.revoked)
	}
	// Apple refusing is retried; a token sealed with another key is given up on.
	f.srv.Close()
	if err := w.Work(context.Background(), &river.Job[AppleRevokeArgs]{Args: args}); err == nil {
		t.Fatal("an unreachable Apple did not fail the job")
	}
	args.Sealed = []byte("garbage")
	if err := w.Work(context.Background(), &river.Job[AppleRevokeArgs]{Args: args}); err != nil {
		t.Fatal(err)
	}
}

func TestAppleNotConfigured(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	c.want(404, "GET", "/api/auth/oauth/apple/start", nil, nil)
	c.want(404, "POST", "/api/auth/oauth/apple/callback", nil, nil)
	c.want(404, "POST", "/api/auth/oauth/google/callback", nil, nil) // only Apple posts
	c.want(404, "POST", "/api/auth/apple/native", M{"identityToken": "x", "authorizationCode": "y", "nonce": rawNonce}, nil)
	var site siteJSON
	c.want(200, "GET", "/api/site", nil, &site)
	for _, m := range site.SignInMethods {
		if m == "apple" {
			t.Fatal("apple offered without configuration")
		}
	}
	// Web only (no bundle IDs): the native route stays off.
	f := newFakeApple(t, e)
	_ = f
	e.cfg.AppleBundleIDs = nil
	c.want(404, "POST", "/api/auth/apple/native", M{"identityToken": "x", "authorizationCode": "y", "nonce": rawNonce}, nil)
}
