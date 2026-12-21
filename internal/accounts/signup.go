package accounts

import (
	"context"
	"errors"
	"net/http"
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
}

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

// startSignup stores what the provider said, for the confirmation page.
func (m *Module) startSignup(w http.ResponseWriter, provider string, p profile, next string) error {
	name, _ := cleanText(p.Name, maxDisplayNameLen, false)
	st := signupState{
		ID: uuid.NewString(), Provider: provider, Subject: p.Subject, Email: p.Email, Name: name,
		Next: next, Expires: m.now().Add(signupCookieTTL).Unix(),
	}
	sealed, err := m.seal("signup", st)
	if err != nil {
		return err
	}
	http.SetCookie(w, m.signupCookie(sealed, int(signupCookieTTL/time.Second)))
	return nil
}

// pendingSignup reads the caller's sign-up cookie.
func (m *Module) pendingSignup(r *http.Request) (signupState, bool) {
	var st signupState
	c, err := r.Cookie(signupCookieName)
	if err != nil || !m.unseal("signup", c.Value, &st) || st.ID == "" {
		return signupState{}, false
	}
	return st, m.now().Unix() < st.Expires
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
	web.WriteJSON(w, http.StatusOK, map[string]string{"provider": st.Provider, "email": st.Email, "name": st.Name})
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
		Email string `json:"email"`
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
		token, userID, err := m.signInByProvider(ctx, r, st.Provider,
			profile{Subject: st.Subject, Email: st.Email, Verified: true, Name: st.Name}, true)
		if errors.Is(err, errIdentityTaken) {
			return conflict("That " + providerName + " account is already linked to another account here.")
		}
		if err != nil {
			return err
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
	if err := m.sender.Send(ctx, mail.SignUpLink(m.d.Cfg, email, providerName, m.linkURL(token), m.linkTTL())); err != nil {
		if errors.Is(err, mail.ErrSuppressed) {
			return invalid("We cannot send email to that address.")
		}
		return err
	}
	web.WriteJSON(w, http.StatusAccepted, map[string]string{"sentTo": email})
	return nil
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
