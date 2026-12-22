// Package access lets an artist give listeners whose support the site cannot
// check (YouTube channel members, Kick subscribers, a mailing list) access to
// that artist's music: by granting an email address, or with codes to share in
// members-only posts. Like Twitch subscriber and Patreon access, it covers the
// one artist and is not paid from memberships.
package access

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/access/store"
	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/catalog"
	"github.com/danotchuuy/radio/internal/web"
)

const (
	maxLiveCodes      = 20   // codes an artist can have open at once
	maxLiveGrants     = 1000 // addresses an artist can have granted at once
	maxUsesPerCode    = 1000
	maxAccessDays     = 365
	maxCodeAhead      = 366 * 24 * time.Hour
	maxLabelLen       = 60
	attemptWindow     = time.Hour
	maxFailedAttempts = 10 // wrong codes a listener may try per hour
	codeLength        = 10
)

// The code alphabet leaves out letters and digits that are easy to misread
// (0 O 1 I L). 31^10 is about 8e14: unguessable at ten tries an hour.
const codeAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

type Module struct {
	d    *app.Deps
	q    *store.Queries
	urls catalog.URLs
	now  func() time.Time
}

func New(d *app.Deps) *Module {
	return &Module{d: d, q: store.New(d.Pool), urls: catalog.URLs{Base: d.Cfg.MediaBaseURL}, now: time.Now}
}

func (m *Module) Workers(*river.Workers)         {}
func (m *Module) Periodic() []*river.PeriodicJob { return nil }

func (m *Module) Routes(mux *http.ServeMux) {
	user := func(h web.HandlerFunc) http.Handler { return web.RequireUser(m.logged(h)) }
	artist := func(h web.HandlerFunc) http.Handler { return web.RequireArtist(m.logged(h)) }
	mux.Handle("GET /api/artist/access/codes", artist(m.listCodes))
	mux.Handle("POST /api/artist/access/codes", artist(m.createCode))
	mux.Handle("DELETE /api/artist/access/codes/{id}", artist(m.revokeCode))
	mux.Handle("GET /api/artist/access/grants", artist(m.listGrants))
	mux.Handle("POST /api/artist/access/grants", artist(m.grant))
	mux.Handle("DELETE /api/artist/access/grants/{id}", artist(m.revokeGrant))
	mux.Handle("POST /api/me/access/redeem", user(m.redeem))
	mux.Handle("GET /api/me/access", user(m.myAccess))
}

// HasAccess reports whether a listener holds a live grant for an artist's
// music. The media package asks it before refusing a play.
func (m *Module) HasAccess(ctx context.Context, userID, artistID uuid.UUID) (bool, error) {
	return m.q.HasAccess(ctx, store.HasAccessParams{UserID: userID, ArtistID: artistID})
}

// ForgetUser removes a deleted account's redeemed grants and attempts. Grants
// to its address stay with the artist who made them, who can revoke them.
func (m *Module) ForgetUser(ctx context.Context, userID uuid.UUID) error {
	_, err := m.d.Pool.Exec(ctx, `DELETE FROM access_grants WHERE user_id = $1`, userID)
	if err != nil {
		return err
	}
	_, err = m.d.Pool.Exec(ctx, `DELETE FROM access_code_attempts WHERE user_id = $1`, userID)
	return err
}

// --- artist: codes -------------------------------------------------------------

type codeJSON struct {
	ID         uuid.UUID  `json:"id"`
	Code       string     `json:"code"`
	Label      string     `json:"label"`
	MaxUses    int32      `json:"maxUses"`
	Uses       int32      `json:"uses"`
	AccessDays int32      `json:"accessDays"`
	ExpiresAt  time.Time  `json:"expiresAt"`
	RevokedAt  *time.Time `json:"revokedAt"`
	CreatedAt  time.Time  `json:"createdAt"`
	// "open", "used_up", "expired" or "revoked".
	State string `json:"state"`
}

func (m *Module) codeOut(c store.AccessCode) codeJSON {
	state := "open"
	switch {
	case c.RevokedAt != nil:
		state = "revoked"
	case !c.ExpiresAt.After(m.now()):
		state = "expired"
	case c.Uses >= c.MaxUses:
		state = "used_up"
	}
	return codeJSON{ID: c.ID, Code: formatCode(c.Code), Label: c.Label, MaxUses: c.MaxUses, Uses: c.Uses, AccessDays: c.AccessDays,
		ExpiresAt: c.ExpiresAt.UTC(), RevokedAt: utc(c.RevokedAt), CreatedAt: c.CreatedAt.UTC(), State: state}
}

func (m *Module) listCodes(w http.ResponseWriter, r *http.Request) error {
	rows, err := m.q.ListCodes(r.Context(), web.IdentityFrom(r.Context()).ArtistID)
	if err != nil {
		return err
	}
	out := make([]codeJSON, 0, len(rows))
	for _, c := range rows {
		out = append(out, m.codeOut(c))
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

func (m *Module) createCode(w http.ResponseWriter, r *http.Request) error {
	me := web.IdentityFrom(r.Context()).ArtistID
	var in struct {
		Label      string `json:"label"`
		MaxUses    int32  `json:"maxUses"`
		AccessDays int32  `json:"accessDays"`
		ExpiresAt  string `json:"expiresAt"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	label, err := cleanLabel(in.Label, "label")
	if err != nil {
		return err
	}
	if in.MaxUses < 1 || in.MaxUses > maxUsesPerCode {
		return invalid("A code can be used between 1 and 1,000 times.")
	}
	if in.AccessDays < 1 || in.AccessDays > maxAccessDays {
		return invalid("Access from a code lasts between 1 and 365 days.")
	}
	expires, err := m.futureTime(in.ExpiresAt, "expiresAt")
	if err != nil {
		return err
	}
	n, err := m.q.CountLiveCodes(r.Context(), me)
	if err != nil {
		return err
	}
	if n >= maxLiveCodes {
		return conflict("You have 20 open codes, the most allowed. Revoke one to make another.")
	}
	for range 3 { // a clash in 8e14 is unlikely; try again if it happens
		code, err := newCode()
		if err != nil {
			return err
		}
		c, err := m.q.InsertCode(r.Context(), store.InsertCodeParams{ArtistID: me, Code: code, Label: label,
			MaxUses: in.MaxUses, AccessDays: in.AccessDays, ExpiresAt: expires})
		if isUniqueViolation(err) {
			continue
		}
		if err != nil {
			return err
		}
		web.WriteJSON(w, http.StatusOK, m.codeOut(c))
		return nil
	}
	return errors.New("access: could not make a unique code")
}

// revokeCode closes a code and ends the access it gave: the way to stop a
// code that has been passed around.
func (m *Module) revokeCode(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	me := web.IdentityFrom(r.Context()).ArtistID
	tx, err := m.d.Pool.Begin(r.Context())
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Context()) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	c, err := q.RevokeCode(r.Context(), store.RevokeCodeParams{ID: id, ArtistID: me})
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := q.RevokeGrantsOfCode(r.Context(), &c.ID); err != nil {
		return err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, m.codeOut(c))
	return nil
}

// --- artist: grants ------------------------------------------------------------

type grantJSON struct {
	ID        uuid.UUID  `json:"id"`
	Email     *string    `json:"email"`     // a manual grant's address
	Code      *string    `json:"code"`      // the code a listener redeemed; their address is not shown
	CodeLabel *string    `json:"codeLabel"` //
	Note      string     `json:"note"`
	ExpiresAt time.Time  `json:"expiresAt"`
	RevokedAt *time.Time `json:"revokedAt"`
	CreatedAt time.Time  `json:"createdAt"`
}

func (m *Module) listGrants(w http.ResponseWriter, r *http.Request) error {
	rows, err := m.q.ListGrants(r.Context(), store.ListGrantsParams{
		ArtistID:     web.IdentityFrom(r.Context()).ArtistID,
		IncludeEnded: r.URL.Query().Get("ended") == "1",
	})
	if err != nil {
		return err
	}
	out := make([]grantJSON, 0, len(rows))
	for _, g := range rows {
		if g.Code != nil {
			f := formatCode(*g.Code)
			g.Code = &f
		}
		out = append(out, grantJSON{ID: g.ID, Email: g.Email, Code: g.Code, CodeLabel: g.CodeLabel, Note: g.Note,
			ExpiresAt: g.ExpiresAt.UTC(), RevokedAt: utc(g.RevokedAt), CreatedAt: g.CreatedAt.UTC()})
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// grant gives email addresses access until a time. The answer is the same
// whether or not an address has an account, so it reveals nothing; the access
// applies once someone signs in with that address.
func (m *Module) grant(w http.ResponseWriter, r *http.Request) error {
	me := web.IdentityFrom(r.Context()).ArtistID
	var in struct {
		Emails    []string `json:"emails"`
		Note      string   `json:"note"`
		ExpiresAt string   `json:"expiresAt"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Emails) == 0 || len(in.Emails) > 100 {
		return invalid("Enter between 1 and 100 email addresses.")
	}
	emails := make([]string, 0, len(in.Emails))
	seen := map[string]bool{}
	for _, raw := range in.Emails {
		e, ok := cleanEmail(raw)
		if !ok {
			return invalid("“" + strings.TrimSpace(raw) + "” is not an email address.")
		}
		if !seen[e] {
			seen[e] = true
			emails = append(emails, e)
		}
	}
	note, err := cleanLabel(in.Note, "note")
	if err != nil {
		return err
	}
	expires, err := m.futureTime(in.ExpiresAt, "expiresAt")
	if err != nil {
		return err
	}
	tx, err := m.d.Pool.Begin(r.Context())
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Context()) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	// Serialise one artist's grants so the limit holds.
	if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended('access_grants:' || $1::text, 0))`, me); err != nil {
		return err
	}
	added := 0
	for _, e := range emails {
		_, err := q.ExtendManualGrant(r.Context(), store.ExtendManualGrantParams{ExpiresAt: expires, Note: note, ArtistID: me, Email: &e})
		if err == nil {
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := q.InsertManualGrant(r.Context(), store.InsertManualGrantParams{ArtistID: me, Email: &e, Note: note, ExpiresAt: expires}); err != nil {
			return err
		}
		added++
	}
	n, err := q.CountLiveManualGrants(r.Context(), me)
	if err != nil {
		return err
	}
	if n > maxLiveGrants {
		return conflict("That would give more than 1,000 addresses access. Revoke some first, or use a code.")
	}
	if err := tx.Commit(r.Context()); err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"added": added, "updated": len(emails) - added})
	return nil
}

func (m *Module) revokeGrant(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	n, err := m.q.RevokeGrant(r.Context(), store.RevokeGrantParams{ID: id, ArtistID: web.IdentityFrom(r.Context()).ArtistID})
	if err != nil {
		return err
	}
	if n == 0 {
		return web.ErrNotFound
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// --- listener ------------------------------------------------------------------

type accessJSON struct {
	Artist    catalog.ArtistCard `json:"artist"`
	ExpiresAt time.Time          `json:"expiresAt"`
}

var (
	errBadCode = web.Err(http.StatusNotFound, "not_found", "That code doesn’t work. Check it and try again.")
	errTooMany = web.Err(http.StatusTooManyRequests, "rate_limited", "Too many wrong codes. Try again in an hour.")
)

// redeem turns a code into access for the signed-in listener. Wrong, used-up,
// expired and revoked codes all get the same answer, and count toward the
// listener's hourly limit, so codes can't be found by guessing.
func (m *Module) redeem(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	var in struct {
		Code string `json:"code"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	now := m.now()
	failed, err := m.q.CountRecentAttempts(ctx, store.CountRecentAttemptsParams{UserID: id.UserID, Since: now.Add(-attemptWindow)})
	if err != nil {
		return err
	}
	if failed >= maxFailedAttempts {
		return errTooMany
	}
	fail := func() error {
		if err := m.q.RecordAttempt(ctx, id.UserID); err != nil {
			return err
		}
		_ = m.q.ForgetOldAttempts(ctx, now.Add(-24*time.Hour))
		return errBadCode
	}
	code := normalizeCode(in.Code)
	if utf8.RuneCountInString(code) != codeLength {
		return fail()
	}

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	c, err := q.LockCode(ctx, code)
	if errors.Is(err, pgx.ErrNoRows) {
		tx.Rollback(ctx) //nolint:errcheck
		return fail()
	}
	if err != nil {
		return err
	}
	// Redeeming a code again is harmless: it returns the access it gave.
	if g, err := q.GetCodeGrant(ctx, store.GetCodeGrantParams{CodeID: &c.ID, UserID: &id.UserID}); err == nil {
		if g.RevokedAt != nil || !g.ExpiresAt.After(now) {
			tx.Rollback(ctx) //nolint:errcheck
			return fail()
		}
		return m.writeAccess(w, ctx, c.ArtistID, g.ExpiresAt)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if c.RevokedAt != nil || !c.ExpiresAt.After(now) || c.Uses >= c.MaxUses {
		tx.Rollback(ctx) //nolint:errcheck
		return fail()
	}
	if id.IsArtist() && id.ArtistID == c.ArtistID {
		return conflict("This is your own code. You can already play your music.")
	}
	expires := now.Add(time.Duration(c.AccessDays) * 24 * time.Hour)
	if _, err := q.InsertCodeGrant(ctx, store.InsertCodeGrantParams{ArtistID: c.ArtistID, UserID: &id.UserID, CodeID: &c.ID, ExpiresAt: expires}); err != nil {
		return err
	}
	if err := q.UseCode(ctx, c.ID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return m.writeAccess(w, ctx, c.ArtistID, expires)
}

func (m *Module) writeAccess(w http.ResponseWriter, ctx context.Context, artistID uuid.UUID, expires time.Time) error {
	a, err := m.q.GetArtistCard(ctx, artistID)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, accessJSON{Artist: m.urls.Artist(a.ID, a.Slug, a.Name, a.ImageKey), ExpiresAt: expires.UTC()})
	return nil
}

func (m *Module) myAccess(w http.ResponseWriter, r *http.Request) error {
	rows, err := m.q.ListMyAccess(r.Context(), web.IdentityFrom(r.Context()).UserID)
	if err != nil {
		return err
	}
	out := make([]accessJSON, 0, len(rows))
	for _, a := range rows {
		out = append(out, accessJSON{Artist: m.urls.Artist(a.ArtistID, a.Slug, a.Name, a.ImageKey), ExpiresAt: a.ExpiresAt.UTC()})
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// --- helpers ---------------------------------------------------------------------

func newCode() (string, error) {
	b := make([]byte, codeLength)
	out := make([]byte, codeLength)
	for i := 0; i < codeLength; {
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		for _, x := range b {
			// Rejection sampling keeps every letter equally likely.
			if int(x) < 256-256%len(codeAlphabet) && i < codeLength {
				out[i] = codeAlphabet[int(x)%len(codeAlphabet)]
				i++
			}
		}
	}
	return string(out), nil
}

// normalizeCode accepts a code as people type or paste it: any case, with
// spaces or dashes. 0, O, 1, I and L never appear in a code, so input with one
// is wrong.
func normalizeCode(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch {
		case r == ' ' || r == '-' || r == '\t':
		case r == '0' || r == 'O':
			return "" // never in a code
		case r == '1' || r == 'I' || r == 'L':
			return ""
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// formatCode shows a code in two groups of five, as artists share it.
func formatCode(code string) string {
	if len(code) != codeLength {
		return code
	}
	return code[:5] + "-" + code[5:]
}

func cleanEmail(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || len(s) > 254 {
		return "", false
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || !strings.Contains(s[strings.LastIndex(s, "@")+1:], ".") {
		return "", false
	}
	return s, true
}

func cleanLabel(s, what string) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxLabelLen {
		return "", invalid(fmt.Sprintf("Keep the %s to %d characters.", what, maxLabelLen))
	}
	return s, nil
}

func (m *Module) futureTime(s, field string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, invalid(field + " must be a date and time like 2027-03-14T18:00:00Z.")
	}
	now := m.now()
	if !t.After(now) {
		return time.Time{}, invalid("Choose a time in the future.")
	}
	if t.After(now.Add(maxCodeAhead)) {
		return time.Time{}, invalid("Choose a time at most a year ahead.")
	}
	return t.UTC(), nil
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func (m *Module) logged(h web.HandlerFunc) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		err := h(w, r)
		var we *web.Error
		if err != nil && !errors.As(err, &we) && m.d.Log != nil {
			m.d.Log.ErrorContext(r.Context(), "access request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		}
		return err
	}
}

func invalid(msg string) error  { return web.Err(http.StatusUnprocessableEntity, "invalid", msg) }
func conflict(msg string) error { return web.Err(http.StatusConflict, "conflict", msg) }

func pathID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		return uuid.Nil, web.ErrNotFound
	}
	return id, nil
}
