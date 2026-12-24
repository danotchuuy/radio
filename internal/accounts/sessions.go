package accounts

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// newToken returns 32 random bytes, base64url encoded. Only its sha256 is stored.
func newToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// newSession stores a session for userID and returns its secret: the cookie
// value, or an app's bearer token. device is the name an app gave, if any.
func (m *Module) newSession(ctx context.Context, q *store.Queries, r *http.Request, userID uuid.UUID, device string) (string, error) {
	token, err := newToken()
	if err != nil {
		return "", err
	}
	ua := strings.ToValidUTF8(r.UserAgent(), "")
	if len(ua) > 400 {
		ua = strings.ToValidUTF8(ua[:400], "")
	}
	_, err = q.CreateSession(ctx, store.CreateSessionParams{
		TokenHash:  hashToken(token),
		UserID:     userID,
		UserAgent:  ua,
		IpHash:     m.ipHash(r),
		ExpiresAt:  m.now().Add(m.sessionTTL()),
		DeviceName: device,
	})
	return token, err
}

func (m *Module) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookie,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   !m.d.Cfg.DevMode,
		SameSite: http.SameSiteLaxMode,
	}
}

func (m *Module) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, m.cookie(token, int(m.sessionTTL()/time.Second)))
}

func (m *Module) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, m.cookie("", -1))
}

func (m *Module) logout(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	if err := m.q.DeleteSession(r.Context(), id.SessionID); err != nil {
		return err
	}
	m.clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type sessionJSON struct {
	ID         uuid.UUID `json:"id"`
	Device     string    `json:"device"`
	CreatedAt  time.Time `json:"createdAt"`
	LastUsedAt time.Time `json:"lastUsedAt"`
	Current    bool      `json:"current"`
}

func (m *Module) listSessions(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	rows, err := m.q.ListSessions(r.Context(), id.UserID)
	if err != nil {
		return err
	}
	items := make([]sessionJSON, 0, len(rows))
	for _, s := range rows {
		items = append(items, sessionJSON{
			ID:         s.ID,
			Device:     sessionDevice(s.DeviceName, s.UserAgent),
			CreatedAt:  s.CreatedAt.UTC(),
			LastUsedAt: s.LastUsedAt.UTC(),
			Current:    s.ID == id.SessionID,
		})
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (m *Module) deleteSession(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	sid, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return web.ErrNotFound
	}
	n, err := m.q.DeleteOwnSession(r.Context(), store.DeleteOwnSessionParams{ID: sid, UserID: id.UserID})
	if err != nil {
		return err
	}
	if n == 0 {
		return web.ErrNotFound
	}
	if sid == id.SessionID {
		m.clearCookie(w)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// sessionDevice prefers the name an app gave its session.
func sessionDevice(name, ua string) string {
	if name != "" {
		return name
	}
	return describeDevice(ua)
}

// describeDevice turns a User-Agent into a short label such as
// "Firefox on Windows". Order matters: many browsers name others too.
func describeDevice(ua string) string {
	has := func(s string) bool { return strings.Contains(ua, s) }
	var browser, system string
	switch {
	case has("Edg/"), has("EdgA/"), has("EdgiOS/"):
		browser = "Edge"
	case has("OPR/"), has("Opera"):
		browser = "Opera"
	case has("Firefox/"), has("FxiOS/"):
		browser = "Firefox"
	case has("Chrome/"), has("CriOS/"), has("Chromium/"):
		browser = "Chrome"
	case has("Safari/"):
		browser = "Safari"
	case strings.HasPrefix(ua, "curl/"):
		browser = "curl"
	}
	switch {
	case has("iPhone"):
		system = "iPhone"
	case has("iPad"):
		system = "iPad"
	case has("Android"):
		system = "Android"
	case has("Windows"):
		system = "Windows"
	case has("CrOS"):
		system = "ChromeOS"
	case has("Macintosh"), has("Mac OS X"):
		system = "Mac"
	case has("Linux"):
		system = "Linux"
	}
	switch {
	case browser != "" && system != "":
		return browser + " on " + system
	case browser != "":
		return browser
	case system != "":
		return system
	}
	return "Unknown device"
}

// CleanupArgs is the periodic job that removes expired sessions and emailed
// links more than a day past expiry.
type CleanupArgs struct{}

func (CleanupArgs) Kind() string { return "accounts_cleanup" }

type cleanupWorker struct {
	river.WorkerDefaults[CleanupArgs]
	m *Module
}

func (w *cleanupWorker) Work(ctx context.Context, _ *river.Job[CleanupArgs]) error {
	if !w.m.d.Cfg.SiteActive { // the standby does not write
		return nil
	}
	return w.m.cleanup(ctx)
}

func (m *Module) cleanup(ctx context.Context) error {
	sessions, err := m.q.DeleteExpiredSessions(ctx)
	if err != nil {
		return err
	}
	links, err := m.q.DeleteOldLinks(ctx)
	if err != nil {
		return err
	}
	if _, err := m.q.DeleteExpiredAppCodes(ctx); err != nil {
		return err
	}
	if sessions > 0 || links > 0 {
		m.log.InfoContext(ctx, "accounts: cleanup", "sessions", sessions, "links", links)
	}
	return nil
}
