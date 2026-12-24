package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/mail"
	"github.com/danotchuuy/radio/internal/web"
)

const (
	purposeSignIn    = "sign_in"
	purposeConfirm   = "confirm"
	purposeChangeOld = "email_change_old"
	purposeChangeNew = "email_change_new"
	purposeSignUp    = "sign_up"
)

// linkPayload is what a sign_in_links row carries besides its columns.
type linkPayload struct {
	Next string `json:"next,omitempty"`
	// Relink: the link was asked for by the signed-in owner of an account
	// whose email sign-in is off; using it turns email sign-in back on.
	Relink bool `json:"relink,omitempty"`
	// Email change: both links of one change share ChangeID.
	ChangeID string `json:"changeId,omitempty"`
	NewEmail string `json:"newEmail,omitempty"`
	OldEmail string `json:"oldEmail,omitempty"`
	// Sign-up with a provider at an address the person typed: the identity to
	// link, and the sign-up it belongs to (its cookie must come with the link).
	SignupID string `json:"signupId,omitempty"`
	Provider string `json:"provider,omitempty"`
	Subject  string `json:"subject,omitempty"`
	Name     string `json:"name,omitempty"`
}

var errLinkUsed = invalid("This link has expired or was already used. Ask for a new one.")

// validNext reports whether s is a path on this site: it must start with one
// slash and cannot name another host in any spelling a browser would follow.
func validNext(s string) bool {
	if s == "" || len(s) > 1024 || s[0] != '/' || strings.HasPrefix(s, "//") {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return false
		}
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "" && u.Host == "" && u.User == nil && strings.HasPrefix(u.Path, "/")
}

func (m *Module) linkURL(token string) string {
	return m.d.Cfg.PublicBaseURL + "/auth/link?token=" + url.QueryEscape(token)
}

type limitHit int

const (
	limitNone limitHit = iota
	limitAddress
	limitIP
)

// checkLimits counts recent links for the caller's IP and for the address.
func (m *Module) checkLimits(ctx context.Context, r *http.Request, email string) (limitHit, error) {
	since := m.now().Add(-m.limits.window)
	n, err := m.q.CountLinksByIP(ctx, store.CountLinksByIPParams{IpHash: m.ipHash(r), CreatedAt: since})
	if err != nil {
		return limitNone, err
	}
	if n >= m.limits.perIP {
		return limitIP, nil
	}
	n, err = m.q.CountLinksByEmail(ctx, store.CountLinksByEmailParams{Email: email, CreatedAt: since})
	if err != nil {
		return limitNone, err
	}
	if n >= m.limits.perAddress {
		return limitAddress, nil
	}
	return limitNone, nil
}

// createLink stores a one-time link and returns its token (never stored).
func (m *Module) createLink(ctx context.Context, r *http.Request, purpose, email string, userID, sessionID *uuid.UUID, p linkPayload) (string, error) {
	token, err := newToken()
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	err = m.q.CreateLink(ctx, store.CreateLinkParams{
		Purpose:   purpose,
		Email:     email,
		UserID:    userID,
		SessionID: sessionID,
		Payload:   payload,
		TokenHash: hashToken(token),
		IpHash:    m.ipHash(r),
		ExpiresAt: m.now().Add(m.linkTTL()),
	})
	return token, err
}

// emailDisabled: the account exists, has other sign-in methods, and its
// owner removed 'email'. (An account with no identity rows at all predates
// identities and may use email.)
func emailDisabled(u store.GetUserByEmailRow) bool {
	return u.HasIdentity && !u.HasEmailIdentity
}

// emailStart answers 202 whether or not the address has an account, and does
// the same work either way.
func (m *Module) emailStart(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		Email string `json:"email"`
		Next  string `json:"next"`
		App   bool   `json:"app"` // also send a code to type into the app
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.App && !m.d.Cfg.AppAuthEnabled() {
		return web.ErrNotFound
	}
	email, ok := normalizeEmail(in.Email)
	if !ok {
		return invalid("Enter a valid email address.")
	}
	if in.Next == "" {
		in.Next = "/"
	}
	if !validNext(in.Next) {
		return invalid("next must be a path on this site.")
	}
	hit, err := m.checkLimits(ctx, r, email)
	if err != nil {
		return err
	}
	switch hit {
	case limitIP:
		return errRateLimited
	case limitAddress: // silent: saying so would let anyone probe or annoy an address
		w.WriteHeader(http.StatusAccepted)
		return nil
	}

	p := linkPayload{Next: in.Next}
	disabled := false
	u, err := m.q.GetUserByEmail(ctx, email)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	case emailDisabled(u):
		if id := web.IdentityFrom(ctx); id.SignedIn() && id.UserID == u.ID {
			p.Relink = true
		} else {
			disabled = true
		}
	}
	// The row is written even when no link is sent, so the attempt counts.
	token, err := m.createLink(ctx, r, purposeSignIn, email, nil, nil, p)
	if err != nil {
		return err
	}
	msg := mail.SignInLink(m.d.Cfg, email, m.linkURL(token), m.linkTTL())
	if in.App && !disabled {
		code, err := m.attachCode(ctx, token, email)
		if err != nil {
			return err
		}
		msg = mail.SignInCode(m.d.Cfg, email, code, emailCodeTTL, m.linkURL(token), m.linkTTL())
	}
	if disabled {
		msg = mail.EmailSignInOff(m.d.Cfg, email, m.d.Cfg.PublicBaseURL)
	}
	if err := m.sender.Send(ctx, msg); err != nil && !errors.Is(err, mail.ErrSuppressed) {
		m.log.ErrorContext(ctx, "accounts: send sign-in link", "err", err)
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

type finishJSON struct {
	Me      meJSON `json:"me"`
	Purpose string `json:"purpose"`
	Next    string `json:"next"`
	Pending bool   `json:"pending,omitempty"`
}

// emailFinish uses up a token. Everything happens in one transaction, so a
// token is consumed exactly when its effect is applied.
func (m *Module) emailFinish(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		Token string `json:"token"`
		// An app finishes an email sign-in with the emailed code instead.
		Email  string `json:"email"`
		Code   string `json:"code"`
		App    bool   `json:"app"`
		Device string `json:"device"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.App || in.Code != "" {
		if !in.App {
			return invalid("A code is only accepted from an app.")
		}
		return m.emailFinishCode(w, r, in.Email, in.Code, in.Device)
	}
	if in.Token == "" || len(in.Token) > 128 {
		return errLinkUsed
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)

	link, err := q.ConsumeLink(ctx, hashToken(in.Token))
	if errors.Is(err, pgx.ErrNoRows) {
		return errLinkUsed
	}
	if err != nil {
		return err
	}
	p, err := decodePayload(link.Payload)
	if err != nil {
		return err
	}
	out := finishJSON{Purpose: link.Purpose, Next: "/"}
	if validNext(p.Next) {
		out.Next = p.Next
	}
	caller := web.IdentityFrom(ctx)

	switch link.Purpose {
	case purposeSignIn:
		userID, err := m.signInByEmail(ctx, q, link.Email, p.Relink)
		if err != nil {
			return err
		}
		token, err := m.newSession(ctx, q, r, userID, "")
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		m.setSessionCookie(w, token)
		// A new session is never fresh, so no confirmation time is passed.
		if out.Me, err = m.loadMe(ctx, userID, time.Time{}); err != nil {
			return err
		}

	case purposeSignUp:
		if st, ok := m.pendingSignup(r); ok && st.App {
			// A sign-up from an app finishes with its code, in the app.
			return invalid("Enter the code from this email in the app to finish creating your account.")
		}
		userID, err := m.finishSignupLink(ctx, r, q, link.Email, p)
		if err != nil {
			return err
		}
		token, err := m.newSession(ctx, q, r, userID, "")
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		m.setSessionCookie(w, token)
		http.SetCookie(w, m.signupCookie("", -1))
		if out.Me, err = m.loadMe(ctx, userID, time.Time{}); err != nil {
			return err
		}

	case purposeConfirm:
		if link.UserID == nil || link.SessionID == nil {
			return errLinkUsed
		}
		n, err := q.ConfirmSession(ctx, store.ConfirmSessionParams{ID: *link.SessionID, UserID: *link.UserID})
		if err != nil {
			return err
		}
		if n == 0 {
			return invalid("The session that asked for this confirmation has ended.")
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		// The link may be opened in another browser; Me is always the caller's.
		if caller.SignedIn() {
			confirmedAt := caller.ConfirmedAt
			if caller.SessionID == *link.SessionID {
				confirmedAt = m.now()
			}
			if out.Me, err = m.loadMe(ctx, caller.UserID, confirmedAt); err != nil {
				return err
			}
		}

	case purposeChangeOld, purposeChangeNew:
		if link.UserID == nil {
			return errLinkUsed
		}
		done, err := m.applyEmailChange(ctx, tx, q, *link.UserID, link.SessionID, p)
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		out.Pending = !done
		if out.Me, err = m.callerMe(ctx); err != nil {
			return err
		}

	default:
		return errLinkUsed
	}
	w.Header().Set("Cache-Control", "no-store")
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

func decodePayload(raw []byte) (linkPayload, error) {
	var p linkPayload
	err := json.Unmarshal(raw, &p)
	return p, err
}

// signInByEmail finds or creates the account for a verified address and makes
// sure it has an 'email' identity.
func (m *Module) signInByEmail(ctx context.Context, q *store.Queries, email string, relink bool) (uuid.UUID, error) {
	u, err := q.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		id, cerr := q.CreateUser(ctx, store.CreateUserParams{Email: email})
		if cerr == nil {
			u = store.GetUserByEmailRow{ID: id}
		} else if errors.Is(cerr, pgx.ErrNoRows) { // created concurrently
			u, err = q.GetUserByEmail(ctx, email)
			if err != nil {
				return uuid.Nil, err
			}
		} else {
			return uuid.Nil, cerr
		}
	} else if err != nil {
		return uuid.Nil, err
	}
	if emailDisabled(u) && !relink {
		return uuid.Nil, errLinkUsed
	}
	err = q.EnsureIdentity(ctx, store.EnsureIdentityParams{UserID: u.ID, Provider: "email", ProviderUserID: email})
	return u.ID, err
}

// applyEmailChange runs after one link of a change was consumed. It reports
// false while the other link is still unused.
func (m *Module) applyEmailChange(ctx context.Context, tx pgx.Tx, q *store.Queries, userID uuid.UUID, sessionID *uuid.UUID, p linkPayload) (bool, error) {
	// The row lock makes two finishing links wait for each other, so the
	// second one sees the first as used.
	current, err := q.LockUser(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errLinkUsed
	}
	if err != nil {
		return false, err
	}
	newEmail, ok := normalizeEmail(p.NewEmail)
	if !ok || p.ChangeID == "" || !strings.EqualFold(current, p.OldEmail) {
		return false, errLinkUsed // e.g. the address changed since this was sent
	}
	used, err := q.CountUsedChangeLinks(ctx, store.CountUsedChangeLinksParams{UserID: &userID, ChangeID: p.ChangeID})
	if err != nil {
		return false, err
	}
	if used < 2 {
		return false, nil
	}
	taken := conflict("That email address already has an account.")
	if _, err := q.GetUserByEmail(ctx, newEmail); err == nil {
		return false, taken
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if err := q.UpdateUserEmail(ctx, store.UpdateUserEmailParams{ID: userID, Email: newEmail}); err != nil {
		if _, dup := uniqueViolation(err); dup {
			return false, taken
		}
		return false, err
	}
	if err := q.UpdateEmailIdentity(ctx, store.UpdateEmailIdentityParams{UserID: userID, ProviderUserID: newEmail}); err != nil {
		if _, dup := uniqueViolation(err); dup {
			return false, taken
		}
		return false, err
	}
	// Only the session that asked for the change stays signed in.
	if err := q.DeleteOtherSessions(ctx, store.DeleteOtherSessionsParams{UserID: userID, Keep: sessionID}); err != nil {
		return false, err
	}
	if err := q.DeleteUnusedUserLinks(ctx, &userID); err != nil {
		return false, err
	}
	// The addresses are personal data and stay out of the audit log.
	err = audit.Write(ctx, tx, audit.Entry{
		ActorUserID: userID, Actor: "user", Action: "account.email_change",
		SubjectType: "user", SubjectID: userID.String(),
		Details: map[string]any{"changeId": p.ChangeID},
	})
	return true, err
}

// confirmStart emails a link that marks the calling session freshly confirmed.
func (m *Module) confirmStart(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	var in struct {
		Next string `json:"next"`
	}
	if r.ContentLength != 0 {
		if err := web.DecodeJSON(w, r, &in); err != nil {
			return err
		}
	}
	if in.Next != "" && !validNext(in.Next) {
		return invalid("next must be a path on this site.")
	}
	hit, err := m.checkLimits(ctx, r, id.Email)
	if err != nil {
		return err
	}
	if hit != limitNone {
		return errRateLimited
	}
	token, err := m.createLink(ctx, r, purposeConfirm, id.Email, &id.UserID, &id.SessionID, linkPayload{Next: in.Next})
	if err != nil {
		return err
	}
	msg := mail.ConfirmAction(m.d.Cfg, id.Email, m.linkURL(token), m.linkTTL())
	if err := m.sender.Send(ctx, msg); err != nil && !errors.Is(err, mail.ErrSuppressed) {
		return err
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

// changeEmailNow applies an email change at once, without the two links. Only
// a development instance (DEV_MODE) does this.
func (m *Module) changeEmailNow(w http.ResponseWriter, r *http.Request, id web.Identity, newEmail string) error {
	ctx := r.Context()
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	if _, err := q.LockUser(ctx, id.UserID); err != nil {
		return err
	}
	taken := conflict("That email address already has an account.")
	if err := q.UpdateUserEmail(ctx, store.UpdateUserEmailParams{ID: id.UserID, Email: newEmail}); err != nil {
		if _, dup := uniqueViolation(err); dup {
			return taken
		}
		return err
	}
	if err := q.UpdateEmailIdentity(ctx, store.UpdateEmailIdentityParams{UserID: id.UserID, ProviderUserID: newEmail}); err != nil {
		if _, dup := uniqueViolation(err); dup {
			return taken
		}
		return err
	}
	if err := q.DeleteUnusedUserLinks(ctx, &id.UserID); err != nil {
		return err
	}
	err = audit.Write(ctx, tx, audit.Entry{
		ActorUserID: id.UserID, Actor: "user", Action: "account.email_change",
		SubjectType: "user", SubjectID: id.UserID.String(),
		Details: map[string]any{"devMode": true},
	})
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	me, err := m.loadMe(ctx, id.UserID, id.ConfirmedAt)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"me": me})
	return nil
}

// changeEmail sends one link to the current address and one to the new one.
// The change applies when both have been used. In DEV_MODE it applies at once.
func (m *Module) changeEmail(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	var in struct {
		NewEmail string `json:"newEmail"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	newEmail, ok := normalizeEmail(in.NewEmail)
	if !ok {
		return invalid("Enter a valid email address.")
	}
	if strings.EqualFold(newEmail, id.Email) {
		return invalid("That is already your email address.")
	}
	if _, err := m.q.GetUserByEmail(ctx, newEmail); err == nil {
		return conflict("That email address already has an account.")
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if m.skipConfirmation {
		return m.changeEmailNow(w, r, id, newEmail)
	}
	hit, err := m.checkLimits(ctx, r, newEmail)
	if err != nil {
		return err
	}
	if hit != limitNone {
		return errRateLimited
	}
	p := linkPayload{ChangeID: uuid.NewString(), NewEmail: newEmail, OldEmail: id.Email, Next: "/"}
	oldToken, err := m.createLink(ctx, r, purposeChangeOld, id.Email, &id.UserID, &id.SessionID, p)
	if err != nil {
		return err
	}
	newToken, err := m.createLink(ctx, r, purposeChangeNew, newEmail, &id.UserID, &id.SessionID, p)
	if err != nil {
		return err
	}
	ttl := m.linkTTL()
	if err := m.sender.Send(ctx, mail.EmailChangeOld(m.d.Cfg, id.Email, newEmail, m.linkURL(oldToken), ttl)); err != nil {
		return err // a suppressed current address cannot approve: surface it
	}
	if err := m.sender.Send(ctx, mail.EmailChangeNew(m.d.Cfg, newEmail, m.linkURL(newToken), ttl)); err != nil {
		if errors.Is(err, mail.ErrSuppressed) {
			return invalid("We cannot send email to that address.")
		}
		return err
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}
