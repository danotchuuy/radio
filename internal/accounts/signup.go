package accounts

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/mail"
	"github.com/danotchuuy/radio/internal/web"
)

// A first sign-in with Google or Discord does not create the account at once.
// The provider's answer is kept in a signed cookie and the person is shown the
// address the account will use. Keeping it creates the account; choosing
// another address emails a link to it, which finishes the sign-up only in the
// browser holding the cookie, so a link forwarded to or opened by someone
// else cannot attach this provider account to theirs.
//
// From an app the same steps run in the auth sheet (App: the sign-up came
// from a start with app=1) or in the app itself (Native: Sign in with Apple's
// native sheet, which hands the app a sealed ticket instead of a cookie, sent
// back as X-Signup-Ticket). Another address is then confirmed with a code
// typed into the app, never a link, since a link would open outside it.

const (
	signupCookieName = "radio_signup"
	signupCookieTTL  = 30 * time.Minute
	signupPath       = "/api/auth" // sent to /api/auth/signup and /api/auth/email/finish
)

type signupState struct {
	ID       string `json:"i"`
	Provider string `json:"p"`
	Subject  string `json:"s"`
	Email    string `json:"m"` // verified by the provider
	Name     string `json:"n"`
	Next     string `json:"x"`
	Expires  int64  `json:"t"`

	App       bool   `json:"a,omitempty"`
	Challenge string `json:"c,omitempty"` // App: the PKCE challenge the one-time code is bound to
	Native    bool   `json:"v,omitempty"`
	// Apple's refresh token, sealed, kept until the account exists so it can
	// be revoked when the account is deleted.
	Tok       []byte `json:"k,omitempty"`
	TokClient string `json:"kc,omitempty"`
}

const signupTicketHeader = "X-Signup-Ticket"

func (st signupState) fromApp() bool { return st.App || st.Native }

func (m *Module) signupCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     signupCookieName,
		Value:    value,
		Path:     signupPath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   !m.d.Cfg.DevMode,
		SameSite: http.SameSiteLaxMode,
	}
}

// newSignup records what the provider said, for the confirmation step.
func (m *Module) newSignup(provider string, p profile, tok tokenSet) (signupState, error) {
	name, _ := cleanText(p.Name, maxDisplayNameLen, false)
	st := signupState{
		ID: uuid.NewString(), Provider: provider, Subject: p.Subject, Email: p.Email, Name: name,
		Next: "/", Expires: m.now().Add(signupCookieTTL).Unix(),
	}
	if tok.RefreshToken != "" {
		sealed, err := m.sealToken(uuid.Nil, signupTokField(st.ID), tok.RefreshToken)
		if err != nil {
			return st, err
		}
		st.Tok, st.TokClient = sealed, tok.ClientID
	}
	return st, nil
}

func signupTokField(id string) string { return "signup:" + id }

// startSignup stores what the provider said in the sign-up cookie.
func (m *Module) startSignup(w http.ResponseWriter, provider string, p profile, o oauthState, tok tokenSet) error {
	st, err := m.newSignup(provider, p, tok)
	if err != nil {
		return err
	}
	st.Next, st.App, st.Challenge = o.Next, o.App, o.Challenge
	sealed, err := m.seal("signup", st)
	if err != nil {
		return err
	}
	http.SetCookie(w, m.signupCookie(sealed, int(signupCookieTTL/time.Second)))
	return nil
}

// pendingSignup reads the caller's sign-up: the ticket an app sends, or the
// browser's cookie.
func (m *Module) pendingSignup(r *http.Request) (signupState, bool) {
	var st signupState
	if t := r.Header.Get(signupTicketHeader); t != "" {
		if !m.unseal("signup", t, &st) || st.ID == "" || !st.Native {
			return signupState{}, false
		}
		return st, m.now().Unix() < st.Expires
	}
	c, err := r.Cookie(signupCookieName)
	if err != nil || !m.unseal("signup", c.Value, &st) || st.ID == "" || st.Native {
		return signupState{}, false
	}
	return st, m.now().Unix() < st.Expires
}

// signupIssuer finishes a sign-up the way it was started.
func (m *Module) signupIssuer(r *http.Request, st signupState, device string) issuer {
	if st.App {
		return m.appCodeIssuer(st.Challenge)
	}
	return m.sessionIssuer(r, device)
}

// keepSignupTokens stores the provider tokens kept during the sign-up.
func (m *Module) keepSignupTokens(ctx context.Context, st signupState, userID uuid.UUID) {
	if len(st.Tok) == 0 {
		return
	}
	refresh, err := m.openToken(uuid.Nil, signupTokField(st.ID), st.Tok)
	if err != nil {
		m.log.WarnContext(ctx, "accounts: sign-up tokens", "err", err)
		return
	}
	m.keepTokens(ctx, st.Provider, userID, tokenSet{RefreshToken: refresh, ClientID: st.TokClient})
}

// signupDone answers a finished sign-up: a cookie for the website, the app's
// callback URL for the auth sheet, a session token for a native app.
func (m *Module) signupDone(w http.ResponseWriter, ctx context.Context, st signupState, token string, userID uuid.UUID) error {
	m.keepSignupTokens(ctx, st, userID)
	switch {
	case st.Native:
		return m.writeAppSession(w, ctx, token, userID)
	case st.App:
		http.SetCookie(w, m.signupCookie("", -1))
		web.WriteJSON(w, http.StatusOK, map[string]string{"appRedirect": m.appCallbackURL(url.Values{"code": {token}})})
		return nil
	}
	m.setSessionCookie(w, token)
	http.SetCookie(w, m.signupCookie("", -1))
	me, err := m.loadMe(ctx, userID, time.Time{})
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, finishJSON{Me: me, Purpose: purposeSignUp, Next: st.Next})
	return nil
}

var errNoSignup = &web.Error{Status: http.StatusNotFound, Code: "not_found",
	Message: "There is no sign-up in progress in this browser, or it took too long. Start again from the sign-in page."}

// GET /api/auth/signup
func (m *Module) getSignup(w http.ResponseWriter, r *http.Request) error {
	st, ok := m.pendingSignup(r)
	if !ok {
		return errNoSignup
	}
	w.Header().Set("Cache-Control", "no-store")
	out := map[string]any{"provider": st.Provider, "email": st.Email, "name": st.Name}
	if st.fromApp() {
		out["app"] = true // the address is confirmed with a code, not a link
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// POST /api/auth/signup {email}
func (m *Module) finishSignup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	st, ok := m.pendingSignup(r)
	if !ok {
		return errNoSignup
	}
	var in struct {
		Email  string `json:"email"`
		Device string `json:"device"` // native app
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	email, ok := normalizeEmail(in.Email)
	if !ok {
		return invalid("Enter a valid email address.")
	}
	w.Header().Set("Cache-Control", "no-store")
	providerName := providerNames[st.Provider]

	if strings.EqualFold(email, st.Email) {
		// The address the provider verified: create the account now.
		token, userID, err := m.signInByProvider(ctx, st.Provider,
			profile{Subject: st.Subject, Email: st.Email, Verified: true, Name: st.Name}, true,
			m.signupIssuer(r, st, cleanDevice(in.Device)))
		if errors.Is(err, errIdentityTaken) {
			return conflict("That " + providerName + " account is already linked to another account here.")
		}
		if err != nil {
			return err
		}
		return m.signupDone(w, ctx, st, token, userID)
	}

	// Another address: prove it first.
	if _, err := m.q.GetUserByEmail(ctx, email); err == nil {
		return addressTaken(providerName)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	hit, err := m.checkLimits(ctx, r, email)
	if err != nil {
		return err
	}
	if hit != limitNone {
		return errRateLimited
	}
	token, err := m.createLink(ctx, r, purposeSignUp, email, nil, nil, linkPayload{
		Next: st.Next, SignupID: st.ID, Provider: st.Provider, Subject: st.Subject, Name: st.Name,
	})
	if err != nil {
		return err
	}
	msg := mail.SignUpLink(m.d.Cfg, email, providerName, m.linkURL(token), m.linkTTL())
	if st.fromApp() {
		code, err := m.attachCode(ctx, token, email)
		if err != nil {
			return err
		}
		msg = mail.SignUpCode(m.d.Cfg, email, providerName, code, emailCodeTTL)
	}
	if err := m.sender.Send(ctx, msg); err != nil {
		if errors.Is(err, mail.ErrSuppressed) {
			return invalid("We cannot send email to that address.")
		}
		return err
	}
	out := map[string]any{"sentTo": email}
	if st.fromApp() {
		out["code"] = true
	}
	web.WriteJSON(w, http.StatusAccepted, out)
	return nil
}

// POST /api/auth/signup/code {email, code, device?}: an app finishes a
// sign-up at another address with the code emailed to it.
func (m *Module) finishSignupCode(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	st, ok := m.pendingSignup(r)
	if !ok || !st.fromApp() {
		return errNoSignup
	}
	var in struct {
		Email  string `json:"email"`
		Code   string `json:"code"`
		Device string `json:"device"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	email, ok := normalizeEmail(in.Email)
	if !ok {
		return errBadEmailCode
	}
	w.Header().Set("Cache-Control", "no-store")
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	link, err := m.useCode(ctx, q, purposeSignUp, email, in.Code)
	if err != nil {
		return err
	}
	p, err := decodePayload(link.Payload)
	if err != nil {
		return err
	}
	userID, err := m.finishSignupLink(ctx, r, q, link.Email, p)
	if err != nil {
		return err
	}
	token, err := m.signupIssuer(r, st, cleanDevice(in.Device))(ctx, q, userID)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return m.signupDone(w, ctx, st, token, userID)
}

func addressTaken(providerName string) *web.Error {
	return conflict("That email address already has an account. Log in with it, then link " + providerName + " from your account settings.")
}

// finishSignupLink creates the account when its sign-up link is opened in the
// browser that started the sign-up.
func (m *Module) finishSignupLink(ctx context.Context, r *http.Request, q *store.Queries, email string, p linkPayload) (uuid.UUID, error) {
	st, ok := m.pendingSignup(r)
	if !ok || p.SignupID == "" || st.ID != p.SignupID {
		return uuid.Nil, invalid("Open this link in the browser where you started creating your account. If that browser was closed, start again from the sign-in page.")
	}
	providerName := providerNames[p.Provider]
	if _, err := q.GetUserByEmail(ctx, email); err == nil {
		return uuid.Nil, addressTaken(providerName)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, err
	}
	userID, err := q.CreateUser(ctx, store.CreateUserParams{Email: email, DisplayName: p.Name})
	if errors.Is(err, pgx.ErrNoRows) { // created concurrently
		return uuid.Nil, addressTaken(providerName)
	}
	if err != nil {
		return uuid.Nil, err
	}
	if err := q.EnsureIdentity(ctx, store.EnsureIdentityParams{UserID: userID, Provider: "email", ProviderUserID: email}); err != nil {
		return uuid.Nil, err
	}
	err = q.InsertIdentity(ctx, store.InsertIdentityParams{UserID: userID, Provider: p.Provider, ProviderUserID: p.Subject})
	if _, dup := uniqueViolation(err); dup {
		return uuid.Nil, conflict("That " + providerName + " account is already linked to another account here.")
	}
	return userID, err
}
