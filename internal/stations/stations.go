// Package stations plays endless radio from a starting point: a track, an
// artist, a release or a genre. Tracks are chosen by the genres they share
// with the starting point, steered by the listener's thumbs up and down, with
// some variety so new artists are heard. Listener-behaviour matching
// ("members who play this also play that") is not built yet; this package
// collects the thumbs it will need and reports how much data there is.
package stations

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/catalog"
	"github.com/danotchuuy/radio/internal/stations/store"
	"github.com/danotchuuy/radio/internal/web"
)

const (
	batchSize       = 20
	maxExclude      = 500
	maxPerArtist    = 3             // in one batch
	keepApart       = 20            // a station that runs out may replay tracks, but none of the last 20 queued
	discoverySlots  = 3             // "something different" picks per batch, when the seed has genres
	recentlyPlayed  = 6 * time.Hour // left out of the listener's stations
	dataWindow      = 90 * 24 * time.Hour
	minListenersFor = 20 // distinct members before a track counts as having enough listeners
)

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
	mux.Handle("POST /api/stations/next", m.logged(m.next))
	mux.Handle("PUT /api/me/ratings/{trackId}", web.RequireUser(m.logged(m.rate)))
	mux.Handle("GET /api/me/ratings", web.RequireUser(m.logged(m.ratings)))
	mux.Handle("GET /api/admin/stations/data", web.RequireAdmin(m.logged(m.behaviourData)))
}

// ForgetUser deletes a deleted account's thumbs.
func (m *Module) ForgetUser(ctx context.Context, userID uuid.UUID) error {
	return m.q.ForgetUserRatings(ctx, userID)
}

// --- the station -----------------------------------------------------------------

type seedJSON struct {
	Kind   string   `json:"kind"` // track, artist, release or genre
	ID     string   `json:"id"`   // track or release id, artist slug, genre id
	Title  string   `json:"title"`
	Genres []string `json:"genres"`
}

// Reason says why a track was chosen, for the listener.
type Reason struct {
	// "seed" (where the station started), "shared_genres", "liked" (the
	// listener gave it a thumbs up) or "discovery" (something different, or
	// the catalogue ran out of close matches).
	Kind   string   `json:"kind"`
	Genres []string `json:"genres,omitempty"` // the genres it shares, for shared_genres
}

type itemJSON struct {
	Track  catalog.Track `json:"track"`
	Reason Reason        `json:"reason"`
}

type seed struct {
	json     seedJSON
	trackID  *uuid.UUID // a track seed plays first
	artistID uuid.UUID
}

func (m *Module) seedOf(ctx context.Context, kind, id string) (*seed, error) {
	switch kind {
	case "track":
		tid, err := uuid.Parse(id)
		if err != nil {
			return nil, web.ErrNotFound
		}
		t, err := m.q.SeedTrack(ctx, tid)
		if err != nil {
			return nil, err
		}
		return &seed{json: seedJSON{Kind: kind, ID: id, Title: t.Title, Genres: t.Genres}, trackID: &t.ID, artistID: t.ArtistID}, nil
	case "release":
		rid, err := uuid.Parse(id)
		if err != nil {
			return nil, web.ErrNotFound
		}
		r, err := m.q.SeedRelease(ctx, rid)
		if err != nil {
			return nil, err
		}
		return &seed{json: seedJSON{Kind: kind, ID: id, Title: r.Title, Genres: r.Genres}, artistID: r.ArtistID}, nil
	case "artist":
		a, err := m.q.SeedArtist(ctx, id)
		if err != nil {
			return nil, err
		}
		g := a.Genres
		if len(g) > 3 {
			g = g[:3]
		}
		return &seed{json: seedJSON{Kind: kind, ID: id, Title: a.Name, Genres: g}, artistID: a.ID}, nil
	case "genre":
		name, ok := catalog.GenreName(id)
		if !ok {
			return nil, web.ErrNotFound
		}
		return &seed{json: seedJSON{Kind: kind, ID: id, Title: name, Genres: []string{id}}}, nil
	}
	return nil, web.Err(http.StatusUnprocessableEntity, "invalid", "seed must be track:, artist:, release: or genre: followed by an id.")
}

// POST /api/stations/next {seed: "kind:id", exclude: [track ids]}
//
// The next batch of a station. The client sends what it has already queued
// in exclude; the first batch of a track station starts with that track.
func (m *Module) next(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		Seed    string      `json:"seed"`
		Exclude []uuid.UUID `json:"exclude"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Exclude) > maxExclude {
		in.Exclude = in.Exclude[len(in.Exclude)-maxExclude:]
	}
	kind, id, _ := strings.Cut(in.Seed, ":")
	s, err := m.seedOf(ctx, kind, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	ident := web.IdentityFrom(ctx)
	var user *uuid.UUID
	if ident.UserID != uuid.Nil {
		user = &ident.UserID
	}
	exclude := append([]uuid.UUID{}, in.Exclude...)
	if exclude == nil {
		exclude = []uuid.UUID{}
	}
	first := len(in.Exclude) == 0
	p := store.CandidatesParams{SeedGenres: s.json.Genres, UserID: user, Exclude: exclude, RecentSince: m.now().Add(-recentlyPlayed)}
	if first {
		p.SeedTrack = s.trackID
	}
	rows, err := m.q.Candidates(ctx, p)
	if err != nil {
		return err
	}
	// A small catalogue runs out: rather than stop, let recent plays back in,
	// then anything but the last few tracks queued.
	if len(rows) < batchSize {
		p.RecentSince = m.now()
		if rows, err = m.widen(ctx, rows, p); err != nil {
			return err
		}
	}
	if len(rows) < batchSize && len(exclude) > keepApart {
		p.Exclude = exclude[len(exclude)-keepApart:]
		if rows, err = m.widen(ctx, rows, p); err != nil {
			return err
		}
	}
	picks := pick(rows, s, first, len(s.json.Genres) > 0)
	out := make([]itemJSON, 0, len(picks))
	for _, p := range picks {
		out = append(out, itemJSON{Track: m.track(p.row), Reason: p.reason})
	}
	if s.json.Genres == nil {
		s.json.Genres = []string{}
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"seed": s.json, "items": out})
	return nil
}

// widen adds the candidates p finds to rows, after them and without repeats.
func (m *Module) widen(ctx context.Context, rows []store.CandidatesRow, p store.CandidatesParams) ([]store.CandidatesRow, error) {
	more, err := m.q.Candidates(ctx, p)
	if err != nil {
		return nil, err
	}
	have := make(map[uuid.UUID]bool, len(rows))
	for _, r := range rows {
		have[r.ID] = true
	}
	for _, r := range more {
		if !have[r.ID] {
			rows = append(rows, r)
		}
	}
	return rows, nil
}

type picked struct {
	row    store.CandidatesRow
	reason Reason
}

// pick chooses a batch from candidates ordered best first: the seed track
// first on a track station's first batch, no artist twice in a row, at most
// maxPerArtist from one artist, and a few tracks sharing no genre with the
// seed so the station doesn't only play the same corner of the catalogue.
// When close matches run out it widens to anything public.
func pick(rows []store.CandidatesRow, s *seed, first, hasGenres bool) []picked {
	out := make([]picked, 0, batchSize)
	used := map[uuid.UUID]bool{}
	perArtist := map[uuid.UUID]int{}
	var lastArtist uuid.UUID
	add := func(r store.CandidatesRow, reason Reason) {
		out = append(out, picked{r, reason})
		used[r.ID] = true
		perArtist[r.ArtistID]++
		lastArtist = r.ArtistID
	}
	if first && s.trackID != nil {
		for _, r := range rows {
			if r.ID == *s.trackID {
				add(r, Reason{Kind: "seed"})
				break
			}
		}
	}
	fits := func(r store.CandidatesRow, strict bool) bool {
		if used[r.ID] || (len(out) > 0 && r.ArtistID == lastArtist) {
			return false
		}
		return !strict || perArtist[r.ArtistID] < maxPerArtist
	}
	reasonOf := func(r store.CandidatesRow) Reason {
		switch {
		case r.Shared > 0:
			return Reason{Kind: "shared_genres", Genres: sharedGenres(r.Genres, s.json.Genres)}
		case r.Liked:
			return Reason{Kind: "liked"}
		default:
			return Reason{Kind: "discovery"}
		}
	}
	// Close matches, leaving room for discovery picks.
	closeSlots := batchSize
	if hasGenres {
		closeSlots = batchSize - discoverySlots
	}
	for _, r := range rows {
		if len(out) >= closeSlots {
			break
		}
		if (r.Shared > 0 || !hasGenres || r.Liked) && fits(r, true) {
			add(r, reasonOf(r))
		}
	}
	// Then anything else: discovery picks, or the station widening when the
	// catalogue has too few close matches. Strict rules first, then relaxed.
	for _, strict := range []bool{true, false} {
		// Repeat while it helps: a track skipped because its artist just
		// played may fit after another artist's.
		for progress := true; progress && len(out) < batchSize; {
			progress = false
			for _, r := range rows {
				if len(out) >= batchSize {
					break
				}
				if fits(r, strict) {
					add(r, reasonOf(r))
					progress = true
				}
			}
		}
	}
	return out
}

func sharedGenres(have, seed []string) []string {
	out := []string{}
	for _, g := range have {
		for _, s := range seed {
			if g == s {
				out = append(out, g)
				break
			}
		}
	}
	return out
}

func (m *Module) track(t store.CandidatesRow) catalog.Track {
	return m.urls.Track(catalog.TrackFields{
		ID: t.ID, ReleaseID: t.ReleaseID, Title: t.Title, Position: t.Position, DurationMs: t.DurationMs,
		Credits: t.Credits, Status: t.Status, PreviewKey: t.PreviewKey,
		ArtworkKey: t.ArtworkKey, TrackArtworkKey: t.TrackArtworkKey, HasLyrics: t.HasLyrics,
		ArtworkColor: t.ArtworkColor, TrackArtworkColor: t.TrackArtworkColor,
	}, m.urls.Artist(t.ArtistID, t.ArtistSlug, t.ArtistName, t.ArtistImageKey))
}

// --- thumbs ----------------------------------------------------------------------

// PUT /api/me/ratings/{trackId} {rating: 1 | -1 | 0}; 0 clears it.
func (m *Module) rate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	user := web.IdentityFrom(ctx).UserID
	trackID, err := uuid.Parse(r.PathValue("trackId"))
	if err != nil {
		return web.ErrNotFound
	}
	var in struct {
		Rating int16 `json:"rating"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	switch in.Rating {
	case 0:
		if err := m.q.ClearRating(ctx, store.ClearRatingParams{UserID: user, TrackID: trackID}); err != nil {
			return err
		}
	case 1, -1:
		ok, err := m.q.TrackPublic(ctx, trackID)
		if err != nil {
			return err
		}
		if !ok {
			return web.ErrNotFound
		}
		if err := m.q.SetRating(ctx, store.SetRatingParams{UserID: user, TrackID: trackID, Rating: in.Rating}); err != nil {
			return err
		}
	default:
		return web.Err(http.StatusUnprocessableEntity, "invalid", "rating must be 1, -1 or 0.")
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// GET /api/me/ratings?ids=a,b,c → {ratings: {trackId: 1 | -1}} for up to 100 tracks.
func (m *Module) ratings(w http.ResponseWriter, r *http.Request) error {
	var ids []uuid.UUID
	for _, s := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if s == "" {
			continue
		}
		id, err := uuid.Parse(s)
		if err != nil {
			return web.Err(http.StatusUnprocessableEntity, "invalid", "ids must be track ids separated by commas.")
		}
		ids = append(ids, id)
	}
	if len(ids) > 100 {
		return web.Err(http.StatusUnprocessableEntity, "invalid", "Ask for at most 100 tracks at once.")
	}
	out := map[string]int16{}
	if len(ids) > 0 {
		rows, err := m.q.Ratings(r.Context(), store.RatingsParams{UserID: web.IdentityFrom(r.Context()).UserID, TrackIds: ids})
		if err != nil {
			return err
		}
		for _, x := range rows {
			out[x.TrackID.String()] = x.Rating
		}
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"ratings": out})
	return nil
}

// --- admin -------------------------------------------------------------------------

// GET /api/admin/stations/data: how much listening data the last 90 days
// hold, so the site owner can judge when listener-behaviour matching would
// have enough to work with.
func (m *Module) behaviourData(w http.ResponseWriter, r *http.Request) error {
	d, err := m.q.BehaviourData(r.Context(), store.BehaviourDataParams{Since: m.now().Add(-dataWindow), MinListeners: minListenersFor})
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{
		"days": int(dataWindow / (24 * time.Hour)), "members": d.Members, "plays": d.Plays, "skips": d.Skips,
		"ratings": d.Ratings, "tracksWithListeners": d.TracksWithListeners, "minListeners": minListenersFor,
		"behaviourMatching": false,
	})
	return nil
}

func (m *Module) logged(h web.HandlerFunc) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		err := h(w, r)
		var we *web.Error
		if err != nil && !errors.As(err, &we) && m.d.Log != nil {
			m.d.Log.ErrorContext(r.Context(), "stations request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		}
		return err
	}
}
