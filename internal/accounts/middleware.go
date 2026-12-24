package accounts

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// Middleware enforces the CSRF header on state-changing /api requests and
// attaches the caller's web.Identity (anonymous when there is no valid session).
// A session in use has its expiry pushed out, at most once per touchEvery.
//
// The session comes from the cookie, or for an app from `Authorization:
// Bearer <sessionToken>` on /api, when cookies are ignored. A
// bearer request needs no CSRF header: a browser cannot attach that header
// to a cross-site request without a CORS preflight, which the API never
// allows. A bearer token that is not a live session is 401, so an app knows
// to sign in again rather than carrying on signed out.
func (m *Module) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// With a bearer token any cookie is ignored.
		bearer, isBearer := sessionBearer(r)
		if !isBearer && needsCSRFHeader(r) && r.Header.Get(csrfHeader) != csrfValue {
			web.WriteError(w, web.Err(http.StatusForbidden, "forbidden",
				"This request is missing the "+csrfHeader+" header."))
			return
		}
		secret := bearer
		if !isBearer {
			c, err := r.Cookie(sessionCookie)
			if err != nil || c.Value == "" {
				next.ServeHTTP(w, r)
				return
			}
			secret = c.Value
		}
		row, err := m.q.GetSessionIdentity(r.Context(), hashToken(secret))
		if errors.Is(err, pgx.ErrNoRows) {
			if isBearer {
				w.Header().Set("WWW-Authenticate", `Bearer realm="api"`)
				web.WriteError(w, web.Err(http.StatusUnauthorized, "unauthenticated",
					"This session has ended. Sign in again."))
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if err != nil {
			m.log.ErrorContext(r.Context(), "accounts: load session", "err", err)
			web.WriteError(w, err)
			return
		}
		now := m.now()
		if now.Sub(row.LastUsedAt) >= m.touchEvery {
			n, err := m.q.TouchSession(r.Context(), store.TouchSessionParams{
				ID:          row.SessionID,
				UsedAt:      now,
				ExpiresAt:   now.Add(m.sessionTTL()),
				StaleBefore: now.Add(-m.touchEvery),
			})
			switch {
			case err != nil: // e.g. a read-only standby: the session still works
				m.log.WarnContext(r.Context(), "accounts: extend session", "err", err)
			case n == 1 && !isBearer:
				m.setSessionCookie(w, secret)
			}
		}
		id := web.Identity{
			UserID:       row.UserID,
			Email:        row.Email,
			IsAdmin:      row.IsAdmin,
			MemberActive: memberActive(row.MembershipStatus, row.GraceUntil, now),
			SessionID:    row.SessionID,
		}
		if row.ArtistID != nil {
			id.ArtistID = *row.ArtistID
		}
		if row.ConfirmedAt != nil {
			id.ConfirmedAt = *row.ConfirmedAt
		}
		if m.skipConfirmation {
			// A development instance skips the emailed confirmation before
			// destructive actions: every session counts as just confirmed.
			id.ConfirmedAt = now
		}
		next.ServeHTTP(w, r.WithContext(web.WithIdentity(r.Context(), id)))
	})
}

// sessionBearer reads `Authorization: Bearer` on an /api request. ok is
// false when there is none; a malformed header is a token that matches no
// session.
func sessionBearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	p := r.URL.Path
	if h == "" || (p != "/api" && !strings.HasPrefix(p, "/api/")) {
		return "", false
	}
	scheme, token, _ := strings.Cut(strings.TrimSpace(h), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return strings.TrimSpace(token), true
}

func needsCSRFHeader(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	p := r.URL.Path
	if p != "/api" && !strings.HasPrefix(p, "/api/") {
		return false
	}
	// Server-to-server callers that authenticate by signature.
	if r.Method == http.MethodPost && (p == "/api/stripe/webhook" || p == "/api/ses/notifications") {
		return false
	}
	// Apple posts its sign-in answer (form_post). The state in the signed
	// cookie, checked against the posted state, guards it instead.
	if r.Method == http.MethodPost && p == oauthPath+"/apple/callback" {
		return false
	}
	return true
}

func memberActive(status *string, graceUntil *time.Time, now time.Time) bool {
	if status == nil {
		return false
	}
	switch *status {
	case "active":
		return true
	case "past_due":
		return graceUntil != nil && graceUntil.After(now)
	}
	return false
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
