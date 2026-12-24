package accounts

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// providerEndpoints are a sign-in provider's URLs. Tests point them at
// httptest servers.
type providerEndpoints struct {
	AuthURL  string
	TokenURL string
	UserURL  string   // Discord and Twitch: the current-user endpoint
	APIURL   string   // Twitch: the Helix API base
	Issuers  []string // Google, Apple: accepted iss values of the ID token
	// Apple
	JWKSURL   string
	RevokeURL string
}

var googleEndpoints = providerEndpoints{
	AuthURL:  "https://accounts.google.com/o/oauth2/v2/auth",
	TokenURL: "https://oauth2.googleapis.com/token",
	Issuers:  []string{"https://accounts.google.com", "accounts.google.com"},
}

var discordEndpoints = providerEndpoints{
	AuthURL:  "https://discord.com/oauth2/authorize",
	TokenURL: "https://discord.com/api/oauth2/token",
	UserURL:  "https://discord.com/api/users/@me",
}

var twitchEndpoints = providerEndpoints{
	AuthURL:  "https://id.twitch.tv/oauth2/authorize",
	TokenURL: "https://id.twitch.tv/oauth2/token",
	UserURL:  "https://api.twitch.tv/helix/users",
	APIURL:   "https://api.twitch.tv/helix",
}

var patreonEndpoints = providerEndpoints{
	AuthURL:  "https://www.patreon.com/oauth2/authorize",
	TokenURL: "https://www.patreon.com/api/oauth2/token",
	UserURL:  "https://www.patreon.com/api/oauth2/v2/identity",
	APIURL:   "https://www.patreon.com/api/oauth2/v2",
}

// providerNames are how providers are named to people.
var providerNames = map[string]string{"google": "Google", "discord": "Discord", "twitch": "Twitch", "patreon": "Patreon", "apple": "Apple"}

type oauthProvider struct {
	name         string
	clientID     string
	clientSecret string
	scope        string
	ep           providerEndpoints
}

func (m *Module) provider(name string) (oauthProvider, bool) {
	c := m.d.Cfg
	switch {
	case name == "google" && c.GoogleEnabled():
		return oauthProvider{name, c.GoogleClientID, c.GoogleClientSecret, "openid email profile", m.google}, true
	case name == "discord" && c.DiscordEnabled():
		return oauthProvider{name, c.DiscordClientID, c.DiscordClientSecret, "identify email", m.discord}, true
	case name == "twitch" && c.TwitchEnabled():
		// Linking and signing in need only the user's id; the scopes let the
		// site check the person's channel subscriptions for subscriber access.
		return oauthProvider{name, c.TwitchClientID, c.TwitchClientSecret, twitchScopes, m.twitch}, true
	case name == "patreon" && c.PatreonEnabled():
		return oauthProvider{name, c.PatreonClientID, c.PatreonClientSecret, patreonScopes, m.patreon}, true
	case name == "apple" && c.AppleEnabled():
		// The client secret is a JWT made for each request (appleClientSecret).
		return oauthProvider{name, c.AppleServicesID, "", "name email", m.apple}, true
	}
	return oauthProvider{}, false
}

func (m *Module) redirectURI(provider string) string {
	return m.d.Cfg.PublicBaseURL + "/api/auth/oauth/" + provider + "/callback"
}

const (
	oauthCookie    = "radio_oauth"
	oauthCookieTTL = 10 * time.Minute
	oauthPath      = "/api/auth/oauth"
)

// oauthState is held in a signed HttpOnly cookie between start and callback.
type oauthState struct {
	Provider string     `json:"p"`
	State    string     `json:"s"`
	Verifier string     `json:"v"` // PKCE code verifier
	Nonce    string     `json:"n"`
	Next     string     `json:"x"`
	LinkUser *uuid.UUID `json:"l,omitempty"` // set in link mode: the account to attach to
	Expires  int64      `json:"e"`
	// App: started by a native app, which gets a one-time code bound to
	// Challenge (its PKCE S256 challenge) instead of a cookie.
	App       bool   `json:"a,omitempty"`
	Challenge string `json:"c,omitempty"`
}

// seal signs v for a cookie. The label keeps a value sealed for one cookie
// from being accepted as another.
func (m *Module) seal(label string, v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(b)
	return body + "." + base64.RawURLEncoding.EncodeToString(m.sealMAC(label, body)), nil
}

func (m *Module) sealMAC(label, body string) []byte {
	mac := hmac.New(sha256.New, m.stateKey)
	mac.Write([]byte(label + "\x00" + body))
	return mac.Sum(nil)
}

// unseal checks a value made by seal with the same label and decodes it into v.
func (m *Module) unseal(label, s string, v any) bool {
	body, sig, ok := strings.Cut(s, ".")
	if !ok {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, m.sealMAC(label, body)) {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(body)
	return err == nil && json.Unmarshal(b, v) == nil
}

func (m *Module) sealState(s oauthState) (string, error) { return m.seal("oauth", s) }

func (m *Module) openState(v string) (oauthState, bool) {
	var s oauthState
	if !m.unseal("oauth", v, &s) {
		return s, false
	}
	return s, m.now().Unix() < s.Expires
}

func (m *Module) stateCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     oauthCookie,
		Value:    value,
		Path:     oauthPath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   !m.d.Cfg.DevMode,
		SameSite: http.SameSiteLaxMode, // must survive the redirect back from the provider
	}
}

func authError(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, "/auth/error?code="+url.QueryEscape(code), http.StatusFound)
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (m *Module) oauthStart(w http.ResponseWriter, r *http.Request) {
	prov, ok := m.provider(r.PathValue("provider"))
	if !ok {
		web.WriteError(w, web.ErrNotFound)
		return
	}
	q := r.URL.Query()
	st := oauthState{Provider: prov.name, Next: "/", Expires: m.now().Add(oauthCookieTTL).Unix()}
	if n := q.Get("next"); validNext(n) {
		st.Next = n
	}
	if prov.name == "patreon" && q.Get("link") != "1" {
		// Patreon is linked for patron access, never used to sign in.
		web.WriteError(w, web.ErrNotFound)
		return
	}
	if q.Get("app") == "1" {
		if !m.d.Cfg.AppAuthEnabled() {
			web.WriteError(w, web.ErrNotFound)
			return
		}
		if q.Get("link") == "1" {
			web.WriteError(w, invalid("An app links sign-in services from the website's account settings."))
			return
		}
		if method := q.Get("code_challenge_method"); method != "" && method != "S256" {
			web.WriteError(w, invalid("code_challenge_method must be S256."))
			return
		}
		if !validChallenge(q.Get("code_challenge")) {
			web.WriteError(w, invalid("code_challenge must be an S256 PKCE challenge."))
			return
		}
		st.App, st.Challenge, st.Next = true, q.Get("code_challenge"), "/"
	}
	if q.Get("link") == "1" {
		id := web.IdentityFrom(r.Context())
		if !id.SignedIn() {
			authError(w, r, "unauthenticated")
			return
		}
		st.LinkUser = &id.UserID
	}
	var err error
	if st.State, err = newToken(); err == nil {
		if st.Verifier, err = newToken(); err == nil {
			st.Nonce, err = newToken()
		}
	}
	var sealed string
	if err == nil {
		sealed, err = m.sealState(st)
	}
	if err != nil {
		m.log.ErrorContext(r.Context(), "accounts: oauth start", "err", err)
		web.WriteError(w, err)
		return
	}
	http.SetCookie(w, m.stateCookie(sealed, int(oauthCookieTTL/time.Second)))

	v := url.Values{
		"response_type":         {"code"},
		"client_id":             {prov.clientID},
		"redirect_uri":          {m.redirectURI(prov.name)},
		"scope":                 {prov.scope},
		"state":                 {st.State},
		"code_challenge":        {pkceChallenge(st.Verifier)},
		"code_challenge_method": {"S256"},
	}
	switch prov.name {
	case "google":
		v.Set("nonce", st.Nonce)
	case "apple":
		// Apple posts the answer back when names or email are asked for. It
		// does not take PKCE: the client secret and state protect the code.
		v.Set("nonce", st.Nonce)
		v.Set("response_mode", "form_post")
		v.Del("code_challenge")
		v.Del("code_challenge_method")
	}
	if prov.scope == "" {
		v.Del("scope")
	}
	sep := "?"
	if strings.Contains(prov.ep.AuthURL, "?") {
		sep = "&"
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, prov.ep.AuthURL+sep+v.Encode(), http.StatusFound)
}

// profile is what a provider told us about the person.
type profile struct {
	Subject  string
	Email    string
	Verified bool
	Name     string
}

func (m *Module) oauthCallback(w http.ResponseWriter, r *http.Request) {
	prov, ok := m.provider(r.PathValue("provider"))
	if !ok {
		web.WriteError(w, web.ErrNotFound)
		return
	}
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		// Apple's form_post: moved to a GET, where SameSite=Lax cookies come along.
		if prov.name != "apple" {
			web.WriteError(w, web.ErrNotFound)
			return
		}
		m.appleFormPost(w, r)
		return
	}
	q := r.URL.Query()
	if prov.name == "apple" {
		q = m.takeAppleAnswer(w, r)
	}
	c, err := r.Cookie(oauthCookie)
	http.SetCookie(w, m.stateCookie("", -1)) // one attempt per cookie
	if err != nil {
		authError(w, r, "invalid_state")
		return
	}
	st, ok := m.openState(c.Value)
	fail := func(code string) {
		if ok && st.App {
			m.appError(w, r, code)
			return
		}
		authError(w, r, code)
	}
	if !ok || st.Provider != prov.name || st.State == "" ||
		subtle.ConstantTimeCompare([]byte(st.State), []byte(q.Get("state"))) != 1 {
		fail("invalid_state")
		return
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		fail("provider_denied")
		return
	}
	var p profile
	var tok tokenSet
	if prov.name == "apple" {
		p, tok, err = m.appleWebProfile(ctx, q.Get("code"), st.Nonce, q.Get("user"))
	} else {
		p, tok, err = m.fetchProfile(ctx, prov, q.Get("code"), st)
	}
	if err != nil {
		m.log.WarnContext(ctx, "accounts: provider sign-in failed", "provider", prov.name, "err", err)
		fail("provider_error")
		return
	}
	if p.Subject == "" {
		fail("provider_error")
		return
	}

	if st.LinkUser != nil {
		id := web.IdentityFrom(ctx)
		if !id.SignedIn() || id.UserID != *st.LinkUser {
			authError(w, r, "unauthenticated")
			return
		}
		switch err := m.linkProvider(ctx, id.UserID, prov.name, p.Subject); {
		case errors.Is(err, errIdentityTaken):
			authError(w, r, "conflict")
		case err != nil:
			m.log.ErrorContext(ctx, "accounts: link provider", "err", err)
			authError(w, r, "server_error")
		default:
			m.keepTokens(ctx, prov.name, id.UserID, tok)
			http.Redirect(w, r, st.Next, http.StatusFound)
		}
		return
	}
	if prov.name == "patreon" {
		fail("not_linked")
		return
	}

	iss := m.sessionIssuer(r, "")
	if st.App {
		iss = m.appCodeIssuer(st.Challenge)
	}
	var token string
	var userID uuid.UUID
	if prov.name == "twitch" {
		// Twitch only signs in to accounts it was linked to; it never creates
		// or matches one by address.
		token, userID, err = m.signInByIdentity(ctx, prov.name, p.Subject, iss)
	} else {
		email, okEmail := normalizeEmail(p.Email)
		if !p.Verified || !okEmail {
			fail("email_unverified")
			return
		}
		p.Email = email
		token, userID, err = m.signInByProvider(ctx, prov.name, p, false, iss)
	}
	if err == nil {
		m.keepTokens(ctx, prov.name, userID, tok)
	}
	switch {
	case errors.Is(err, errNewAccount):
		// Nothing is created yet: the person first confirms or changes the address.
		if err := m.startSignup(w, prov.name, p, st, tok); err != nil {
			m.log.ErrorContext(ctx, "accounts: start sign-up", "err", err)
			fail("server_error")
			return
		}
		http.Redirect(w, r, "/auth/welcome", http.StatusFound)
	case errors.Is(err, errNotLinked):
		fail("not_linked")
	case errors.Is(err, errIdentityTaken):
		fail("conflict")
	case err != nil:
		m.log.ErrorContext(ctx, "accounts: provider sign-in", "err", err)
		fail("server_error")
	case st.App:
		http.Redirect(w, r, m.appCallbackURL(url.Values{"code": {token}}), http.StatusFound)
	default:
		m.setSessionCookie(w, token)
		http.Redirect(w, r, st.Next, http.StatusFound)
	}
}

var (
	errIdentityTaken = errors.New("accounts: sign-in identity belongs to another account")
	errNewAccount    = errors.New("accounts: no account yet for this provider identity")
	errNotLinked     = errors.New("accounts: provider identity is not linked to an account")
)

// keepTokens stores Twitch, Patreon or Apple tokens after a link or sign-in.
// A failure only costs subscriber or patron access (or, for Apple, revoking
// at deletion), so it is logged and the sign-in goes on.
func (m *Module) keepTokens(ctx context.Context, provider string, userID uuid.UUID, tok tokenSet) {
	var err error
	switch provider {
	case "twitch":
		err = m.saveTwitchTokens(ctx, userID, tok)
	case "patreon":
		err = m.savePatreonTokens(ctx, userID, tok)
	case "apple":
		err = m.saveAppleTokens(ctx, userID, tok)
	}
	if err != nil {
		m.log.ErrorContext(ctx, "accounts: save provider tokens", "provider", provider, "err", err)
	}
}

// signInByIdentity signs in to the account a provider identity is linked to.
func (m *Module) signInByIdentity(ctx context.Context, provider, subject string, iss issuer) (string, uuid.UUID, error) {
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return "", uuid.Nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	userID, err := q.GetIdentityUser(ctx, store.GetIdentityUserParams{Provider: provider, ProviderUserID: subject})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", uuid.Nil, errNotLinked
	}
	if err != nil {
		return "", uuid.Nil, err
	}
	token, err := iss(ctx, q, userID)
	if err != nil {
		return "", uuid.Nil, err
	}
	return token, userID, tx.Commit(ctx)
}

// linkProvider attaches a provider identity to the signed-in account.
func (m *Module) linkProvider(ctx context.Context, userID uuid.UUID, provider, subject string) error {
	owner, err := m.q.GetIdentityUser(ctx, store.GetIdentityUserParams{Provider: provider, ProviderUserID: subject})
	switch {
	case err == nil && owner == userID:
		return nil
	case err == nil:
		return errIdentityTaken
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	err = m.q.InsertIdentity(ctx, store.InsertIdentityParams{UserID: userID, Provider: provider, ProviderUserID: subject})
	if _, dup := uniqueViolation(err); dup {
		// Either someone else took it just now, or this account already has a
		// different identity from the same provider.
		return errIdentityTaken
	}
	return err
}

// signInByProvider resolves a verified provider profile to an account: by
// (provider, subject) first, then by the verified address. With no such
// account it returns errNewAccount, unless create is set, when it makes one.
// It returns what iss made: a session's secret or an app's one-time code.
func (m *Module) signInByProvider(ctx context.Context, provider string, p profile, create bool, iss issuer) (string, uuid.UUID, error) {
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return "", uuid.Nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)

	userID, err := q.GetIdentityUser(ctx, store.GetIdentityUserParams{Provider: provider, ProviderUserID: p.Subject})
	if errors.Is(err, pgx.ErrNoRows) {
		u, uerr := q.GetUserByEmail(ctx, p.Email)
		switch {
		case uerr == nil:
			userID = u.ID
		case errors.Is(uerr, pgx.ErrNoRows) && !create:
			return "", uuid.Nil, errNewAccount
		case errors.Is(uerr, pgx.ErrNoRows):
			name, _ := cleanText(p.Name, maxDisplayNameLen, false)
			userID, uerr = q.CreateUser(ctx, store.CreateUserParams{Email: p.Email, DisplayName: name})
			if errors.Is(uerr, pgx.ErrNoRows) { // created concurrently
				if u, uerr = q.GetUserByEmail(ctx, p.Email); uerr == nil {
					userID = u.ID
				}
			} else if uerr == nil {
				// The provider verified the address, so a new account can
				// use email links for it too.
				uerr = q.EnsureIdentity(ctx, store.EnsureIdentityParams{UserID: userID, Provider: "email", ProviderUserID: p.Email})
			}
			if uerr != nil {
				return "", uuid.Nil, uerr
			}
		default:
			return "", uuid.Nil, uerr
		}
		err = q.InsertIdentity(ctx, store.InsertIdentityParams{UserID: userID, Provider: provider, ProviderUserID: p.Subject})
		if _, dup := uniqueViolation(err); dup {
			// The account with this address is already linked to a different
			// identity at this provider.
			return "", uuid.Nil, errIdentityTaken
		}
	}
	if err != nil {
		return "", uuid.Nil, err
	}
	token, err := iss(ctx, q, userID)
	if err != nil {
		return "", uuid.Nil, err
	}
	return token, userID, tx.Commit(ctx)
}

// fetchProfile exchanges the code (with the PKCE verifier) and reads the
// person's identity from the provider. For Twitch it also returns the tokens.
func (m *Module) fetchProfile(ctx context.Context, prov oauthProvider, code string, st oauthState) (profile, tokenSet, error) {
	var none tokenSet
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {m.redirectURI(prov.name)},
		"client_id":     {prov.clientID},
		"client_secret": {prov.clientSecret},
		"code_verifier": {st.Verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, prov.ep.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return profile{}, none, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var tok struct {
		AccessToken  string          `json:"access_token"`
		IDToken      string          `json:"id_token"`
		RefreshToken string          `json:"refresh_token"`
		ExpiresIn    int             `json:"expires_in"`
		Scope        json.RawMessage `json:"scope"` // Twitch: a list; others: a string
	}
	if err := m.doJSON(req, &tok); err != nil {
		return profile{}, none, fmt.Errorf("token exchange: %w", err)
	}
	if prov.name == "google" {
		p, err := m.googleProfile(tok.IDToken, prov, st.Nonce)
		return p, none, err
	}
	if tok.AccessToken == "" {
		return profile{}, none, errors.New("token exchange: no access token")
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, prov.ep.UserURL, nil)
	if err != nil {
		return profile{}, none, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Accept", "application/json")
	if prov.name == "twitch" {
		// Twitch's API wants the app's client id with every user token.
		req.Header.Set("Client-Id", prov.clientID)
		var tw struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		if err := m.doJSON(req, &tw); err != nil {
			return profile{}, none, fmt.Errorf("user lookup: %w", err)
		}
		if len(tw.Data) != 1 {
			return profile{}, none, errors.New("user lookup: no user")
		}
		set := tokenSet{AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, ExpiresIn: tok.ExpiresIn, Scope: parseScope(tok.Scope)}
		// No email: Twitch is never matched to an account by address.
		return profile{Subject: tw.Data[0].ID, Name: tw.Data[0].DisplayName}, set, nil
	}
	if prov.name == "patreon" {
		req.Header.Set("User-Agent", userAgent)
		var pu struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := m.doJSON(req, &pu); err != nil {
			return profile{}, none, fmt.Errorf("user lookup: %w", err)
		}
		if pu.Data.ID == "" {
			return profile{}, none, errors.New("user lookup: no user")
		}
		set := tokenSet{AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, ExpiresIn: tok.ExpiresIn, Scope: parseScope(tok.Scope)}
		return profile{Subject: pu.Data.ID}, set, nil
	}
	var u struct {
		ID         string `json:"id"`
		Email      string `json:"email"`
		Verified   bool   `json:"verified"`
		GlobalName string `json:"global_name"`
		Username   string `json:"username"`
	}
	if err := m.doJSON(req, &u); err != nil {
		return profile{}, none, fmt.Errorf("user lookup: %w", err)
	}
	name := u.GlobalName
	if name == "" {
		name = u.Username
	}
	return profile{Subject: u.ID, Email: u.Email, Verified: u.Verified, Name: name}, none, nil
}

func (m *Module) doJSON(req *http.Request, out any) error {
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}

// googleProfile reads the ID token returned by Google's token endpoint.
//
// The token's signature is not checked: it was received directly from the
// token endpoint over TLS in exchange for our client secret and PKCE verifier,
// which OpenID Connect Core 3.1.3.7 (6) accepts in place of signature
// validation for the code flow. The claims are checked: iss is Google, aud is
// our client id, exp is in the future, and nonce is the one this browser was
// given at start. An ID token from anywhere else must never be passed here.
func (m *Module) googleProfile(idToken string, prov oauthProvider, nonce string) (profile, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return profile{}, errors.New("id token: not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return profile{}, errors.New("id token: bad encoding")
	}
	var c struct {
		Iss           string          `json:"iss"`
		Aud           json.RawMessage `json:"aud"`
		Exp           int64           `json:"exp"`
		Nonce         string          `json:"nonce"`
		Sub           string          `json:"sub"`
		Email         string          `json:"email"`
		EmailVerified json.RawMessage `json:"email_verified"`
		Name          string          `json:"name"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return profile{}, errors.New("id token: bad claims")
	}
	issOK := false
	for _, iss := range prov.ep.Issuers {
		issOK = issOK || c.Iss == iss
	}
	if !issOK {
		return profile{}, errors.New("id token: wrong issuer")
	}
	// aud is a string, or an array that must then be exactly our client id.
	var aud string
	if json.Unmarshal(c.Aud, &aud) != nil {
		var list []string
		if json.Unmarshal(c.Aud, &list) == nil && len(list) == 1 {
			aud = list[0]
		}
	}
	if aud == "" || aud != prov.clientID {
		return profile{}, errors.New("id token: wrong audience")
	}
	if c.Exp <= m.now().Unix() {
		return profile{}, errors.New("id token: expired")
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(nonce)) != 1 {
		return profile{}, errors.New("id token: wrong nonce")
	}
	v := strings.Trim(string(c.EmailVerified), `"`) // boolean, or the string "true"
	return profile{Subject: c.Sub, Email: c.Email, Verified: v == "true", Name: c.Name}, nil
}
