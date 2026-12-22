package catalog

import (
	"fmt"
	"net/url"
	"testing"
	"time"
)

func TestScheduledReleases(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	old := e.release(a, "Old one", "3 days")
	e.track(a, &old, "Old song", "live", 1)
	soon := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Minute)

	// Validation.
	for _, bad := range []string{"tomorrow", time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(400 * 24 * time.Hour).Format(time.RFC3339)} {
		e.want(422, e.do(a, "POST", "/api/artist/releases", obj{"title": "X", "kind": "album", "publishAt": bad}, nil), "bad "+bad)
	}
	var rel Release
	e.want(200, e.do(a, "POST", "/api/artist/releases", obj{"title": "New Moon", "kind": "album", "genres": []string{"jazz"}, "publishAt": soon.Format(time.RFC3339)}, &rel), "create")
	if rel.PublishAt == nil || !rel.PublishAt.Equal(soon) {
		t.Fatalf("publishAt = %v", rel.PublishAt)
	}
	song := e.track(a, &rel.ID, "Moon song", "live", 1)
	e.exec(`UPDATE tracks SET lyrics = '{"lines":[{"text":"la","timeMs":null}]}' WHERE id = $1`, song)

	// Hidden from the public everywhere, but teased on the artist page.
	e.want(404, e.do(anon, "GET", "/api/releases/"+rel.ID.String(), nil, nil), "release")
	e.want(404, e.do(anon, "GET", "/api/tracks/"+song.String(), nil, nil), "track")
	e.want(404, e.do(anon, "GET", "/api/tracks/"+song.String()+"/lyrics", nil, nil), "lyrics")
	e.want(200, e.do(a, "GET", "/api/tracks/"+song.String()+"/lyrics", nil, nil), "own lyrics")
	var list List[Release]
	e.want(200, e.do(anon, "GET", "/api/browse/recent", nil, &list), "recent")
	if len(list.Items) != 1 || list.Items[0].ID != old {
		t.Fatalf("recent = %+v", list.Items)
	}
	var s SearchResults
	e.want(200, e.do(anon, "GET", "/api/search?q="+url.QueryEscape("moon"), nil, &s), "search")
	if len(s.Releases)+len(s.Tracks) != 0 {
		t.Fatalf("search found %+v %+v", s.Releases, s.Tracks)
	}
	var page ArtistPage
	e.want(200, e.do(anon, "GET", "/api/artists/alpha", nil, &page), "page")
	if len(page.Releases) != 1 || len(page.Upcoming) != 1 || page.Upcoming[0].Title != "New Moon" || !page.Upcoming[0].PublishAt.Equal(soon) {
		t.Fatalf("page releases %d, upcoming %+v", len(page.Releases), page.Upcoming)
	}
	if fmt.Sprint(page.Genres) != "[]" {
		t.Fatalf("genres of a scheduled release leaked: %v", page.Genres)
	}
	// The artist sees it, with its time.
	e.want(200, e.do(a, "GET", "/api/artist/releases", nil, &list), "own")
	if len(list.Items) != 2 || list.Items[0].ID != rel.ID || list.Items[0].PublishAt == nil {
		t.Fatalf("own = %+v", list.Items)
	}

	// A release that is out can't be hidden again; a scheduled one can be moved.
	e.want(409, e.do(a, "PATCH", "/api/artist/releases/"+old.String(), obj{"publishAt": soon.Format(time.RFC3339)}, nil), "reschedule out")
	later := soon.Add(24 * time.Hour)
	e.want(200, e.do(a, "PATCH", "/api/artist/releases/"+rel.ID.String(), obj{"publishAt": later.Format(time.RFC3339)}, &rel), "move")
	if rel.PublishAt == nil || !rel.PublishAt.Equal(later) {
		t.Fatalf("moved = %v", rel.PublishAt)
	}

	// When the time comes it is out, listed by when it came out.
	e.exec(`UPDATE releases SET publish_at = now() - interval '1 minute' WHERE id = $1`, rel.ID)
	e.want(200, e.do(anon, "GET", "/api/browse/recent", nil, &list), "recent after")
	if len(list.Items) != 2 || list.Items[0].ID != rel.ID || list.Items[0].PublishAt != nil {
		t.Fatalf("recent after = %+v", list.Items)
	}
	e.want(200, e.do(anon, "GET", "/api/tracks/"+song.String(), nil, nil), "track after")
	e.want(200, e.do(anon, "GET", "/api/artists/alpha", nil, &page), "page after")
	if len(page.Releases) != 2 || len(page.Upcoming) != 0 {
		t.Fatalf("page after: %d releases, upcoming %+v", len(page.Releases), page.Upcoming)
	}

	// Publishing now: null.
	var draft Release
	e.want(200, e.do(a, "POST", "/api/artist/releases", obj{"title": "Later", "kind": "single", "publishAt": soon.Format(time.RFC3339)}, &draft), "draft")
	e.want(200, e.do(a, "PATCH", "/api/artist/releases/"+draft.ID.String(), obj{"publishAt": nil}, &draft), "publish now")
	if draft.PublishAt != nil {
		t.Fatalf("published now = %v", draft.PublishAt)
	}
	e.track(a, &draft.ID, "Later song", "live", 1)
	e.want(200, e.do(anon, "GET", "/api/browse/recent", nil, &list), "recent after publish now")
	if len(list.Items) != 3 || list.Items[0].ID != draft.ID {
		t.Fatalf("published now is not newest: %+v", list.Items)
	}
}
