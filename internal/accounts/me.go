package accounts

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/web"
)

const maxDisplayNameLen = 80

type membershipJSON struct {
	Status            string     `json:"status"`
	Active            bool       `json:"active"`
	CurrentPeriodEnd  *time.Time `json:"currentPeriodEnd"`
	CancelAtPeriodEnd bool       `json:"cancelAtPeriodEnd"`
}

type userJSON struct {
	ID          uuid.UUID       `json:"id"`
	Email       string          `json:"email"`
	DisplayName string          `json:"displayName"`
	IsAdmin     bool            `json:"isAdmin"`
	ArtistID    *uuid.UUID      `json:"artistId"`
	Membership  *membershipJSON `json:"membership"`
	FreshUntil  *time.Time      `json:"freshUntil"`
	Twitch      *twitchMeJSON   `json:"twitch"`
	Patreon     *patreonMeJSON  `json:"patreon"`
}

// patreonMeJSON is present when a Patreon account is linked.
type patreonMeJSON struct {
	CanCheckMemberships bool `json:"canCheckMemberships"`
}

// twitchMeJSON is present when a Twitch account is linked.
type twitchMeJSON struct {
	CanCheckSubscriptions bool `json:"canCheckSubscriptions"`
}

type meJSON struct {
	User *userJSON `json:"user"`
}

// loadMe builds the Me body. confirmedAt is the session's last fresh
// confirmation (zero if none).
func (m *Module) loadMe(ctx context.Context, userID uuid.UUID, confirmedAt time.Time) (meJSON, error) {
	row, err := m.q.GetMe(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return meJSON{}, nil
	}
	if err != nil {
		return meJSON{}, err
	}
	now := m.now()
	u := &userJSON{
		ID:          row.ID,
		Email:       row.Email,
		DisplayName: row.DisplayName,
		IsAdmin:     row.IsAdmin,
		ArtistID:    row.ArtistID,
	}
	if row.MembershipStatus != nil {
		u.Membership = &membershipJSON{
			Status:            *row.MembershipStatus,
			Active:            memberActive(row.MembershipStatus, row.GraceUntil, now),
			CurrentPeriodEnd:  utcPtr(row.CurrentPeriodEnd),
			CancelAtPeriodEnd: row.CancelAtPeriodEnd != nil && *row.CancelAtPeriodEnd,
		}
	}
	if row.TwitchLinked {
		u.Twitch = &twitchMeJSON{CanCheckSubscriptions: row.TwitchCanCheck}
	}
	if row.PatreonLinked {
		u.Patreon = &patreonMeJSON{CanCheckMemberships: row.PatreonCanCheck}
	}
	if !confirmedAt.IsZero() {
		if until := confirmedAt.Add(m.freshWindow()).UTC(); until.After(now) {
			u.FreshUntil = &until
		}
	}
	return meJSON{User: u}, nil
}

// callerMe is Me for whoever sent the request.
func (m *Module) callerMe(ctx context.Context) (meJSON, error) {
	id := web.IdentityFrom(ctx)
	if !id.SignedIn() {
		return meJSON{}, nil
	}
	return m.loadMe(ctx, id.UserID, id.ConfirmedAt)
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func normalizeEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > 254 {
		return "", false
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || a.Name != "" {
		return "", false
	}
	at := strings.LastIndexByte(s, '@')
	if at < 1 || !strings.Contains(s[at+1:], ".") {
		return "", false
	}
	return s, true
}

// cleanText trims s and rejects control characters and over-long values.
func cleanText(s string, maxRunes int, allowNewlines bool) (string, bool) {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxRunes {
		return "", false
	}
	for _, r := range s {
		if allowNewlines && (r == '\n' || r == '\r' || r == '\t') {
			continue
		}
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return s, true
}

func (m *Module) getMe(w http.ResponseWriter, r *http.Request) error {
	me, err := m.callerMe(r.Context())
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	web.WriteJSON(w, http.StatusOK, me)
	return nil
}

func (m *Module) patchMe(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	var in struct {
		DisplayName *string `json:"displayName"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.DisplayName != nil {
		name, ok := cleanText(*in.DisplayName, maxDisplayNameLen, false)
		if !ok || name == "" {
			return invalid("Enter a display name of at most " + strconv.Itoa(maxDisplayNameLen) + " characters.")
		}
		if err := m.q.UpdateDisplayName(r.Context(), store.UpdateDisplayNameParams{ID: id.UserID, DisplayName: name}); err != nil {
			return err
		}
	}
	me, err := m.callerMe(r.Context())
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, me)
	return nil
}

// deleteMe soft-deletes the account: personal fields are scrubbed, every
// session, sign-in identity and emailed link goes, while the user row (and so
// every ledger row pointing at it) stays.
func (m *Module) deleteMe(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	ctx := r.Context()
	if m.deletionHook != nil {
		if err := m.deletionHook(ctx, id.UserID); err != nil {
			return err
		}
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	email, err := q.LockUser(ctx, id.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrUnauthenticated
	}
	if err != nil {
		return err
	}
	if err := q.DeleteUserLinks(ctx, store.DeleteUserLinksParams{UserID: &id.UserID, Email: email}); err != nil {
		return err
	}
	if err := q.DeleteUserSessions(ctx, id.UserID); err != nil {
		return err
	}
	if err := q.DeleteUserIdentities(ctx, id.UserID); err != nil {
		return err
	}
	if err := forgetTwitch(ctx, q, id.UserID); err != nil {
		return err
	}
	if err := forgetPatreon(ctx, q, id.UserID); err != nil {
		return err
	}
	// Apple requires its tokens to be revoked when the account is deleted.
	revoke, err := m.forgetApple(ctx, tx, q, id.UserID)
	if err != nil {
		return err
	}
	if _, err := q.SoftDeleteUser(ctx, id.UserID); err != nil {
		return err
	}
	err = audit.Write(ctx, tx, audit.Entry{
		ActorUserID: id.UserID,
		Actor:       "user",
		Action:      "account.delete",
		SubjectType: "user",
		SubjectID:   id.UserID.String(),
		Details:     map[string]any{"hadArtistProfile": id.IsArtist()},
	})
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	m.revokeNow(ctx, revoke)
	m.clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type identityJSON struct {
	Provider string    `json:"provider"`
	LinkedAt time.Time `json:"linkedAt"`
}

func (m *Module) listIdentities(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	rows, err := m.q.ListIdentities(r.Context(), id.UserID)
	if err != nil {
		return err
	}
	items := make([]identityJSON, 0, len(rows))
	for _, i := range rows {
		items = append(items, identityJSON{Provider: i.Provider, LinkedAt: i.LinkedAt.UTC()})
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

// deleteIdentity unlinks a sign-in method, never the last one. After 'email'
// is removed, a sign-in link request for the address sends a notice instead
// of a link, until the owner asks for a link while signed in (which links
// email again).
func (m *Module) deleteIdentity(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	ctx := r.Context()
	provider := r.PathValue("provider")
	switch provider {
	case "email", "google", "discord", "twitch", "patreon", "apple":
	default:
		return web.ErrNotFound
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	// The row lock keeps two removals from each seeing the other's identity.
	if _, err := q.LockUser(ctx, id.UserID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return web.ErrUnauthenticated
		}
		return err
	}
	rows, err := q.ListIdentities(ctx, id.UserID)
	if err != nil {
		return err
	}
	found, signIns := false, 0
	for _, i := range rows {
		found = found || i.Provider == provider
		if i.Provider != "patreon" { // linked for patron access, not for signing in
			signIns++
		}
	}
	if !found {
		return web.ErrNotFound
	}
	if provider != "patreon" && signIns <= 1 {
		return conflict("This is your only way to sign in. Link another one before removing it.")
	}
	if _, err := q.DeleteIdentity(ctx, store.DeleteIdentityParams{UserID: id.UserID, Provider: provider}); err != nil {
		return err
	}
	var revoke *AppleRevokeArgs
	switch provider {
	case "twitch":
		err = forgetTwitch(ctx, q, id.UserID)
	case "patreon":
		err = forgetPatreon(ctx, q, id.UserID)
	case "apple":
		revoke, err = m.forgetApple(ctx, tx, q, id.UserID)
	}
	if err != nil {
		return err
	}
	err = audit.Write(ctx, tx, audit.Entry{
		ActorUserID: id.UserID, Actor: "user", Action: "account.identity.remove",
		SubjectType: "user", SubjectID: id.UserID.String(),
		Details: map[string]any{"provider": provider},
	})
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	m.revokeNow(ctx, revoke)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
