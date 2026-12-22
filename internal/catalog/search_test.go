package catalog

import (
	"fmt"
	"net/url"
	"testing"
)

func names(s SearchResults) (artists, releases, tracks []string) {
	artists, releases, tracks = []string{}, []string{}, []string{}
	for _, a := range s.Artists {
		artists = append(artists, a.Name)
	}
	for _, r := range s.Releases {
		releases = append(releases, r.Title)
	}
	for _, t := range s.Tracks {
		tracks = append(tracks, t.Title)
	}
	return
}

func TestSearch(t *testing.T) {
	e := newEnv(t, 10)
	ines := e.artist("ines", "Inès Moreau")
	harbour := e.artist("harbour", "Harbour Lights")
	harbourside := e.artist("harbourside", "The Harbourside Band")
	banned := e.artist("banned", "Harbour Banned")
	quiet := e.artist("quiet", "Harbour Quiet") // no live tracks
	e.exec(`UPDATE artists SET suspended_at = now() WHERE id = $1`, banned.ArtistID)

	rain := e.release(ines, "Pluie fine", "1 hour")
	e.track(ines, &rain, "Umbrella Song", "live", 1)
	lights := e.release(harbour, "Harbour Lights EP", "2 hours")
	e.track(harbour, &lights, "Harbour Lights", "live", 1)
	e.track(harbour, &lights, "Breakwater", "live", 2)
	e.track(harbour, nil, "Harbour Draft", "pending_upload", 0)
	e.track(harbour, nil, "Harbour Gone", "taken_down", 0)
	e.track(harbourside, nil, "Low Tide in the Harbour", "live", 0)
	bannedRel := e.release(banned, "Harbour Banned EP", "1 hour")
	e.track(banned, &bannedRel, "Harbour Banned Song", "live", 1)
	empty := e.release(quiet, "Harbour Empty", "1 hour")
	e.track(quiet, &empty, "Harbour Quiet Draft", "pending_upload", 1)

	find := func(q string) SearchResults {
		t.Helper()
		var s SearchResults
		e.want(200, e.do(anon, "GET", "/api/search?q="+url.QueryEscape(q), nil, &s), "search "+q)
		return s
	}

	// Exact name first, then names that start with it, then ones containing it;
	// hidden things are never found.
	a, r, tr := names(find("harbour lights"))
	if fmt.Sprint(a) != "[Harbour Lights]" || fmt.Sprint(r) != "[Harbour Lights EP]" || fmt.Sprint(tr) != "[Harbour Lights]" {
		t.Fatalf("harbour lights: %v %v %v", a, r, tr)
	}
	a, r, tr = names(find("Harbour"))
	if fmt.Sprint(a) != "[Harbour Lights The Harbourside Band]" || fmt.Sprint(r) != "[Harbour Lights EP]" ||
		fmt.Sprint(tr) != "[Harbour Lights Low Tide in the Harbour]" {
		t.Fatalf("harbour: %v %v %v", a, r, tr)
	}

	// Accents and case are ignored, and small typos are forgiven.
	if a, _, _ := names(find("ines")); fmt.Sprint(a) != "[Inès Moreau]" {
		t.Fatalf("ines: %v", a)
	}
	if _, r, _ := names(find("PLUIE")); fmt.Sprint(r) != "[Pluie fine]" {
		t.Fatalf("PLUIE: %v", r)
	}
	if _, _, tr := names(find("breakwatr")); fmt.Sprint(tr) != "[Breakwater]" {
		t.Fatalf("typo: %v", tr)
	}

	// Releases come with their live tracks.
	s := find("pluie")
	if len(s.Releases) != 1 || len(s.Releases[0].Tracks) != 1 || s.Releases[0].Artist.Slug != "ines" {
		t.Fatalf("release result: %+v", s.Releases)
	}

	// Too short, wildcards, junk.
	for _, q := range []string{"", " ", "h", "%", "_", "%%", "zzzzqqq"} {
		a, r, tr := names(find(q))
		if len(a)+len(r)+len(tr) != 0 {
			t.Fatalf("%q found %v %v %v", q, a, r, tr)
		}
	}
}

func TestGenres(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	path := "/api/artist/releases"

	var rel Release
	e.want(200, e.do(a, "POST", path, obj{"title": "First", "kind": "album", "genres": []string{"rock", "indie", "rock"}}, &rel), "create")
	if fmt.Sprint(rel.Genres) != "[rock indie]" {
		t.Fatalf("genres = %v", rel.Genres)
	}
	for _, bad := range [][]string{{"rock", "pop", "jazz", "folk"}, {"polka"}, {""}} {
		e.want(422, e.do(a, "POST", path, obj{"title": "Bad", "kind": "album", "genres": bad}, nil), fmt.Sprint(bad))
	}
	var plain Release
	e.want(200, e.do(a, "POST", path, obj{"title": "Plain", "kind": "ep"}, &plain), "no genres")
	if plain.Genres == nil || len(plain.Genres) != 0 {
		t.Fatalf("no genres = %#v", plain.Genres)
	}
	one := "/api/artist/releases/" + rel.ID.String()
	e.want(200, e.do(a, "PATCH", one, obj{"title": "First!"}, &rel), "untouched")
	if fmt.Sprint(rel.Genres) != "[rock indie]" {
		t.Fatalf("after title change = %v", rel.Genres)
	}
	e.want(200, e.do(a, "PATCH", one, obj{"genres": []string{"jazz"}}, &rel), "change")
	e.want(422, e.do(a, "PATCH", one, obj{"genres": []string{"nope"}}, nil), "unknown")
	e.want(200, e.do(a, "PATCH", "/api/artist/releases/"+plain.ID.String(), obj{"genres": []string{"jazz", "ambient"}}, nil), "second")

	// Public: only releases with a live track count and appear.
	e.track(a, &rel.ID, "Song", "live", 1)
	var counts struct {
		Items []struct {
			ID       string
			Name     string
			Releases int
		}
	}
	e.want(200, e.do(anon, "GET", "/api/genres", nil, &counts), "genres")
	if len(counts.Items) != len(Genres) {
		t.Fatalf("%d genres", len(counts.Items))
	}
	got := map[string]int{}
	for _, g := range counts.Items {
		got[g.ID] = g.Releases
	}
	if got["jazz"] != 1 || got["ambient"] != 0 || got["rock"] != 0 {
		t.Fatalf("counts = %v", got)
	}
	var list List[Release]
	e.want(200, e.do(anon, "GET", "/api/browse/recent?genre=jazz", nil, &list), "by genre")
	if len(list.Items) != 1 || list.Items[0].ID != rel.ID {
		t.Fatalf("jazz = %+v", list.Items)
	}
	e.want(200, e.do(anon, "GET", "/api/browse/recent?genre=rock", nil, &list), "empty genre")
	if len(list.Items) != 0 {
		t.Fatalf("rock = %+v", list.Items)
	}
	e.want(422, e.do(anon, "GET", "/api/browse/recent?genre=polka", nil, nil), "unknown genre")

	e.track(a, &plain.ID, "Other", "live", 1)
	var page ArtistPage
	e.want(200, e.do(anon, "GET", "/api/artists/alpha", nil, &page), "page")
	if fmt.Sprint(page.Genres) != "[jazz ambient]" {
		t.Fatalf("artist genres = %v", page.Genres)
	}
}
