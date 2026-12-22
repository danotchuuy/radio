package moderation

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/moderation/store"
	"github.com/danotchuuy/radio/internal/web"
)

// The admin review page: one place that says what is waiting for a person,
// across packages, and the "new artists" queue, where an admin looks at an
// artist's music once it is out. Other packages report their counts through
// ReviewSources, wired by cmd/radio.

// ReviewSources count what other packages have waiting.
type ReviewSources struct {
	// Open fraud flags and payouts needing a person (internal/payouts).
	Payouts func(ctx context.Context) (flags, payouts int64, err error)
	// Uploads held by the duplicate check (internal/media).
	HeldUploads func(ctx context.Context) (int64, error)
}

// SetReviewSources wires the counts of the review page. Call before serving.
func (m *Module) SetReviewSources(s ReviewSources) { m.sources = s }

type reviewCounts struct {
	Takedowns   int64 `json:"takedowns"`   // notices not acted on
	Flags       int64 `json:"flags"`       // open fraud flags
	Payouts     int64 `json:"payouts"`     // payouts whose outcome is unknown
	HeldUploads int64 `json:"heldUploads"` // uploads held by the duplicate check
	NewArtists  int64 `json:"newArtists"`  // artists with music out that no admin has looked at
}

// GET /api/admin/review
func (m *Module) reviewOverview(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var out reviewCounts
	var err error
	if out.Takedowns, err = m.q.CountOpenTakedowns(ctx); err != nil {
		return err
	}
	if out.NewArtists, err = m.q.CountNewArtists(ctx); err != nil {
		return err
	}
	if m.sources.Payouts != nil {
		if out.Flags, out.Payouts, err = m.sources.Payouts(ctx); err != nil {
			return err
		}
	}
	if m.sources.HeldUploads != nil {
		if out.HeldUploads, err = m.sources.HeldUploads(ctx); err != nil {
			return err
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

type newArtistTrack struct {
	ID          uuid.UUID  `json:"id"`
	Title       string     `json:"title"`
	DurationMs  int32      `json:"durationMs"`
	PreviewURL  *string    `json:"previewUrl"`
	PublishedAt *time.Time `json:"publishedAt"`
}

type newArtist struct {
	ID          uuid.UUID        `json:"id"`
	Slug        string           `json:"slug"`
	Name        string           `json:"name"`
	JoinedAt    time.Time        `json:"joinedAt"`
	FirstLiveAt time.Time        `json:"firstLiveAt"`
	LiveTracks  int64            `json:"liveTracks"`
	Tracks      []newArtistTrack `json:"tracks"` // up to the first five
}

const newArtistTracksShown = 5

// GET /api/admin/new-artists
func (m *Module) listNewArtists(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rows, err := m.q.ListNewArtists(ctx)
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, len(rows))
	out := make([]newArtist, len(rows))
	index := map[uuid.UUID]int{}
	for i, a := range rows {
		ids[i] = a.ID
		index[a.ID] = i
		out[i] = newArtist{ID: a.ID, Slug: a.Slug, Name: a.Name, JoinedAt: a.CreatedAt.UTC(), FirstLiveAt: a.FirstLiveAt.UTC(), LiveTracks: a.LiveTracks, Tracks: []newArtistTrack{}}
	}
	if len(ids) > 0 {
		tracks, err := m.q.ListNewArtistTracks(ctx, ids)
		if err != nil {
			return err
		}
		for _, t := range tracks {
			a := &out[index[t.ArtistID]]
			if len(a.Tracks) >= newArtistTracksShown {
				continue
			}
			a.Tracks = append(a.Tracks, newArtistTrack{ID: t.ID, Title: t.Title, DurationMs: t.DurationMs,
				PreviewURL: m.urls.Preview(t.ID, "live", t.PreviewKey), PublishedAt: utcPtr(t.PublishedAt)})
		}
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// POST /api/admin/new-artists/{id}/reviewed {note?}: an admin has looked.
func (m *Module) markArtistReviewed(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	admin := web.IdentityFrom(ctx).UserID
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		Note string `json:"note"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > 500 {
		return invalid("Keep the note to 500 characters.")
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	n, err := q.InsertArtistReview(ctx, store.InsertArtistReviewParams{ArtistID: id, ReviewedBy: &admin, Note: note})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23503" {
		return web.ErrNotFound // no such artist
	}
	if err != nil {
		return err
	}
	if n == 0 {
		return conflict("This artist has already been reviewed.")
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: admin, Actor: "admin", Action: "artist.reviewed",
		SubjectType: "artist", SubjectID: id.String(), Details: map[string]any{"note": note},
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
