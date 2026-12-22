package catalog

import (
	"context"
	"strings"
	"testing"
)

func TestShareFor(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha & Omega")
	e.exec(`UPDATE artists SET bio = $1 WHERE id = $2`, "Folk from the coast.\nSecond paragraph.", a.ArtistID)
	rel := e.release(a, "Tides", "2 days")
	tr := e.track(a, &rel, "Low Water", "live", 1)
	e.exec(`UPDATE tracks SET preview_key = 'p', duration_ms = 185400 WHERE id = $1`, tr)
	e.track(a, &rel, "High Water", "live", 2)
	ctx := context.Background()
	m := e.m

	s, err := m.ShareFor(ctx, "/artists/alpha")
	if err != nil || s == nil || s.Kind != "profile" || s.Title != "Alpha & Omega" || s.Description != "Folk from the coast." || s.Path != "/artists/alpha" {
		t.Fatalf("artist: %+v %v", s, err)
	}
	s, err = m.ShareFor(ctx, "/releases/"+rel.String())
	if err != nil || s == nil || s.Kind != "music.album" || s.Title != "Tides — Alpha & Omega" ||
		s.Description != "An album by Alpha & Omega · 2 tracks" || s.AudioURL == nil || !strings.HasSuffix(*s.AudioURL, "/previews/"+tr.String()+".mp3") {
		t.Fatalf("release: %+v %v", s, err)
	}
	s, err = m.ShareFor(ctx, "/tracks/"+tr.String())
	if err != nil || s == nil || s.Kind != "music.song" || s.Title != "Low Water — Alpha & Omega" || s.Description != "A track by Alpha & Omega · 3:05" || s.AudioURL == nil {
		t.Fatalf("track: %+v %v", s, err)
	}

	// Nothing for other paths or for what the public can't see.
	hidden := e.track(a, &rel, "Withdrawn", "live", 3)
	e.exec(`UPDATE tracks SET deleted_at = now() WHERE id = $1`, hidden)
	later := e.release(a, "Later", "1 day")
	e.track(a, &later, "Soon", "live", 1)
	e.exec(`UPDATE releases SET publish_at = now() + interval '1 day' WHERE id = $1`, later)
	for _, p := range []string{"/", "/browse", "/artists", "/artists/nobody", "/releases/nope", "/tracks/" + hidden.String(),
		"/releases/" + later.String(), "/artists/alpha/extra", "/library"} {
		if s, err := m.ShareFor(ctx, p); err != nil || s != nil {
			t.Fatalf("%s: %+v %v", p, s, err)
		}
	}
	e.exec(`UPDATE artists SET suspended_at = now() WHERE id = $1`, a.ArtistID)
	if s, _ := m.ShareFor(ctx, "/tracks/"+tr.String()); s != nil {
		t.Fatal("suspended artist's track shared")
	}
}
