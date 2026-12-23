// Package moderation handles copyright takedown notices: public intake, admin
// review, the artist's counter-notice, and the repeat-infringer policy.
//
// Removing a track sets tracks.status to taken_down and adds a strike to its
// artist; at StrikeThreshold strikes the artist is suspended. Every admin
// action is written to the audit log in the transaction that makes it.
package moderation

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/catalog"
	"github.com/danotchuuy/radio/internal/moderation/store"
	"github.com/danotchuuy/radio/internal/web"
)

// StrikeThreshold is the number of removals at which an artist is suspended.
const StrikeThreshold = 3

const (
	statusReceived       = "received"
	statusRemoved        = "removed"
	statusRejected       = "rejected"
	statusCounterNoticed = "counter_noticed"
	statusRestored       = "restored"

	trackLive          = "live"
	trackTakenDown     = "taken_down"
	trackPendingUpload = "pending_upload"

	maxNameLen  = 200
	maxEmailLen = 320
	maxTextLen  = 20000
	maxNoteLen  = 2000
)

type Module struct {
	d       *app.Deps
	q       *store.Queries
	urls    catalog.URLs
	sources ReviewSources // counts from other packages for the review page

	// ClientIP names the caller for the intake rate limit. The default is the
	// host of r.RemoteAddr; behind a proxy, set it (before serving) to read
	// the address the proxy vouches for.
	ClientIP func(*http.Request) string
	// IntakeLimit notices are accepted per client per IntakeWindow.
	IntakeLimit  int
	IntakeWindow time.Duration

	mu   sync.Mutex
	seen map[string][]time.Time
	now  func() time.Time
}

func New(d *app.Deps) *Module {
	return &Module{
		d: d, q: store.New(d.Pool), urls: catalog.URLs{Base: d.Cfg.MediaBaseURL},
		ClientIP:     remoteHost,
		IntakeLimit:  5,
		IntakeWindow: time.Hour,
		seen:         map[string][]time.Time{},
		now:          time.Now,
	}
}

func (m *Module) Workers(*river.Workers)         {}
func (m *Module) Periodic() []*river.PeriodicJob { return nil }

func (m *Module) Routes(mux *http.ServeMux) {
	mux.Handle("POST /api/takedowns", m.logged(m.intake))
	mux.Handle("GET /api/admin/review", web.RequireAdmin(m.logged(m.reviewOverview)))
	mux.Handle("GET /api/admin/new-artists", web.RequireAdmin(m.logged(m.listNewArtists)))
	mux.Handle("POST /api/admin/new-artists/{id}/reviewed", web.RequireAdmin(m.logged(m.markArtistReviewed)))
	mux.Handle("GET /api/admin/takedowns", web.RequireAdmin(m.logged(m.adminList)))
	mux.Handle("POST /api/admin/takedowns/{id}/action", web.RequireAdmin(m.logged(m.adminAction)))
	mux.Handle("GET /api/artist/takedowns", web.RequireArtist(m.logged(m.artistList)))
	mux.Handle("POST /api/artist/takedowns/{id}/counter-notice", web.RequireArtist(m.logged(m.counterNotice)))
}

func (m *Module) logged(h web.HandlerFunc) http.Handler {
	return web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		err := h(w, r)
		var we *web.Error
		if err != nil && !errors.As(err, &we) && m.d.Log != nil {
			m.d.Log.ErrorContext(r.Context(), "moderation request failed",
				"method", r.Method, "path", r.URL.Path, "err", err)
		}
		return err
	})
}

func invalid(msg string) error { return web.Err(http.StatusUnprocessableEntity, "invalid", msg) }
func conflict(msg string) error {
	return web.Err(http.StatusConflict, "conflict", msg)
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// allow records one intake attempt by key and reports whether it is within
// the limit. State is per process and lost on restart, which is acceptable
// for a brake on notice floods.
func (m *Module) allow(key string) bool {
	now := m.now()
	cutoff := now.Add(-m.IntakeWindow)
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.seen) > 10000 { // bound memory: drop clients with nothing recent
		for k, ts := range m.seen {
			if len(ts) == 0 || !ts[len(ts)-1].After(cutoff) {
				delete(m.seen, k)
			}
		}
	}
	recent := m.seen[key][:0]
	for _, t := range m.seen[key] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	if len(recent) >= m.IntakeLimit {
		m.seen[key] = recent
		return false
	}
	m.seen[key] = append(recent, now)
	return true
}

// Views -----------------------------------------------------------------------

// Takedown is the docs/api.md shape. The claimant's email is never returned.
type Takedown struct {
	ID            uuid.UUID     `json:"id"`
	Track         catalog.Track `json:"track"`
	ClaimantName  string        `json:"claimantName"`
	NoticeText    string        `json:"noticeText"`
	ReceivedAt    time.Time     `json:"receivedAt"`
	Status        string        `json:"status"`
	ActionNote    string        `json:"actionNote"`
	CounterNotice *string       `json:"counterNotice"`
}

func (m *Module) view(r store.ListTakedownsRow) Takedown {
	return Takedown{
		ID: r.ID,
		Track: m.urls.Track(catalog.TrackFields{
			ID: r.TrackID, ReleaseID: r.ReleaseID, Title: r.Title, Position: r.Position,
			DurationMs: r.DurationMs, Credits: r.Credits, Status: r.TrackStatus,
			PreviewKey: r.PreviewKey, ArtworkKey: r.ArtworkKey, TrackArtworkKey: r.TrackArtworkKey,
			ArtworkColor: r.ArtworkColor, TrackArtworkColor: r.TrackArtworkColor,
		}, m.urls.Artist(r.ArtistID, r.ArtistSlug, r.ArtistName, r.ArtistImageKey)),
		ClaimantName: r.ClaimantName, NoticeText: r.NoticeText, ReceivedAt: r.ReceivedAt.UTC(),
		Status: r.Status, ActionNote: r.ActionNote, CounterNotice: r.CounterNotice,
	}
}

func (m *Module) one(ctx context.Context, id uuid.UUID) (Takedown, error) {
	rows, err := m.q.ListTakedowns(ctx, store.ListTakedownsParams{TakedownID: &id, MaxRows: 1})
	if err != nil {
		return Takedown{}, err
	}
	if len(rows) == 0 {
		return Takedown{}, web.ErrNotFound
	}
	return m.view(rows[0]), nil
}

func (m *Module) writeList(w http.ResponseWriter, r *http.Request, p store.ListTakedownsParams) error {
	limit, cur, err := catalog.ParsePage(r)
	if err != nil {
		return err
	}
	p.MaxRows = int32(limit + 1)
	if cur != nil {
		t, err := cur.Time()
		if err != nil {
			return err
		}
		p.HasCursor, p.BeforeTime, p.BeforeID = true, t, cur.ID
	}
	rows, err := m.q.ListTakedowns(r.Context(), p)
	if err != nil {
		return err
	}
	out := catalog.List[Takedown]{Items: []Takedown{}}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		out.Next = catalog.TimeCursor(last.ReceivedAt, last.ID)
	}
	for _, row := range rows {
		out.Items = append(out.Items, m.view(row))
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

func pathID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return uuid.Nil, web.ErrNotFound
	}
	return id, nil
}

func cleanText(s, field string, max int) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > max {
		return "", invalid(field + " is required and must not be too long.")
	}
	return s, nil
}

// Public intake ---------------------------------------------------------------

func (m *Module) intake(w http.ResponseWriter, r *http.Request) error {
	if !m.allow(m.ClientIP(r)) {
		return web.Err(http.StatusTooManyRequests, "rate_limited", "Too many notices from this address. Try again later.")
	}
	var in struct {
		TrackID        string `json:"trackId"`
		ClaimantName   string `json:"claimantName"`
		ClaimantEmail  string `json:"claimantEmail"`
		NoticeText     string `json:"noticeText"`
		SwornStatement bool   `json:"swornStatement"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	trackID, err := uuid.Parse(in.TrackID)
	if err != nil {
		return invalid("trackId is not valid.")
	}
	name, err := cleanText(in.ClaimantName, "claimantName", maxNameLen)
	if err != nil {
		return err
	}
	email := strings.TrimSpace(in.ClaimantEmail)
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email || len(email) > maxEmailLen {
		return invalid("claimantEmail is not a valid email address.")
	}
	text, err := cleanText(in.NoticeText, "noticeText", maxTextLen)
	if err != nil {
		return err
	}
	if !in.SwornStatement {
		return invalid("The sworn statement must be confirmed.")
	}
	exists, err := m.q.TrackExists(r.Context(), trackID)
	if err != nil {
		return err
	}
	if !exists {
		return invalid("trackId does not name a track.")
	}
	if _, err := m.q.InsertTakedown(r.Context(), store.InsertTakedownParams{
		TrackID: trackID, ClaimantName: name, ClaimantEmail: email, NoticeText: text,
	}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

// Admin -----------------------------------------------------------------------

func (m *Module) adminList(w http.ResponseWriter, r *http.Request) error {
	status := r.URL.Query().Get("status")
	switch status {
	case "", statusReceived, statusRemoved, statusRejected, statusCounterNoticed, statusRestored:
	default:
		return invalid("status is not a takedown status.")
	}
	return m.writeList(w, r, store.ListTakedownsParams{Status: status})
}

// adminAction applies remove, reject or restore.
//
//	remove:  received | rejected          -> removed   (track taken_down, strike)
//	reject:  received                     -> rejected
//	restore: removed | counter_noticed    -> restored  (track live again if it can play)
func (m *Module) adminAction(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	admin := web.IdentityFrom(ctx).UserID
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		Action string `json:"action"`
		Note   string `json:"note"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > maxNoteLen {
		return invalid("note is too long.")
	}
	switch in.Action {
	case "remove", "reject", "restore":
	default:
		return invalid("action must be remove, reject or restore.")
	}

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := m.q.WithTx(tx)

	// Lock order: takedown, track, artist.
	td, err := q.LockTakedown(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	track, err := q.LockTrack(ctx, td.TrackID)
	if err != nil {
		return err
	}
	details := map[string]any{
		"trackId": track.ID, "artistId": track.ArtistID, "note": note,
		"fromStatus": td.Status, "trackStatusBefore": track.Status,
	}

	var newStatus string
	switch in.Action {
	case "remove":
		if td.Status != statusReceived && td.Status != statusRejected {
			return conflict("This notice has already been acted on.")
		}
		newStatus = statusRemoved
		// One strike per track actually removed: a second notice against a
		// track that is already down does not count again.
		if track.Status != trackTakenDown {
			if err := q.SetTrackStatus(ctx, store.SetTrackStatusParams{ID: track.ID, Status: trackTakenDown}); err != nil {
				return err
			}
			before, err := q.LockArtist(ctx, track.ArtistID)
			if err != nil {
				return err
			}
			after, err := q.AddStrike(ctx, store.AddStrikeParams{ID: track.ArtistID, Threshold: StrikeThreshold})
			if err != nil {
				return err
			}
			details["strikes"] = after.Strikes
			if before.SuspendedAt == nil && after.SuspendedAt != nil {
				details["artistSuspended"] = true
				if err := audit.Write(ctx, tx, audit.Entry{
					ActorUserID: admin, Actor: "admin", Action: "artist.suspend",
					SubjectType: "artist", SubjectID: track.ArtistID.String(),
					Details: map[string]any{"reason": "repeat_infringer", "strikes": after.Strikes, "takedownId": id},
				}); err != nil {
					return err
				}
			}
		}
		details["trackStatusAfter"] = trackTakenDown
	case "reject":
		if td.Status != statusReceived {
			return conflict("Only a notice that has not been acted on can be rejected.")
		}
		newStatus = statusRejected
	case "restore":
		if td.Status != statusRemoved && td.Status != statusCounterNoticed {
			return conflict("Only a removed track can be restored.")
		}
		newStatus = statusRestored
		// Another upheld notice keeps the track down.
		others, err := q.CountOtherStandingTakedowns(ctx, store.CountOtherStandingTakedownsParams{TrackID: track.ID, ID: id})
		if err != nil {
			return err
		}
		after := track.Status
		if others == 0 && track.Status == trackTakenDown {
			// Live only if converted audio exists; otherwise the artist
			// has to upload again.
			after = trackPendingUpload
			if track.HlsPrefix != nil && *track.HlsPrefix != "" {
				after = trackLive
			}
			if err := q.SetTrackStatus(ctx, store.SetTrackStatusParams{ID: track.ID, Status: after}); err != nil {
				return err
			}
		}
		details["trackStatusAfter"] = after
	}

	if err := q.SetTakedownAction(ctx, store.SetTakedownActionParams{
		ID: id, Status: newStatus, ActionNote: note, ActionBy: &admin,
	}); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: admin, Actor: "admin", Action: "takedown." + in.Action,
		SubjectType: "takedown", SubjectID: id.String(), Details: details,
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	out, err := m.one(ctx, id)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// Artist ----------------------------------------------------------------------

func (m *Module) artistList(w http.ResponseWriter, r *http.Request) error {
	me := web.IdentityFrom(r.Context()).ArtistID
	return m.writeList(w, r, store.ListTakedownsParams{ArtistID: &me, HideWithdrawn: true})
}

// counterNotice records the artist's reply to a removal. It does not restore
// the track: an admin decides that.
func (m *Module) counterNotice(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	ident := web.IdentityFrom(ctx)
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	text, err := cleanText(in.Text, "text", maxTextLen)
	if err != nil {
		return err
	}

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := m.q.WithTx(tx)

	td, err := q.LockTakedown(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	track, err := q.LockTrack(ctx, td.TrackID)
	if err != nil {
		return err
	}
	if track.ArtistID != ident.ArtistID {
		return web.ErrNotFound
	}
	if td.Status != statusRemoved {
		return conflict("A counter-notice can only answer a removal that is in effect.")
	}
	if err := q.SetCounterNotice(ctx, store.SetCounterNoticeParams{ID: id, CounterNotice: &text}); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: ident.UserID, Actor: "user", Action: "takedown.counter_notice",
		SubjectType: "takedown", SubjectID: id.String(),
		Details: map[string]any{"trackId": track.ID, "artistId": track.ArtistID},
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	out, err := m.one(ctx, id)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}
