package accounts

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// Native apps.
//
// An app signs in through the system's auth sheet (ASWebAuthenticationSession),
// which keeps its own cookies, so the session cannot simply be left in a
// cookie: it is handed over. The app starts a provider sign-in with app=1 and
// a PKCE code_challenge; when it succeeds the server redirects the sheet to
// <APP_AUTH_CALLBACK_SCHEME>://auth/callback?code=... and the app exchanges
// that code, with its verifier, for a session token at POST
// /api/auth/app/exchange. The code is single use, lives a minute and is bound
// to the challenge, so a code read off the redirect by another app is useless.
//
// The session token is the same secret a browser keeps in the session cookie;
// the app sends it as `Authorization: Bearer` on /api requests.
//
// Email sign-in from an app uses a short code instead: the emailed link would
// open in the mail app or the browser, not in the app.

const (
	appCodeTTL = 60 * time.Second

	emailCodeTTL      = 10 * time.Minute
	emailCodeAttempts = 5
	maxDeviceNameLen  = 60
)

// appCallbackURL is where a sign-in started by an app ends. It is built in
// one place so an https callback (associated domains) can replace the custom
// scheme later.
func (m *Module) appCallbackURL(v url.Values) string {
	return m.d.Cfg.AppAuthCallbackScheme + "://auth/callback?" + v.Encode()
}

// appError ends an app's sign-in with one of the /auth/error codes.
func (m *Module) appError(w http.ResponseWriter, r *http.Request, code string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, m.appCallbackURL(url.Values{"error": {code}}), http.StatusFound)
}

// validChallenge: an S256 PKCE challenge is the base64url sha256 of the
// verifier, 43 characters without padding.
func validChallenge(s string) bool {
	if len(s) != 43 {
		return false
	}
	return isUnreserved(s, false)
}

// validVerifier: RFC 7636 4.1, 43 to 128 unreserved characters.
func validVerifier(s string) bool {
	return len(s) >= 43 && len(s) <= 128 && isUnreserved(s, true)
}

func isUnreserved(s string, dotTilde bool) bool {
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		case dotTilde && (r == '.' || r == '~'):
		default:
			return false
		}
	}
	return true
}

// issuer finishes a sign-in inside its transaction: it makes a browser
// session (returning the cookie value), an app's session (the token), or an
// app's one-time code.
type issuer func(ctx context.Context, q *store.Queries, userID uuid.UUID) (string, error)

func (m *Module) sessionIssuer(r *http.Request, device string) issuer {
	return func(ctx context.Context, q *store.Queries, userID uuid.UUID) (string, error) {
		return m.newSession(ctx, q, r, userID, device)
	}
}

func (m *Module) appCodeIssuer(challenge string) issuer {
	return func(ctx context.Context, q *store.Queries, userID uuid.UUID) (string, error) {
		code, err := newToken()
		if err != nil {
			return "", err
		}
		err = q.CreateAppCode(ctx, store.CreateAppCodeParams{
			CodeHash: hashToken(code), UserID: userID, CodeChallenge: challenge,
			ExpiresAt: m.now().Add(appCodeTTL),
		})
		return code, err
	}
}

// appSessionJSON is what an app gets for a finished sign-in.
type appSessionJSON struct {
	SessionToken string `json:"sessionToken"`
	Me           meJSON `json:"me"`
}

func (m *Module) writeAppSession(w http.ResponseWriter, ctx context.Context, token string, userID uuid.UUID) error {
	me, err := m.loadMe(ctx, userID, time.Time{})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	web.WriteJSON(w, http.StatusOK, appSessionJSON{SessionToken: token, Me: me})
	return nil
}

func cleanDevice(s string) string {
	d, _ := cleanText(s, maxDeviceNameLen, false)
	return d
}

var errBadAppCode = web.Err(http.StatusBadRequest, "invalid_grant",
	"This sign-in has expired or was already used. Sign in again.")

// POST /api/auth/app/exchange {code, codeVerifier, device?}
func (m *Module) appExchange(w http.ResponseWriter, r *http.Request) error {
	if !m.d.Cfg.AppAuthEnabled() {
		return web.ErrNotFound
	}
	ctx := r.Context()
	var in struct {
		Code         string `json:"code"`
		CodeVerifier string `json:"codeVerifier"`
		Device       string `json:"device"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Code == "" || len(in.Code) > 128 {
		return errBadAppCode
	}
	// Consumed on its own, before anything is checked, so a wrong verifier
	// uses the code up too.
	row, err := m.q.ConsumeAppCode(ctx, hashToken(in.Code))
	if errors.Is(err, pgx.ErrNoRows) {
		return errBadAppCode
	}
	if err != nil {
		return err
	}
	if !m.now().Before(row.ExpiresAt) || !validVerifier(in.CodeVerifier) ||
		subtle.ConstantTimeCompare([]byte(pkceChallenge(in.CodeVerifier)), []byte(row.CodeChallenge)) != 1 {
		return errBadAppCode
	}
	token, err := m.newSession(ctx, m.q, r, row.UserID, cleanDevice(in.Device))
	if err != nil {
		return err
	}
	return m.writeAppSession(w, ctx, token, row.UserID)
}

// Emailed codes -------------------------------------------------------------

// newEmailCode returns six random digits.
func newEmailCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// codeHash keys the stored code to this deployment, so a copy of the table
// cannot be searched for the million possible codes without the secret.
func (m *Module) codeHash(email, code string) []byte {
	mac := hmac.New(sha256.New, m.stateKey)
	mac.Write([]byte("email code\x00" + strings.ToLower(email) + "\x00" + code))
	return mac.Sum(nil)
}

// attachCode adds a code to the link just created with linkToken.
func (m *Module) attachCode(ctx context.Context, linkToken, email string) (string, error) {
	code, err := newEmailCode()
	if err != nil {
		return "", err
	}
	expires := m.now().Add(emailCodeTTL)
	err = m.q.SetLinkCode(ctx, store.SetLinkCodeParams{TokenHash: hashToken(linkToken), CodeHash: m.codeHash(email, code), CodeExpiresAt: &expires})
	return code, err
}

var errBadEmailCode = invalid("That code is wrong or has expired. Check the latest email, or ask for a new code.")

func validEmailCode(s string) bool {
	if len(s) != 6 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// useCode consumes, in q's transaction, the live link for email and purpose
// whose code this is. A wrong code counts an attempt against every live code
// for the address (outside the transaction, so it sticks), and a code stops
// working after emailCodeAttempts of them. The answer is the same whether or
// not the address has an account or a code.
func (m *Module) useCode(ctx context.Context, q *store.Queries, purpose, email, code string) (store.ConsumeLinkByIDRow, error) {
	var none store.ConsumeLinkByIDRow
	if !validEmailCode(code) {
		return none, errBadEmailCode
	}
	now := m.now()
	rows, err := m.q.LiveCodeLinks(ctx, store.LiveCodeLinksParams{Email: email, Purpose: purpose, Now: &now, MaxAttempts: emailCodeAttempts})
	if err != nil {
		return none, err
	}
	want := m.codeHash(email, code)
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		if hmac.Equal(row.CodeHash, want) {
			link, err := q.ConsumeLinkByID(ctx, row.ID)
			if errors.Is(err, pgx.ErrNoRows) { // used just now by another request
				return none, errBadEmailCode
			}
			return link, err
		}
		ids = append(ids, row.ID)
	}
	if len(ids) > 0 {
		if err := m.q.CountCodeAttempt(ctx, ids); err != nil {
			return none, err
		}
	}
	return none, errBadEmailCode
}

// emailFinishCode is POST /api/auth/email/finish {email, code, app: true}.
func (m *Module) emailFinishCode(w http.ResponseWriter, r *http.Request, email, code, device string) error {
	ctx := r.Context()
	if !m.d.Cfg.AppAuthEnabled() {
		return web.ErrNotFound
	}
	addr, ok := normalizeEmail(email)
	if !ok {
		return errBadEmailCode
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	link, err := m.useCode(ctx, q, purposeSignIn, addr, code)
	if err != nil {
		return err
	}
	p, err := decodePayload(link.Payload)
	if err != nil {
		return err
	}
	userID, err := m.signInByEmail(ctx, q, link.Email, p.Relink)
	if err != nil {
		return err
	}
	token, err := m.newSession(ctx, q, r, userID, cleanDevice(device))
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return m.writeAppSession(w, ctx, token, userID)
}
