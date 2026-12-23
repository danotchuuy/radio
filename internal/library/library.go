// Package library keeps each signed-in user's favorite tracks and playlists.
// Both are private to their owner. Tracks are read from the catalog's tables
// and shown only while the public can see them; a hidden track's rows are
// kept, so it comes back if the track does.
package library

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/catalog"
	"github.com/danotchuuy/radio/internal/library/store"
	"github.com/danotchuuy/radio/internal/web"
)

const (
	maxFavorites = 5000
	maxPlaylists = 200
	maxItems     = 1000
	maxNameLen   = 100
	maxCovers    = 4
	maxAddAtOnce = 500
)

type Module struct {
	d    *app.Deps
	q    *store.Queries
	urls catalog.URLs
}

func New(d *app.Deps) *Module {
	return &Module{d: d, q: store.New(d.Pool), urls: catalog.URLs{Base: d.Cfg.MediaBaseURL}}
}

func (m *Module) Workers(*river.Workers)         {}
func (m *Module) Periodic() []*river.PeriodicJob { return nil }

func (m *Module) Routes(mux *http.ServeMux) {
	user := func(h web.HandlerFunc) http.Handler { return web.RequireUser(m.logged(h)) }
	mux.Handle("GET /api/me/favorites", user(m.listFavorites))
	mux.Handle("GET /api/me/favorites/ids", user(m.favoriteIDs))
	mux.Handle("PUT /api/me/favorites/{trackId}", user(m.addFavorite))
	mux.Handle("DELETE /api/me/favorites/{trackId}", user(m.removeFavorite))
	mux.Handle("GET /api/me/playlists", user(m.listPlaylists))
	mux.Handle("POST /api/me/playlists", user(m.createPlaylist))
	mux.Handle("GET /api/me/playlists/{id}", user(m.getPlaylist))
	mux.Handle("PATCH /api/me/playlists/{id}", user(m.renamePlaylist))
	mux.Handle("DELETE /api/me/playlists/{id}", user(m.deletePlaylist))
	mux.Handle("POST /api/me/playlists/{id}/items", user(m.addItems))
	mux.Handle("DELETE /api/me/playlists/{id}/items/{itemId}", user(m.removeItem))
	mux.Handle("PUT /api/me/playlists/{id}/order", user(m.reorder))
}

// ForgetUser deletes a user's favorites and playlists. cmd/radio calls it
// when an account is deleted (users are soft-deleted, so nothing cascades).
func (m *Module) ForgetUser(ctx context.Context, userID uuid.UUID) error {
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	if err := q.DeleteUserFavorites(ctx, userID); err != nil {
		return err
	}
	if err := q.DeleteUserPlaylists(ctx, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (m *Module) logged(h web.HandlerFunc) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		err := h(w, r)
		var we *web.Error
		if err != nil && !errors.As(err, &we) && m.d.Log != nil {
			m.d.Log.ErrorContext(r.Context(), "library request failed", "method", r.Method, "path", r.URL.Path, "err", err)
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

func cleanName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > maxNameLen {
		return "", invalid("A name of 1 to 100 characters is required.")
	}
	return s, nil
}

// trackRow is what both track queries return.
type trackRow struct {
	ID                uuid.UUID
	ReleaseID         *uuid.UUID
	Title             string
	Position          int32
	DurationMs        int32
	Credits           []byte
	Status            string
	PreviewKey        *string
	ArtistID          uuid.UUID
	ArtistSlug        string
	ArtistName        string
	ArtistImageKey    *string
	ArtworkKey        *string
	TrackArtworkKey   *string
	ArtworkColor      *string
	TrackArtworkColor *string
	HasLyrics         bool
}

func favoriteRow(r store.ListFavoritesRow) trackRow {
	return trackRow{r.ID, r.ReleaseID, r.Title, r.Position, r.DurationMs, r.Credits, r.Status, r.PreviewKey,
		r.ArtistID, r.ArtistSlug, r.ArtistName, r.ArtistImageKey, r.ArtworkKey, r.TrackArtworkKey, r.ArtworkColor, r.TrackArtworkColor, r.HasLyrics}
}

func itemRow(r store.ListItemsRow) trackRow {
	return trackRow{r.ID, r.ReleaseID, r.Title, r.Position, r.DurationMs, r.Credits, r.Status, r.PreviewKey,
		r.ArtistID, r.ArtistSlug, r.ArtistName, r.ArtistImageKey, r.ArtworkKey, r.TrackArtworkKey, r.ArtworkColor, r.TrackArtworkColor, r.HasLyrics}
}

func (m *Module) track(t trackRow) catalog.Track {
	return m.urls.Track(catalog.TrackFields{
		ID: t.ID, ReleaseID: t.ReleaseID, Title: t.Title, Position: t.Position, DurationMs: t.DurationMs,
		Credits: t.Credits, Status: t.Status, PreviewKey: t.PreviewKey,
		ArtworkKey: t.ArtworkKey, TrackArtworkKey: t.TrackArtworkKey, HasLyrics: t.HasLyrics,
		ArtworkColor: t.ArtworkColor, TrackArtworkColor: t.TrackArtworkColor,
	}, m.urls.Artist(t.ArtistID, t.ArtistSlug, t.ArtistName, t.ArtistImageKey))
}

// Favorites ------------------------------------------------------------------

// GET /api/me/favorites
func (m *Module) listFavorites(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	limit, cur, err := catalog.ParsePage(r)
	if err != nil {
		return err
	}
	p := store.ListFavoritesParams{UserID: web.IdentityFrom(ctx).UserID, MaxRows: int32(limit + 1)}
	if cur != nil {
		if p.BeforeTime, err = cur.Time(); err != nil {
			return err
		}
		p.HasCursor, p.BeforeID = true, cur.ID
	}
	rows, err := m.q.ListFavorites(ctx, p)
	if err != nil {
		return err
	}
	out := catalog.List[catalog.Track]{Items: []catalog.Track{}}
	for i, row := range rows {
		if i == limit {
			last := rows[limit-1]
			out.Next = catalog.TimeCursor(last.FavoritedAt, last.ID)
			break
		}
		out.Items = append(out.Items, m.track(favoriteRow(row)))
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// GET /api/me/favorites/ids
func (m *Module) favoriteIDs(w http.ResponseWriter, r *http.Request) error {
	ids, err := m.q.FavoriteIDs(r.Context(), web.IdentityFrom(r.Context()).UserID)
	if err != nil {
		return err
	}
	if ids == nil {
		ids = []uuid.UUID{}
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"ids": ids})
	return nil
}

// PUT /api/me/favorites/{trackId}
func (m *Module) addFavorite(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	userID := web.IdentityFrom(ctx).UserID
	trackID, err := pathID(r, "trackId")
	if err != nil {
		return err
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	visible, err := q.TrackVisible(ctx, trackID)
	if err != nil {
		return err
	}
	if !visible {
		return web.ErrNotFound
	}
	// The lock serializes a user's own adds so the limit holds. Counting
	// after the insert lets an existing favorite through at the limit.
	if err := q.LockUser(ctx, userID); err != nil {
		return err
	}
	if err := q.AddFavorite(ctx, store.AddFavoriteParams{UserID: userID, TrackID: trackID}); err != nil {
		return err
	}
	n, err := q.CountFavorites(ctx, userID)
	if err != nil {
		return err
	}
	if n > maxFavorites {
		return conflict("You have 5,000 favorites, the most there can be. Remove some to add more.")
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// DELETE /api/me/favorites/{trackId}
func (m *Module) removeFavorite(w http.ResponseWriter, r *http.Request) error {
	trackID, err := pathID(r, "trackId")
	if err != nil {
		return err
	}
	err = m.q.RemoveFavorite(r.Context(), store.RemoveFavoriteParams{UserID: web.IdentityFrom(r.Context()).UserID, TrackID: trackID})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Playlists ------------------------------------------------------------------

type PlaylistSummary struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	TrackCount  int       `json:"trackCount"`
	DurationMs  int64     `json:"durationMs"`
	ArtworkURLs []string  `json:"artworkUrls"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type Item struct {
	ID    uuid.UUID     `json:"id"`
	Track catalog.Track `json:"track"`
}

type Playlist struct {
	PlaylistSummary
	Items []Item `json:"items"`
}

// summaries fills in counts, durations and covers.
func (m *Module) summaries(ctx context.Context, q *store.Queries, ps []PlaylistSummary) error {
	if len(ps) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(ps))
	for i, p := range ps {
		ids[i] = p.ID
	}
	stats, err := q.PlaylistStats(ctx, ids)
	if err != nil {
		return err
	}
	byID := map[uuid.UUID]store.PlaylistStatsRow{}
	for _, s := range stats {
		byID[s.PlaylistID] = s
	}
	for i := range ps {
		s := byID[ps[i].ID]
		ps[i].TrackCount, ps[i].DurationMs = int(s.TrackCount), s.DurationMs
		ps[i].ArtworkURLs = covers(m.urls, s.ArtworkKeys)
	}
	return nil
}

// covers returns up to maxCovers different artwork URLs, in order.
func covers(u catalog.URLs, keys []string) []string {
	out, seen := []string{}, map[string]bool{}
	for _, k := range keys {
		if len(out) == maxCovers {
			break
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		if url := u.Art(&k); url != nil {
			out = append(out, *url)
		}
	}
	return out
}

// GET /api/me/playlists
func (m *Module) listPlaylists(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	limit, cur, err := catalog.ParsePage(r)
	if err != nil {
		return err
	}
	p := store.ListPlaylistsParams{UserID: web.IdentityFrom(ctx).UserID, MaxRows: int32(limit + 1)}
	if cur != nil {
		if p.BeforeTime, err = cur.Time(); err != nil {
			return err
		}
		p.HasCursor, p.BeforeID = true, cur.ID
	}
	rows, err := m.q.ListPlaylists(ctx, p)
	if err != nil {
		return err
	}
	out := catalog.List[PlaylistSummary]{Items: []PlaylistSummary{}}
	for i, row := range rows {
		if i == limit {
			last := rows[limit-1]
			out.Next = catalog.TimeCursor(last.UpdatedAt, last.ID)
			break
		}
		out.Items = append(out.Items, PlaylistSummary{ID: row.ID, Name: row.Name, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt})
	}
	if err := m.summaries(ctx, m.q, out.Items); err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// writePlaylist answers with the whole playlist as the owner sees it.
func (m *Module) writePlaylist(ctx context.Context, w http.ResponseWriter, userID, id uuid.UUID) error {
	p, err := m.load(ctx, m.q, userID, id)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, p)
	return nil
}

func (m *Module) load(ctx context.Context, q *store.Queries, userID, id uuid.UUID) (Playlist, error) {
	row, err := q.GetPlaylist(ctx, store.GetPlaylistParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Playlist{}, web.ErrNotFound
	}
	if err != nil {
		return Playlist{}, err
	}
	p := Playlist{PlaylistSummary: PlaylistSummary{ID: row.ID, Name: row.Name, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}, Items: []Item{}}
	items, err := q.ListItems(ctx, id)
	if err != nil {
		return Playlist{}, err
	}
	var keys []string
	for _, it := range items {
		t := m.track(itemRow(it))
		p.Items = append(p.Items, Item{ID: it.ItemID, Track: t})
		p.DurationMs += int64(it.DurationMs)
		if k := it.TrackArtworkKey; k != nil {
			keys = append(keys, *k)
		} else if k := it.ArtworkKey; k != nil {
			keys = append(keys, *k)
		}
	}
	p.TrackCount, p.ArtworkURLs = len(p.Items), covers(m.urls, keys)
	return p, nil
}

// GET /api/me/playlists/{id}
func (m *Module) getPlaylist(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return m.writePlaylist(r.Context(), w, web.IdentityFrom(r.Context()).UserID, id)
}

// POST /api/me/playlists
func (m *Module) createPlaylist(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	userID := web.IdentityFrom(ctx).UserID
	var in struct {
		Name     string      `json:"name"`
		TrackIDs []uuid.UUID `json:"trackIds"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	name, err := cleanName(in.Name)
	if err != nil {
		return err
	}
	var id uuid.UUID
	err = m.inTx(ctx, func(q *store.Queries) error {
		if err := q.LockUser(ctx, userID); err != nil {
			return err
		}
		n, err := q.CountPlaylists(ctx, userID)
		if err != nil {
			return err
		}
		if n >= maxPlaylists {
			return conflict("You have 200 playlists, the most there can be. Delete one to make another.")
		}
		if id, err = q.InsertPlaylist(ctx, store.InsertPlaylistParams{UserID: userID, Name: name}); err != nil {
			return err
		}
		return appendTracks(ctx, q, id, in.TrackIDs)
	})
	if err != nil {
		return err
	}
	return m.writePlaylist(ctx, w, userID, id)
}

func (m *Module) inTx(ctx context.Context, f func(q *store.Queries) error) error {
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if err := f(m.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// owned locks the caller's playlist for a change, or answers 404.
func owned(ctx context.Context, q *store.Queries, r *http.Request) (uuid.UUID, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return uuid.Nil, err
	}
	_, err = q.LockPlaylist(ctx, store.LockPlaylistParams{ID: id, UserID: web.IdentityFrom(ctx).UserID})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, web.ErrNotFound
	}
	return id, err
}

// appendTracks adds tracks at the end, in order. Every one must be visible.
func appendTracks(ctx context.Context, q *store.Queries, playlistID uuid.UUID, trackIDs []uuid.UUID) error {
	if len(trackIDs) == 0 {
		return nil
	}
	if len(trackIDs) > maxAddAtOnce {
		return invalid("Add at most 500 tracks at a time.")
	}
	distinct := map[uuid.UUID]bool{}
	for _, id := range trackIDs {
		distinct[id] = true
	}
	ids := make([]uuid.UUID, 0, len(distinct))
	for id := range distinct {
		ids = append(ids, id)
	}
	n, err := q.CountVisibleTracks(ctx, ids)
	if err != nil {
		return err
	}
	if int(n) != len(ids) {
		return invalid("A track to add is not available.")
	}
	have, err := q.CountItems(ctx, playlistID)
	if err != nil {
		return err
	}
	if int(have)+len(trackIDs) > maxItems {
		return conflict("A playlist holds at most 1,000 tracks.")
	}
	pos, err := q.NextItemPosition(ctx, playlistID)
	if err != nil {
		return err
	}
	for i, id := range trackIDs {
		if err := q.InsertItem(ctx, store.InsertItemParams{PlaylistID: playlistID, TrackID: id, Position: pos + int32(i)}); err != nil {
			return err
		}
	}
	return nil
}

// PATCH /api/me/playlists/{id}
func (m *Module) renamePlaylist(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		Name string `json:"name"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	name, err := cleanName(in.Name)
	if err != nil {
		return err
	}
	var id uuid.UUID
	err = m.inTx(ctx, func(q *store.Queries) error {
		if id, err = owned(ctx, q, r); err != nil {
			return err
		}
		return q.RenamePlaylist(ctx, store.RenamePlaylistParams{ID: id, Name: name})
	})
	if err != nil {
		return err
	}
	return m.writePlaylist(ctx, w, web.IdentityFrom(ctx).UserID, id)
}

// DELETE /api/me/playlists/{id}
func (m *Module) deletePlaylist(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	n, err := m.q.DeletePlaylist(r.Context(), store.DeletePlaylistParams{ID: id, UserID: web.IdentityFrom(r.Context()).UserID})
	if err != nil {
		return err
	}
	if n == 0 {
		return web.ErrNotFound
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// POST /api/me/playlists/{id}/items
func (m *Module) addItems(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		TrackIDs []uuid.UUID `json:"trackIds"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.TrackIDs) == 0 {
		return invalid("trackIds must list at least one track.")
	}
	var id uuid.UUID
	err := m.inTx(ctx, func(q *store.Queries) error {
		var err error
		if id, err = owned(ctx, q, r); err != nil {
			return err
		}
		if err := appendTracks(ctx, q, id, in.TrackIDs); err != nil {
			return err
		}
		return q.TouchPlaylist(ctx, id)
	})
	if err != nil {
		return err
	}
	return m.writePlaylist(ctx, w, web.IdentityFrom(ctx).UserID, id)
}

// DELETE /api/me/playlists/{id}/items/{itemId}
func (m *Module) removeItem(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	itemID, err := pathID(r, "itemId")
	if err != nil {
		return err
	}
	var id uuid.UUID
	err = m.inTx(ctx, func(q *store.Queries) error {
		if id, err = owned(ctx, q, r); err != nil {
			return err
		}
		n, err := q.DeleteItem(ctx, store.DeleteItemParams{ID: itemID, PlaylistID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return web.ErrNotFound
		}
		return q.TouchPlaylist(ctx, id)
	})
	if err != nil {
		return err
	}
	return m.writePlaylist(ctx, w, web.IdentityFrom(ctx).UserID, id)
}

// PUT /api/me/playlists/{id}/order
//
// itemIds lists the shown items in their new order. Hidden items keep their
// place among themselves after the shown ones, so they return at the end.
func (m *Module) reorder(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		ItemIDs []uuid.UUID `json:"itemIds"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var id uuid.UUID
	err := m.inTx(ctx, func(q *store.Queries) error {
		var err error
		if id, err = owned(ctx, q, r); err != nil {
			return err
		}
		order, err := q.ItemOrder(ctx, id)
		if err != nil {
			return err
		}
		shown, hidden := map[uuid.UUID]bool{}, []uuid.UUID{}
		for _, o := range order {
			if o.Shown {
				shown[o.ID] = true
			} else {
				hidden = append(hidden, o.ID)
			}
		}
		if len(in.ItemIDs) != len(shown) {
			return invalid("itemIds must list every item in the playlist once.")
		}
		seen := map[uuid.UUID]bool{}
		for _, it := range in.ItemIDs {
			if !shown[it] || seen[it] {
				return invalid("itemIds must list every item in the playlist once.")
			}
			seen[it] = true
		}
		all := append(append([]uuid.UUID{}, in.ItemIDs...), hidden...)
		if err := q.SetItemPositions(ctx, store.SetItemPositionsParams{PlaylistID: id, Ids: all}); err != nil {
			return err
		}
		return q.TouchPlaylist(ctx, id)
	})
	if err != nil {
		return err
	}
	return m.writePlaylist(ctx, w, web.IdentityFrom(ctx).UserID, id)
}
