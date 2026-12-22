package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/web"
)

// Share is what a link preview shows for a public page: the Open Graph and
// Twitter card fields the server puts into the page it sends, so that a link
// pasted into Discord, Twitch chat or social media shows artwork, a title and
// a preview clip without running the page's scripts.
type Share struct {
	Kind        string // "music.song", "music.album" or "profile"
	Title       string
	Description string
	ImageURL    *string
	// AudioURL is the public 30-second preview clip of a track (or a
	// release's first track), when there is one.
	AudioURL *string
	// Path is the page's own path, joined to PUBLIC_BASE_URL for og:url.
	Path string
}

// ShareFor returns the preview of a public page path, or nil when the path is
// not a shareable page or what it names is not public. Paths:
// /artists/{slug}, /releases/{id} and /tracks/{id}.
func (m *Module) ShareFor(ctx context.Context, path string) (*Share, error) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 2 {
		return nil, nil
	}
	var (
		s   *Share
		err error
	)
	switch parts[0] {
	case "artists":
		s, err = m.shareArtist(ctx, parts[1])
	case "releases":
		if id, perr := uuid.Parse(parts[1]); perr == nil {
			s, err = m.shareRelease(ctx, id)
		}
	case "tracks":
		if id, perr := uuid.Parse(parts[1]); perr == nil {
			s, err = m.shareTrack(ctx, id)
		}
	}
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, web.ErrNotFound) {
		return nil, nil
	}
	return s, err
}

func (m *Module) shareArtist(ctx context.Context, slug string) (*Share, error) {
	a, err := m.q.GetArtistBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}
	if a.SuspendedAt != nil {
		return nil, nil
	}
	releases, _, err := m.loadReleases(ctx, releaseFilter{artistID: &a.ID, publicOnly: true, limit: 1})
	if err != nil {
		return nil, err
	}
	if len(releases) == 0 {
		return nil, nil // no public music: not a page worth previewing
	}
	desc := "Listen to " + a.Name + "."
	if bio := firstLine(a.Bio); bio != "" {
		desc = bio
	}
	return &Share{Kind: "profile", Title: a.Name, Description: desc, ImageURL: m.urls.Art(a.ImageKey), Path: "/artists/" + a.Slug}, nil
}

func (m *Module) shareRelease(ctx context.Context, id uuid.UUID) (*Share, error) {
	releases, _, err := m.loadReleases(ctx, releaseFilter{releaseID: &id, publicOnly: true, limit: 1})
	if err != nil || len(releases) == 0 {
		return nil, err
	}
	r := releases[0]
	s := &Share{
		Kind:        "music.album",
		Title:       r.Title + " — " + r.Artist.Name,
		Description: fmt.Sprintf("%s by %s · %s", kindName(r.Kind), r.Artist.Name, trackCount(len(r.Tracks))),
		ImageURL:    r.ArtworkURL,
		Path:        "/releases/" + r.ID.String(),
	}
	for _, t := range r.Tracks {
		if t.PreviewURL != nil {
			s.AudioURL = t.PreviewURL
			break
		}
	}
	return s, nil
}

func (m *Module) shareTrack(ctx context.Context, id uuid.UUID) (*Share, error) {
	t, err := m.q.GetTrack(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Status != StatusLive || t.ArtistSuspendedAt != nil || !t.Released {
		return nil, nil
	}
	tr := trackFromRow(m.urls, t)
	return &Share{
		Kind:        "music.song",
		Title:       tr.Title + " — " + tr.Artist.Name,
		Description: "A track by " + tr.Artist.Name + " · " + formatLength(tr.DurationMs),
		ImageURL:    tr.ArtworkURL,
		AudioURL:    tr.PreviewURL,
		Path:        "/tracks/" + tr.ID.String(),
	}, nil
}

func kindName(kind string) string {
	switch kind {
	case "ep":
		return "An EP"
	case "single":
		return "A single"
	default:
		return "An album"
	}
}

func trackCount(n int) string {
	if n == 1 {
		return "1 track"
	}
	return fmt.Sprintf("%d tracks", n)
}

func formatLength(ms int32) string {
	s := (ms + 500) / 1000
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// firstLine is the bio's first paragraph, cut to about 200 characters.
func firstLine(bio string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(bio), "\n")
	line = strings.TrimSpace(line)
	if r := []rune(line); len(r) > 200 {
		line = strings.TrimSpace(string(r[:199])) + "…"
	}
	return line
}
