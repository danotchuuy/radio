package accounts

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// Sign in with Apple.
//
// On the website (and in an app's auth sheet) it is an OAuth provider like
// Google, with two differences: Apple posts the answer back (form_post), and
// the client secret is an ES256 JWT signed with the team's Sign in with Apple
// key. In the apps it can also be done natively: the app sends the identity
// token and authorization code Apple gave it to POST /api/auth/apple/native.
//
// Apple's identity tokens are always checked against Apple's published keys.
// The refresh token is kept, sealed, so it can be revoked when the account is
// deleted or Apple is unlinked, as Apple requires.

var appleEndpoints = providerEndpoints{
	AuthURL:   "https://appleid.apple.com/auth/authorize",
	TokenURL:  "https://appleid.apple.com/auth/token",
	JWKSURL:   "https://appleid.apple.com/auth/keys",
	RevokeURL: "https://appleid.apple.com/auth/revoke",
	Issuers:   []string{"https://appleid.apple.com"},
}

const (
	appleAnswerCookie = "radio_oauth_apple"
	appleAnswerTTL    = 2 * time.Minute
	// A client secret may last up to six months; one is made for each call,
	// so it never needs renewing.
	appleSecretTTL = 10 * time.Minute
)

// appleClientSecret makes the client secret for clientID (the Services ID on
// the website, a bundle ID for native codes).
func (m *Module) appleClientSecret(clientID string) (string, error) {
	c := m.d.Cfg
	block, _ := pem.Decode([]byte(c.ApplePrivateKey))
	if block == nil {
		return "", errors.New("apple: APPLE_PRIVATE_KEY is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("apple: private key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve.Params().BitSize != 256 {
		return "", errors.New("apple: APPLE_PRIVATE_KEY must be a P-256 key (.p8)")
	}
	now := m.now()
	header, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": c.AppleKeyID})
	claims, _ := json.Marshal(map[string]any{
		"iss": c.AppleTeamID, "iat": now.Unix(), "exp": now.Add(appleSecretTTL).Unix(),
		"aud": "https://appleid.apple.com", "sub": clientID,
	})
	signing := b64(header) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	// JWS wants r and s as fixed 32-byte big-endian halves, not DER.
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + b64(sig), nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// appleExchange trades an authorization code for Apple's tokens.
// redirectURI is empty for codes from the native sheet.
func (m *Module) appleExchange(ctx context.Context, clientID, code, redirectURI string) (string, tokenSet, error) {
	secret, err := m.appleClientSecret(clientID)
	if err != nil {
		return "", tokenSet{}, err
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID}, "client_secret": {secret}}
	if redirectURI != "" {
		form.Set("redirect_uri", redirectURI)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.apple.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", tokenSet{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := m.doJSON(req, &tok); err != nil {
		return "", tokenSet{}, fmt.Errorf("apple token exchange: %w", err)
	}
	return tok.IDToken, tokenSet{AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, ExpiresIn: tok.ExpiresIn, ClientID: clientID}, nil
}

// appleClaims are the identity token claims used here.
type appleClaims struct {
	Sub      string
	Aud      string
	Email    string
	Verified bool
	Nonce    string
}

// verifyAppleIDToken checks an identity token's signature against Apple's
// keys, then its issuer, audience (one of audiences) and expiry.
func (m *Module) verifyAppleIDToken(ctx context.Context, idToken string, audiences []string) (appleClaims, error) {
	var none appleClaims
	parts := strings.Split(idToken, ".")
	if len(idToken) > 8192 || len(parts) != 3 {
		return none, errors.New("apple id token: not a JWT")
	}
	hb, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	pb, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	sig, err3 := base64.RawURLEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return none, errors.New("apple id token: bad encoding")
	}
	var h struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if json.Unmarshal(hb, &h) != nil || h.Alg != "RS256" || h.Kid == "" {
		return none, errors.New("apple id token: unexpected algorithm")
	}
	key, err := m.appleKeys.get(ctx, m, h.Kid)
	if err != nil {
		return none, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return none, errors.New("apple id token: bad signature")
	}
	var c struct {
		Iss           string          `json:"iss"`
		Aud           json.RawMessage `json:"aud"`
		Exp           int64           `json:"exp"`
		Sub           string          `json:"sub"`
		Email         string          `json:"email"`
		EmailVerified json.RawMessage `json:"email_verified"`
		Nonce         string          `json:"nonce"`
	}
	if err := json.Unmarshal(pb, &c); err != nil {
		return none, errors.New("apple id token: bad claims")
	}
	issOK := false
	for _, iss := range m.apple.Issuers {
		issOK = issOK || c.Iss == iss
	}
	if !issOK {
		return none, errors.New("apple id token: wrong issuer")
	}
	var aud string
	if json.Unmarshal(c.Aud, &aud) != nil {
		var list []string
		if json.Unmarshal(c.Aud, &list) == nil && len(list) == 1 {
			aud = list[0]
		}
	}
	audOK := false
	for _, a := range audiences {
		audOK = audOK || (aud != "" && aud == a)
	}
	if !audOK {
		return none, errors.New("apple id token: wrong audience")
	}
	if c.Exp <= m.now().Unix() {
		return none, errors.New("apple id token: expired")
	}
	if c.Sub == "" {
		return none, errors.New("apple id token: no subject")
	}
	// A boolean, or the string "true". Private relay addresses are verified too.
	v := strings.Trim(string(c.EmailVerified), `"`)
	return appleClaims{Sub: c.Sub, Aud: aud, Email: c.Email, Verified: v == "true", Nonce: c.Nonce}, nil
}

// appleKeySet caches Apple's signing keys. An unknown key id fetches them
// again, at most once a minute.
type appleKeySet struct {
	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

func (s *appleKeySet) get(ctx context.Context, m *Module, kid string) (*rsa.PublicKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := m.now()
	if k, ok := s.keys[kid]; ok && now.Sub(s.fetched) < 24*time.Hour {
		return k, nil
	}
	if !s.fetched.IsZero() && now.Sub(s.fetched) < time.Minute {
		if k, ok := s.keys[kid]; ok {
			return k, nil
		}
		return nil, errors.New("apple id token: unknown key")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.apple.JWKSURL, nil)
	if err != nil {
		return nil, err
	}
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := m.doJSON(req, &set); err != nil {
		if k, ok := s.keys[kid]; ok { // Apple unreachable: a key it signed with is still good
			return k, nil
		}
		return nil, fmt.Errorf("apple keys: %w", err)
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if k.Kty != "RSA" || err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	s.keys, s.fetched = keys, now
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, errors.New("apple id token: unknown key")
}

// appleName joins the name parts Apple sends only on the first authorization.
func appleName(given, family string) string {
	return strings.TrimSpace(strings.TrimSpace(given) + " " + strings.TrimSpace(family))
}

// appleWebProfile finishes the website flow: the code is exchanged, and the
// identity token from Apple's token endpoint is verified like any other.
// userJSON is the `user` field Apple posts on the first authorization only.
func (m *Module) appleWebProfile(ctx context.Context, code, nonce, userJSON string) (profile, tokenSet, error) {
	c := m.d.Cfg
	idToken, tok, err := m.appleExchange(ctx, c.AppleServicesID, code, m.redirectURI("apple"))
	if err != nil {
		return profile{}, tokenSet{}, err
	}
	claims, err := m.verifyAppleIDToken(ctx, idToken, []string{c.AppleServicesID})
	if err != nil {
		return profile{}, tokenSet{}, err
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(nonce)) != 1 {
		return profile{}, tokenSet{}, errors.New("apple id token: wrong nonce")
	}
	var u struct {
		Name struct {
			FirstName string `json:"firstName"`
			LastName  string `json:"lastName"`
		} `json:"name"`
	}
	if userJSON != "" {
		_ = json.Unmarshal([]byte(userJSON), &u) // only a display name; ignore a bad one
	}
	return profile{Subject: claims.Sub, Email: claims.Email, Verified: claims.Verified,
		Name: appleName(u.Name.FirstName, u.Name.LastName)}, tok, nil
}

// appleFormPost receives Apple's POST to the callback. The session and state
// cookies are SameSite=Lax, so a browser leaves them off a cross-site POST;
// the answer is kept in a short-lived signed cookie and the browser is sent
// to the same callback as a GET, a top-level navigation that carries them.
func (m *Module) appleFormPost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		authError(w, r, "invalid_state")
		return
	}
	f := r.PostForm
	answer := appleAnswer{Code: f.Get("code"), State: f.Get("state"), User: f.Get("user"), Error: f.Get("error"),
		Expires: m.now().Add(appleAnswerTTL).Unix()}
	sealed, err := m.seal("apple-answer", answer)
	if err != nil {
		authError(w, r, "server_error")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: appleAnswerCookie, Value: sealed, Path: oauthPath, MaxAge: int(appleAnswerTTL / time.Second),
		HttpOnly: true, Secure: !m.d.Cfg.DevMode, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
}

// takeAppleAnswer reads (and clears) what appleFormPost kept.
func (m *Module) takeAppleAnswer(w http.ResponseWriter, r *http.Request) url.Values {
	v := url.Values{}
	c, err := r.Cookie(appleAnswerCookie)
	if err != nil {
		return v
	}
	http.SetCookie(w, &http.Cookie{Name: appleAnswerCookie, Value: "", Path: oauthPath, MaxAge: -1,
		HttpOnly: true, Secure: !m.d.Cfg.DevMode, SameSite: http.SameSiteLaxMode})
	var a appleAnswer
	if !m.unseal("apple-answer", c.Value, &a) || m.now().Unix() >= a.Expires {
		return v
	}
	for k, s := range map[string]string{"code": a.Code, "state": a.State, "user": a.User, "error": a.Error} {
		if s != "" {
			v.Set(k, s)
		}
	}
	return v
}

// appleAnswer is what Apple posted, kept between the POST and the GET.
type appleAnswer struct {
	Code    string `json:"c"`
	State   string `json:"s"`
	User    string `json:"u,omitempty"`
	Error   string `json:"e,omitempty"`
	Expires int64  `json:"x"`
}

var errAppleRejected = web.Err(http.StatusUnauthorized, "unauthenticated", "Apple did not confirm this sign-in. Try again.")

// POST /api/auth/apple/native {identityToken, authorizationCode, nonce, fullName?, device?}
//
// nonce is the raw value whose sha256 (hex) the app put in Apple's request.
func (m *Module) appleNative(w http.ResponseWriter, r *http.Request) error {
	c := m.d.Cfg
	if !c.AppleNativeEnabled() {
		return web.ErrNotFound
	}
	ctx := r.Context()
	var in struct {
		IdentityToken     string `json:"identityToken"`
		AuthorizationCode string `json:"authorizationCode"`
		Nonce             string `json:"nonce"`
		FullName          *struct {
			GivenName  string `json:"givenName"`
			FamilyName string `json:"familyName"`
		} `json:"fullName"`
		Device string `json:"device"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Nonce) < 16 || len(in.Nonce) > 256 || in.IdentityToken == "" || in.AuthorizationCode == "" || len(in.AuthorizationCode) > 1024 {
		return invalid("identityToken, authorizationCode and nonce are required.")
	}
	w.Header().Set("Cache-Control", "no-store")
	claims, err := m.verifyAppleIDToken(ctx, in.IdentityToken, c.AppleBundleIDs)
	if err != nil {
		m.log.WarnContext(ctx, "accounts: apple native sign-in", "err", err)
		return errAppleRejected
	}
	sum := sha256.Sum256([]byte(in.Nonce))
	if subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(hex.EncodeToString(sum[:]))) != 1 {
		return errAppleRejected
	}
	email, okEmail := normalizeEmail(claims.Email)
	if !claims.Verified || !okEmail {
		return web.Err(http.StatusUnprocessableEntity, "email_unverified",
			"Your Apple ID's email address is not verified, so it cannot be used here.")
	}
	// The code was issued to the app (its bundle ID is the audience).
	_, tok, err := m.appleExchange(ctx, claims.Aud, in.AuthorizationCode, "")
	if err != nil {
		m.log.WarnContext(ctx, "accounts: apple native code", "err", err)
		return web.Err(http.StatusBadGateway, "provider_error", "Apple could not be reached. Try again in a moment.")
	}
	p := profile{Subject: claims.Sub, Email: email, Verified: true}
	if in.FullName != nil {
		p.Name = appleName(in.FullName.GivenName, in.FullName.FamilyName)
	}
	token, userID, err := m.signInByProvider(ctx, "apple", p, false, m.sessionIssuer(r, cleanDevice(in.Device)))
	switch {
	case errors.Is(err, errNewAccount):
		st, err := m.newSignup("apple", p, tok)
		if err != nil {
			return err
		}
		st.Native = true
		ticket, err := m.seal("signup", st)
		if err != nil {
			return err
		}
		web.WriteJSON(w, http.StatusAccepted, map[string]any{"signup": map[string]string{
			"provider": "apple", "email": st.Email, "name": st.Name, "ticket": ticket,
		}})
		return nil
	case errors.Is(err, errIdentityTaken):
		return conflict("That Apple ID is already linked to another account here, or your account already has a different Apple ID linked.")
	case err != nil:
		return err
	}
	m.keepTokens(ctx, "apple", userID, tok)
	return m.writeAppSession(w, ctx, token, userID)
}

// saveAppleTokens keeps Apple's refresh token for revocation.
func (m *Module) saveAppleTokens(ctx context.Context, userID uuid.UUID, tok tokenSet) error {
	if tok.RefreshToken == "" {
		return nil
	}
	access, err := m.sealToken(userID, sealField("apple", "access"), tok.AccessToken)
	if err != nil {
		return err
	}
	refresh, err := m.sealToken(userID, sealField("apple", "refresh"), tok.RefreshToken)
	if err != nil {
		return err
	}
	return m.q.UpsertAppleTokens(ctx, store.UpsertAppleTokensParams{
		UserID: userID, AccessToken: access, RefreshToken: refresh,
		ExpiresAt: m.now().Add(time.Duration(tok.ExpiresIn) * time.Second), ClientID: tok.ClientID,
	})
}

// AppleRevokeArgs revokes a deleted account's (or unlinked) Apple tokens.
// The refresh token stays sealed in the job.
type AppleRevokeArgs struct {
	UserID   uuid.UUID `json:"userId"`
	ClientID string    `json:"clientId"`
	Sealed   []byte    `json:"sealed"`
}

func (AppleRevokeArgs) Kind() string { return "accounts_apple_revoke" }

type appleRevokeWorker struct {
	river.WorkerDefaults[AppleRevokeArgs]
	m *Module
}

func (w *appleRevokeWorker) Work(ctx context.Context, job *river.Job[AppleRevokeArgs]) error {
	if !w.m.d.Cfg.SiteActive {
		return nil
	}
	return w.m.appleRevoke(ctx, job.Args)
}

// forgetApple drops the account's Apple tokens and arranges their
// revocation: a job in tx, or (with no job queue) a revocation for the
// caller to make after committing.
func (m *Module) forgetApple(ctx context.Context, tx pgx.Tx, q *store.Queries, userID uuid.UUID) (*AppleRevokeArgs, error) {
	row, err := q.GetProviderTokens(ctx, store.GetProviderTokensParams{UserID: userID, Provider: "apple"})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := q.DeleteProviderTokens(ctx, store.DeleteProviderTokensParams{UserID: userID, Provider: "apple"}); err != nil {
		return nil, err
	}
	args := AppleRevokeArgs{UserID: userID, ClientID: row.ClientID, Sealed: row.RefreshToken}
	if m.d.River != nil {
		_, err := m.d.River.InsertTx(ctx, tx, args, &river.InsertOpts{MaxAttempts: 10})
		return nil, err
	}
	return &args, nil
}

// revokeNow makes a revocation forgetApple handed back; failures are logged.
func (m *Module) revokeNow(ctx context.Context, a *AppleRevokeArgs) {
	if a == nil {
		return
	}
	if err := m.appleRevoke(ctx, *a); err != nil {
		m.log.ErrorContext(ctx, "accounts: revoke apple tokens", "err", err)
	}
}

func (m *Module) appleRevoke(ctx context.Context, a AppleRevokeArgs) error {
	token, err := m.openToken(a.UserID, sealField("apple", "refresh"), a.Sealed)
	if err != nil || token == "" || a.ClientID == "" {
		m.log.WarnContext(ctx, "accounts: apple token cannot be revoked (sealed with another key?)")
		return nil // retrying cannot help
	}
	secret, err := m.appleClientSecret(a.ClientID)
	if err != nil {
		return err
	}
	form := url.Values{"client_id": {a.ClientID}, "client_secret": {secret}, "token": {token}, "token_type_hint": {"refresh_token"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.apple.RevokeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("apple revoke: status %d", resp.StatusCode)
	}
	return nil
}
