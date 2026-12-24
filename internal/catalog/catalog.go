// Package catalog serves artists' public pages and lets an artist manage
// their own releases and tracks.
//
// It creates tracks as pending_upload and never changes tracks.status again:
// the media package publishes a track and moderation takes it down.
package catalog

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/catalog/store"
	"github.com/danotchuuy/radio/internal/web"
)

type Module struct {
	d    *app.Deps
	q    *store.Queries
	urls URLs
	// Called after an artist saves a track's lyrics; nil does nothing.
	lyricsSaved func(ctx context.Context, trackID uuid.UUID) error
}

// SetLyricsSavedHook is called after an artist saves a track's lyrics
// (internal/media forgets the lyrics it found in the upload's tags, which
// saving confirms). Call before serving.
func (m *Module) SetLyricsSavedHook(f func(ctx context.Context, trackID uuid.UUID) error) {
	m.lyricsSaved = f
}

func New(d *app.Deps) *Module {
	return &Module{d: d, q: store.New(d.Pool), urls: URLs{Base: d.Cfg.MediaBaseURL}}
}

func (m *Module) Workers(*river.Workers)         {}
func (m *Module) Periodic() []*river.PeriodicJob { return nil }

func (m *Module) Routes(mux *http.ServeMux) {
	pub := func(h web.HandlerFunc) http.Handler { return m.logged(h) }
	artist := func(h web.HandlerFunc) http.Handler { return web.RequireArtist(m.logged(h)) }

	mux.Handle("GET /api/artists", pub(m.listArtists))
	mux.Handle("GET /api/artists/{slug}", pub(m.artistPage))
	mux.Handle("GET /api/releases/{id}", pub(m.getRelease))
	mux.Handle("GET /api/tracks/{id}", pub(m.getTrack))
	mux.Handle("GET /api/tracks/{id}/lyrics", pub(m.getLyrics))
	mux.Handle("GET /api/browse/recent", pub(m.recentReleases))
	mux.Handle("GET /api/search", pub(m.search))
	mux.Handle("GET /api/genres", pub(m.listGenres))

	mux.Handle("GET /api/artist/releases", artist(m.ownReleases))
	mux.Handle("POST /api/artist/releases", artist(m.createRelease))
	mux.Handle("PATCH /api/artist/releases/{id}", artist(m.updateRelease))
	mux.Handle("DELETE /api/artist/releases/{id}", web.RequireArtist(web.RequireFresh(m.logged(m.deleteRelease))))
	mux.Handle("GET /api/artist/tracks", artist(m.ownTracks))
	mux.Handle("GET /api/artist/tracks/{id}", artist(m.getOwnTrack))
	mux.Handle("POST /api/artist/tracks", artist(m.createTrack))
	mux.Handle("PATCH /api/artist/tracks/{id}", artist(m.updateTrack))
	mux.Handle("DELETE /api/artist/tracks/{id}", artist(m.deleteTrack))
	mux.Handle("POST /api/artist/tracks/{id}/single", artist(m.releaseAsSingle))
	mux.Handle("GET /api/artist/tracks/{id}/lyrics", artist(m.getOwnLyrics))
	mux.Handle("PUT /api/artist/tracks/{id}/lyrics", artist(m.putLyrics))
	mux.Handle("DELETE /api/artist/tracks/{id}/lyrics", artist(m.deleteLyrics))
}

// logged records errors that will reach the client as a bare 500.
func (m *Module) logged(h web.HandlerFunc) http.Handler {
	return web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		err := h(w, r)
		var we *web.Error
		if err != nil && !errors.As(err, &we) && m.d.Log != nil {
			m.d.Log.ErrorContext(r.Context(), "catalog request failed",
				"method", r.Method, "path", r.URL.Path, "err", err)
		}
		return err
	})
}

func invalid(msg string) error  { return web.Err(http.StatusUnprocessableEntity, "invalid", msg) }
func conflict(msg string) error { return web.Err(http.StatusConflict, "conflict", msg) }

// pathID reads a UUID path value; anything else cannot name a row.
func pathID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		return uuid.Nil, web.ErrNotFound
	}
	return id, nil
}

func dateString(d pgtype.Date) *string {
	if !d.Valid {
		return nil
	}
	s := d.Time.Format("2006-01-02")
	return &s
}

// releaseFilter selects what loadReleases returns.
type releaseFilter struct {
	artistID   *uuid.UUID
	releaseID  *uuid.UUID
	releaseIDs []uuid.UUID // when set, only these
	genre      *string
	publicOnly bool // hide suspended artists, releases without a live track, and non-live tracks
	cursor     *Cursor
	limit      int
}

// loadReleases returns up to limit releases, newest first, with their tracks,
// and the cursor of the following page ("" on the last one).
func (m *Module) loadReleases(ctx context.Context, f releaseFilter) ([]Release, string, error) {
	p := store.ListReleasesParams{
		ArtistID: f.artistID, ReleaseID: f.releaseID, PublicOnly: f.publicOnly,
		HasIds: f.releaseIDs != nil, ReleaseIds: f.releaseIDs, Genre: f.genre,
		MaxRows: int32(f.limit + 1),
	}
	if f.cursor != nil {
		t, err := f.cursor.Time()
		if err != nil {
			return nil, "", err
		}
		p.HasCursor, p.BeforeTime, p.BeforeID = true, t, f.cursor.ID
	}
	rows, err := m.q.ListReleases(ctx, p)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > f.limit {
		rows = rows[:f.limit]
		last := rows[len(rows)-1]
		next = TimeCursor(last.OutAt, last.ID)
	}

	out := make([]Release, len(rows))
	index := make(map[uuid.UUID]int, len(rows))
	artwork := make(map[uuid.UUID]*string, len(rows))
	colors := make(map[uuid.UUID]*string, len(rows))
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		out[i] = Release{
			ID: r.ID, Artist: m.urls.Artist(r.ArtistID, r.ArtistSlug, r.ArtistName, r.ArtistImageKey),
			Title: r.Title, Kind: r.Kind, ArtworkURL: m.urls.Art(r.ArtworkKey),
			ArtworkColor: ArtColor(r.ArtworkKey, r.ArtworkColor),
			ReleaseDate:  dateString(r.ReleaseDate), Tracks: []Track{}, TwitchTier: r.TwitchTier,
			PatreonMinCents: r.PatreonMinCents, Genres: nonNil(r.Genres), PublishAt: future(r.PublishAt),
			UPC: r.Upc,
		}
		index[r.ID], artwork[r.ID], colors[r.ID], ids[i] = i, r.ArtworkKey, r.ArtworkColor, r.ID
	}
	if len(ids) == 0 {
		return out, next, nil
	}
	tracks, err := m.q.ListTracksForReleases(ctx, store.ListTracksForReleasesParams{
		ReleaseIds: ids, LiveOnly: f.publicOnly,
	})
	if err != nil {
		return nil, "", err
	}
	for _, t := range tracks {
		i := index[*t.ReleaseID]
		out[i].Tracks = append(out[i].Tracks, m.urls.Track(TrackFields{
			ID: t.ID, ReleaseID: t.ReleaseID, Title: t.Title, Position: t.Position,
			DurationMs: t.DurationMs, Credits: t.Credits, Status: t.Status,
			PreviewKey: t.PreviewKey, ArtworkKey: artwork[*t.ReleaseID], TrackArtworkKey: t.TrackArtworkKey,
			ArtworkColor: colors[*t.ReleaseID], TrackArtworkColor: t.TrackArtworkColor,
			HasLyrics: t.HasLyrics, ISRC: t.Isrc,
		}, out[i].Artist))
	}
	return out, next, nil
}

// loadTracks returns an artist's tracks, newest first: all of them, or only
// the live ones that are not in a release.
func (m *Module) loadTracks(ctx context.Context, artistID uuid.UUID, standaloneLiveOnly bool, cur *Cursor, limit int) ([]Track, string, error) {
	p := store.ListTracksParams{ArtistID: artistID, StandaloneLiveOnly: standaloneLiveOnly, MaxRows: int32(limit + 1)}
	if cur != nil {
		t, err := cur.Time()
		if err != nil {
			return nil, "", err
		}
		p.HasCursor, p.BeforeTime, p.BeforeID = true, t, cur.ID
	}
	rows, err := m.q.ListTracks(ctx, p)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = TimeCursor(last.CreatedAt, last.ID)
	}
	out := make([]Track, len(rows))
	for i, t := range rows {
		out[i] = m.urls.Track(TrackFields{
			ID: t.ID, ReleaseID: t.ReleaseID, Title: t.Title, Position: t.Position,
			DurationMs: t.DurationMs, Credits: t.Credits, Status: t.Status,
			PreviewKey: t.PreviewKey, ArtworkKey: t.ArtworkKey, TrackArtworkKey: t.TrackArtworkKey,
			ArtworkColor: t.ArtworkColor, TrackArtworkColor: t.TrackArtworkColor,
			HasLyrics: t.HasLyrics, ISRC: t.Isrc,
		}, m.urls.Artist(t.ArtistID, t.ArtistSlug, t.ArtistName, t.ArtistImageKey))
	}
	return out, next, nil
}

func (m *Module) oneRelease(ctx context.Context, id uuid.UUID, artistID *uuid.UUID, publicOnly bool) (Release, error) {
	rs, _, err := m.loadReleases(ctx, releaseFilter{releaseID: &id, artistID: artistID, publicOnly: publicOnly, limit: 1})
	if err != nil {
		return Release{}, err
	}
	if len(rs) == 0 {
		return Release{}, web.ErrNotFound
	}
	return rs[0], nil
}

func trackFromRow(u URLs, t store.GetTrackRow) Track {
	return u.Track(TrackFields{
		ID: t.ID, ReleaseID: t.ReleaseID, Title: t.Title, Position: t.Position,
		DurationMs: t.DurationMs, Credits: t.Credits, Status: t.Status,
		PreviewKey: t.PreviewKey, ArtworkKey: t.ArtworkKey, TrackArtworkKey: t.TrackArtworkKey,
		ArtworkColor: t.ArtworkColor, TrackArtworkColor: t.TrackArtworkColor,
		HasLyrics: t.HasLyrics, ISRC: t.Isrc,
	}, u.Artist(t.ArtistID, t.ArtistSlug, t.ArtistName, t.ArtistImageKey))
}

// Public routes ---------------------------------------------------------------

func (m *Module) listArtists(w http.ResponseWriter, r *http.Request) error {
	limit, cur, err := ParsePage(r)
	if err != nil {
		return err
	}
	p := store.ListArtistsParams{MaxRows: int32(limit + 1)}
	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		if len(q) > 100 {
			q = q[:100]
		}
		p.Pattern = "%" + likeEscaper.Replace(strings.ToValidUTF8(q, "")) + "%"
	}
	if cur != nil {
		p.HasCursor, p.AfterName, p.AfterID = true, cur.Key, cur.ID
	}
	rows, err := m.q.ListArtists(r.Context(), p)
	if err != nil {
		return err
	}
	out := List[ArtistCard]{Items: []ArtistCard{}}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		out.Next = EncodeCursor(last.SortName, last.ID)
	}
	for _, a := range rows {
		out.Items = append(out.Items, m.urls.Artist(a.ID, a.Slug, a.Name, a.ImageKey))
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// maxPageReleases bounds the releases, and the standalone tracks, of an
// artist page, which is not paginated.
const maxPageReleases = 200

func (m *Module) artistPage(w http.ResponseWriter, r *http.Request) error {
	a, err := m.q.GetArtistBySlug(r.Context(), r.PathValue("slug"))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && a.SuspendedAt != nil) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	releases, _, err := m.loadReleases(r.Context(), releaseFilter{artistID: &a.ID, publicOnly: true, limit: maxPageReleases})
	if err != nil {
		return err
	}
	tracks, _, err := m.loadTracks(r.Context(), a.ID, true, nil, maxPageReleases)
	if err != nil {
		return err
	}
	rows, err := m.q.ListUpcomingReleases(r.Context(), a.ID)
	if err != nil {
		return err
	}
	upcoming := []Upcoming{}
	for _, u := range rows {
		upcoming = append(upcoming, Upcoming{ID: u.ID, Title: u.Title, Kind: u.Kind, ArtworkURL: m.urls.Art(u.ArtworkKey), ArtworkColor: ArtColor(u.ArtworkKey, u.ArtworkColor), PublishAt: u.PublishAt.UTC()})
	}
	web.WriteJSON(w, http.StatusOK, ArtistPage{
		ArtistCard: m.urls.Artist(a.ID, a.Slug, a.Name, a.ImageKey),
		ImageColor: ArtColor(a.ImageKey, a.ImageColor),
		Bio:        a.Bio, Links: profileLinks(a.Links), Releases: releases, Tracks: tracks, Genres: artistGenres(releases),
		Upcoming: upcoming,
	})
	return nil
}

func (m *Module) getRelease(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	rel, err := m.oneRelease(r.Context(), id, nil, true)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, rel)
	return nil
}

func (m *Module) getTrack(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	t, err := m.q.GetTrack(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (t.Status != StatusLive || t.ArtistSuspendedAt != nil || !t.Released)) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, trackFromRow(m.urls, t))
	return nil
}

// GET /api/browse/recent?genre=
func (m *Module) recentReleases(w http.ResponseWriter, r *http.Request) error {
	f := releaseFilter{publicOnly: true}
	if g := r.URL.Query().Get("genre"); g != "" {
		if _, ok := genreIndex[g]; !ok {
			return invalid("Unknown genre.")
		}
		f.genre = &g
	}
	return m.writeReleaseList(w, r, f)
}

func (m *Module) writeReleaseList(w http.ResponseWriter, r *http.Request, f releaseFilter) error {
	var err error
	if f.limit, f.cursor, err = ParsePage(r); err != nil {
		return err
	}
	items, next, err := m.loadReleases(r.Context(), f)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, List[Release]{Items: items, Next: next})
	return nil
}
