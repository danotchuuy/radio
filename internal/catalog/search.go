package catalog

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/danotchuuy/radio/internal/catalog/store"
	"github.com/danotchuuy/radio/internal/web"
)

const (
	minSearchRunes = 2
	maxSearchRunes = 100
	searchArtists  = 8
	searchReleases = 8
	searchTracks   = 20
)

// SearchResults is the answer to GET /api/search.
type SearchResults struct {
	Artists  []ArtistCard `json:"artists"`
	Releases []Release    `json:"releases"`
	Tracks   []Track      `json:"tracks"`
}

// GET /api/search?q=
//
// Artists, releases and tracks the public can see, best match first. A query
// shorter than two characters finds nothing rather than everything.
func (m *Module) search(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	out := SearchResults{Artists: []ArtistCard{}, Releases: []Release{}, Tracks: []Track{}}
	q := strings.Join(strings.Fields(strings.ToValidUTF8(r.URL.Query().Get("q"), "")), " ")
	if utf8.RuneCountInString(q) > maxSearchRunes {
		q = string([]rune(q)[:maxSearchRunes])
	}
	if utf8.RuneCountInString(q) < minSearchRunes {
		web.WriteJSON(w, http.StatusOK, out)
		return nil
	}
	pattern := likeEscaper.Replace(q)

	artists, err := m.q.SearchArtists(ctx, store.SearchArtistsParams{Q: q, Pattern: pattern, MaxRows: searchArtists})
	if err != nil {
		return err
	}
	for _, a := range artists {
		out.Artists = append(out.Artists, m.urls.Artist(a.ID, a.Slug, a.Name, a.ImageKey))
	}

	ids, err := m.q.SearchReleases(ctx, store.SearchReleasesParams{Q: q, Pattern: pattern, MaxRows: searchReleases})
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		rels, _, err := m.loadReleases(ctx, releaseFilter{releaseIDs: ids, publicOnly: true, limit: len(ids)})
		if err != nil {
			return err
		}
		byID := make(map[uuid.UUID]Release, len(rels))
		for _, rel := range rels {
			byID[rel.ID] = rel
		}
		for _, id := range ids { // keep the search's order
			if rel, ok := byID[id]; ok {
				out.Releases = append(out.Releases, rel)
			}
		}
	}

	tracks, err := m.q.SearchTracks(ctx, store.SearchTracksParams{Q: q, Pattern: pattern, MaxRows: searchTracks})
	if err != nil {
		return err
	}
	for _, t := range tracks {
		out.Tracks = append(out.Tracks, m.urls.Track(TrackFields{
			ID: t.ID, ReleaseID: t.ReleaseID, Title: t.Title, Position: t.Position, DurationMs: t.DurationMs,
			Credits: t.Credits, Status: t.Status, PreviewKey: t.PreviewKey,
			ArtworkKey: t.ArtworkKey, TrackArtworkKey: t.TrackArtworkKey, HasLyrics: t.HasLyrics,
			ArtworkColor: t.ArtworkColor, TrackArtworkColor: t.TrackArtworkColor,
		}, m.urls.Artist(t.ArtistID, t.ArtistSlug, t.ArtistName, t.ArtistImageKey)))
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}
