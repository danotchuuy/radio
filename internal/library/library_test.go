package library

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/catalog"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/testdb"
	"github.com/danotchuuy/radio/internal/web"
)

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	m    *Module
	mux  *http.ServeMux
}

type obj = map[string]any

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testdb.New(t)
	e := &env{t: t, pool: pool, mux: http.NewServeMux()}
	e.m = New(&app.Deps{Cfg: &config.Config{MediaBaseURL: "https://media.test"}, Pool: pool})
	e.m.Routes(e.mux)
	return e
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("exec %s: %v", sql, err)
	}
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("count %s: %v", sql, err)
	}
	return n
}

func (e *env) user() web.Identity {
	e.t.Helper()
	id := uuid.New()
	e.exec(`INSERT INTO users (id, email) VALUES ($1, $2)`, id, id.String()+"@example.test")
	return web.Identity{UserID: id}
}

// artist returns an artist id with a release whose artwork is art/<slug>.jpg.
func (e *env) artist(slug string) (artistID, releaseID uuid.UUID) {
	e.t.Helper()
	u := e.user()
	artistID, releaseID = uuid.New(), uuid.New()
	e.exec(`INSERT INTO artists (id, user_id, slug, name, terms_accepted_at) VALUES ($1, $2, $3, $4, now())`, artistID, u.UserID, slug, slug)
	e.exec(`INSERT INTO releases (id, artist_id, title, kind, artwork_key) VALUES ($1, $2, 'Album', 'album', $3)`, releaseID, artistID, "art/"+slug+".jpg")
	return artistID, releaseID
}

func (e *env) track(artistID uuid.UUID, release *uuid.UUID, title string, ms int) uuid.UUID {
	e.t.Helper()
	id := uuid.New()
	e.exec(`INSERT INTO tracks (id, artist_id, release_id, title, status, duration_ms, preview_key) VALUES ($1, $2, $3, $4, 'live', $5, 'p')`,
		id, artistID, release, title, ms)
	return id
}

func (e *env) do(who web.Identity, method, path string, body, out any) int {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req = req.WithContext(web.WithIdentity(req.Context(), who))
	rec := httptest.NewRecorder()
	web.RequireUser(e.mux).ServeHTTP(rec, req)
	if out != nil && rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			e.t.Fatalf("%s %s: decode %q: %v", method, path, rec.Body.String(), err)
		}
	}
	return rec.Code
}

func (e *env) want(code, got int, what string) {
	e.t.Helper()
	if got != code {
		e.t.Fatalf("%s: status %d, want %d", what, got, code)
	}
}

func titles(ts []catalog.Track) []string {
	out := []string{}
	for _, t := range ts {
		out = append(out, t.Title)
	}
	return out
}

func itemTitles(p Playlist) []string {
	out := []string{}
	for _, it := range p.Items {
		out = append(out, it.Track.Title)
	}
	return out
}

func TestFavorites(t *testing.T) {
	e := newEnv(t)
	me, other := e.user(), e.user()
	a, rel := e.artist("alpha")
	one := e.track(a, &rel, "One", 1000)
	two := e.track(a, nil, "Two", 2000)
	three := e.track(a, &rel, "Three", 3000)
	draft := uuid.New()
	e.exec(`INSERT INTO tracks (id, artist_id, title, status) VALUES ($1, $2, 'Draft', 'pending_upload')`, draft, a)

	e.want(401, e.do(web.Identity{}, "GET", "/api/me/favorites", nil, nil), "signed out")
	for _, id := range []uuid.UUID{one, two, three, one} {
		e.want(204, e.do(me, "PUT", "/api/me/favorites/"+id.String(), nil, nil), "favorite")
	}
	e.want(404, e.do(me, "PUT", "/api/me/favorites/"+draft.String(), nil, nil), "not live")
	e.want(404, e.do(me, "PUT", "/api/me/favorites/"+uuid.NewString(), nil, nil), "unknown")
	e.want(404, e.do(me, "PUT", "/api/me/favorites/nope", nil, nil), "bad id")

	// Newest first, paged.
	var page catalog.List[catalog.Track]
	e.want(200, e.do(me, "GET", "/api/me/favorites?limit=2", nil, &page), "page 1")
	if fmt.Sprint(titles(page.Items)) != "[Three Two]" || page.Next == "" {
		t.Fatalf("page 1 = %v next %q", titles(page.Items), page.Next)
	}
	if page.Items[0].ArtworkURL == nil || *page.Items[0].ArtworkURL != "https://media.test/art/alpha.jpg" || page.Items[0].Artist.Slug != "alpha" {
		t.Fatalf("track view = %+v", page.Items[0])
	}
	e.want(200, e.do(me, "GET", "/api/me/favorites?limit=2&cursor="+page.Next, nil, &page), "page 2")
	if fmt.Sprint(titles(page.Items)) != "[One]" || page.Next != "" {
		t.Fatalf("page 2 = %v next %q", titles(page.Items), page.Next)
	}
	var none catalog.List[catalog.Track]
	e.want(200, e.do(other, "GET", "/api/me/favorites", nil, &none), "other user")
	if len(none.Items) != 0 {
		t.Fatalf("someone else's favorites: %v", titles(none.Items))
	}

	// Hidden tracks drop out quietly and come back.
	e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, two)
	var ids struct{ IDs []uuid.UUID }
	e.want(200, e.do(me, "GET", "/api/me/favorites/ids", nil, &ids), "ids")
	if len(ids.IDs) != 2 || ids.IDs[0] != three || ids.IDs[1] != one {
		t.Fatalf("ids = %v", ids.IDs)
	}
	e.exec(`UPDATE releases SET publish_at = now() + interval '1 day' WHERE id = $1`, rel)
	e.want(200, e.do(me, "GET", "/api/me/favorites/ids", nil, &ids), "scheduled release")
	if len(ids.IDs) != 0 {
		t.Fatalf("tracks of a scheduled release shown: %v", ids.IDs)
	}
	e.want(404, e.do(me, "PUT", "/api/me/favorites/"+one.String(), nil, nil), "favorite a scheduled track")
	e.exec(`UPDATE releases SET publish_at = NULL WHERE id = $1`, rel)
	e.exec(`UPDATE artists SET suspended_at = now() WHERE id = $1`, a)
	e.want(200, e.do(me, "GET", "/api/me/favorites", nil, &page), "suspended artist")
	if len(page.Items) != 0 {
		t.Fatalf("suspended artist's tracks shown: %v", titles(page.Items))
	}
	e.exec(`UPDATE artists SET suspended_at = NULL WHERE id = $1`, a)
	e.exec(`UPDATE tracks SET status = 'live' WHERE id = $1`, two)
	e.want(200, e.do(me, "GET", "/api/me/favorites", nil, &page), "restored")
	if len(page.Items) != 3 {
		t.Fatalf("restored = %v", titles(page.Items))
	}

	e.want(204, e.do(me, "DELETE", "/api/me/favorites/"+two.String(), nil, nil), "unfavorite")
	e.want(204, e.do(me, "DELETE", "/api/me/favorites/"+two.String(), nil, nil), "unfavorite again")
	e.want(200, e.do(me, "GET", "/api/me/favorites/ids", nil, &ids), "ids after")
	if len(ids.IDs) != 2 {
		t.Fatalf("ids after = %v", ids.IDs)
	}

	// The limit.
	e.exec(`INSERT INTO favorites (user_id, track_id) SELECT $1, $2 FROM generate_series(1, 1) `, other.UserID, one)
	e.exec(`INSERT INTO tracks (id, artist_id, title, status) SELECT gen_random_uuid(), $1, 'x', 'live' FROM generate_series(1, 5000)`, a)
	e.exec(`INSERT INTO favorites (user_id, track_id) SELECT $1, id FROM tracks WHERE title = 'x' LIMIT 4999`, other.UserID)
	e.want(409, e.do(other, "PUT", "/api/me/favorites/"+two.String(), nil, nil), "past the limit")
	e.want(204, e.do(other, "PUT", "/api/me/favorites/"+one.String(), nil, nil), "already a favorite at the limit")
}

func TestPlaylists(t *testing.T) {
	e := newEnv(t)
	me, other := e.user(), e.user()
	a, rel := e.artist("alpha")
	b, relB := e.artist("bravo")
	one := e.track(a, &rel, "One", 1000)
	two := e.track(a, nil, "Two", 2000)
	three := e.track(b, &relB, "Three", 3000)
	draft := uuid.New()
	e.exec(`INSERT INTO tracks (id, artist_id, title, status) VALUES ($1, $2, 'Draft', 'pending_upload')`, draft, a)

	for _, bad := range []obj{{"name": "  "}, {"name": string(make([]rune, 101))}, {}} {
		e.want(422, e.do(me, "POST", "/api/me/playlists", bad, nil), fmt.Sprint("bad name ", bad))
	}
	e.want(422, e.do(me, "POST", "/api/me/playlists", obj{"name": "Mix", "trackIds": []uuid.UUID{one, draft}}, nil), "hidden track")
	if n := e.count(`SELECT count(*) FROM playlists WHERE user_id = $1`, me.UserID); n != 0 {
		t.Fatal("a refused playlist was kept")
	}

	var p Playlist
	e.want(200, e.do(me, "POST", "/api/me/playlists", obj{"name": "  Road trip ", "trackIds": []uuid.UUID{one, two}}, &p), "create")
	if p.Name != "Road trip" || fmt.Sprint(itemTitles(p)) != "[One Two]" || p.TrackCount != 2 || p.DurationMs != 3000 ||
		fmt.Sprint(p.ArtworkURLs) != "[https://media.test/art/alpha.jpg]" {
		t.Fatalf("created = %+v", p)
	}
	path := "/api/me/playlists/" + p.ID.String()
	e.want(404, e.do(other, "GET", path, nil, nil), "someone else's")
	e.want(404, e.do(other, "PATCH", path, obj{"name": "Mine"}, nil), "rename someone else's")
	e.want(404, e.do(other, "POST", path+"/items", obj{"trackIds": []uuid.UUID{one}}, nil), "add to someone else's")
	e.want(404, e.do(other, "DELETE", path, nil, nil), "delete someone else's")

	// Add, with a repeat; covers are distinct, in order.
	e.want(200, e.do(me, "POST", path+"/items", obj{"trackIds": []uuid.UUID{three, one}}, &p), "add")
	if fmt.Sprint(itemTitles(p)) != "[One Two Three One]" || p.TrackCount != 4 || p.DurationMs != 7000 ||
		fmt.Sprint(p.ArtworkURLs) != "[https://media.test/art/alpha.jpg https://media.test/art/bravo.jpg]" {
		t.Fatalf("after add = %+v", p)
	}
	e.want(422, e.do(me, "POST", path+"/items", obj{"trackIds": []uuid.UUID{}}, nil), "nothing to add")
	e.want(422, e.do(me, "POST", path+"/items", obj{"trackIds": []uuid.UUID{draft}}, nil), "add hidden")

	// Reorder: every shown item once.
	ids := func(p Playlist, order ...int) []uuid.UUID {
		out := []uuid.UUID{}
		for _, i := range order {
			out = append(out, p.Items[i].ID)
		}
		return out
	}
	e.want(422, e.do(me, "PUT", path+"/order", obj{"itemIds": ids(p, 0, 1, 2)}, nil), "missing one")
	e.want(422, e.do(me, "PUT", path+"/order", obj{"itemIds": ids(p, 0, 0, 1, 2)}, nil), "twice")
	e.want(422, e.do(me, "PUT", path+"/order", obj{"itemIds": append(ids(p, 0, 1, 2), uuid.New())}, nil), "unknown item")
	e.want(200, e.do(me, "PUT", path+"/order", obj{"itemIds": ids(p, 2, 3, 0, 1)}, &p), "reorder")
	if fmt.Sprint(itemTitles(p)) != "[Three One One Two]" {
		t.Fatalf("after reorder = %v", itemTitles(p))
	}

	// A hidden track drops out; reordering works on what is shown, and it comes back at the end.
	e.exec(`UPDATE tracks SET deleted_at = now() WHERE id = $1`, three)
	e.want(200, e.do(me, "GET", path, nil, &p), "with a hidden track")
	if fmt.Sprint(itemTitles(p)) != "[One One Two]" || p.TrackCount != 3 {
		t.Fatalf("hidden = %+v", itemTitles(p))
	}
	e.want(200, e.do(me, "PUT", path+"/order", obj{"itemIds": ids(p, 2, 0, 1)}, &p), "reorder shown")
	e.exec(`UPDATE tracks SET deleted_at = NULL WHERE id = $1`, three)
	e.want(200, e.do(me, "GET", path, nil, &p), "back")
	if fmt.Sprint(itemTitles(p)) != "[Two One One Three]" {
		t.Fatalf("back = %v", itemTitles(p))
	}

	// Remove an item, rename; both move it to the top of the list.
	var second Playlist
	e.want(200, e.do(me, "POST", "/api/me/playlists", obj{"name": "Empty"}, &second), "second")
	if second.TrackCount != 0 || len(second.Items) != 0 || len(second.ArtworkURLs) != 0 {
		t.Fatalf("empty = %+v", second)
	}
	e.want(200, e.do(me, "DELETE", path+"/items/"+p.Items[1].ID.String(), nil, &p), "remove item")
	if fmt.Sprint(itemTitles(p)) != "[Two One Three]" {
		t.Fatalf("after remove = %v", itemTitles(p))
	}
	e.want(404, e.do(me, "DELETE", path+"/items/"+uuid.NewString(), nil, nil), "remove unknown item")
	e.want(422, e.do(me, "PATCH", path, obj{"name": ""}, nil), "rename blank")
	e.want(200, e.do(me, "PATCH", path, obj{"name": "Drive"}, &p), "rename")
	var list catalog.List[PlaylistSummary]
	e.want(200, e.do(me, "GET", "/api/me/playlists", nil, &list), "list")
	if len(list.Items) != 2 || list.Items[0].Name != "Drive" || list.Items[0].TrackCount != 3 || list.Items[0].DurationMs != 6000 ||
		len(list.Items[0].ArtworkURLs) != 2 || list.Items[1].Name != "Empty" || list.Items[1].ArtworkURLs == nil {
		t.Fatalf("list = %+v", list.Items)
	}
	e.want(200, e.do(me, "GET", "/api/me/playlists?limit=1", nil, &list), "paged")
	if len(list.Items) != 1 || list.Next == "" {
		t.Fatalf("paged = %+v", list)
	}
	e.want(200, e.do(me, "GET", "/api/me/playlists?limit=1&cursor="+list.Next, nil, &list), "page 2")
	if len(list.Items) != 1 || list.Items[0].Name != "Empty" || list.Next != "" {
		t.Fatalf("page 2 = %+v", list)
	}

	// Limits.
	e.exec(`INSERT INTO playlist_items (playlist_id, track_id, position) SELECT $1, $2, 100 + g FROM generate_series(1, 997) g`, p.ID, one)
	e.want(409, e.do(me, "POST", path+"/items", obj{"trackIds": []uuid.UUID{one}}, nil), "past 1,000 items")
	e.exec(`INSERT INTO playlists (user_id, name) SELECT $1, 'p' || g FROM generate_series(1, 198) g`, me.UserID)
	e.want(409, e.do(me, "POST", "/api/me/playlists", obj{"name": "One more"}, nil), "past 200 playlists")

	// Delete; then account deletion forgets everything.
	e.want(204, e.do(me, "DELETE", path, nil, nil), "delete")
	e.want(404, e.do(me, "GET", path, nil, nil), "deleted")
	e.want(204, e.do(me, "PUT", "/api/me/favorites/"+one.String(), nil, nil), "favorite")
	if err := e.m.ForgetUser(context.Background(), me.UserID); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT (SELECT count(*) FROM playlists WHERE user_id = $1) + (SELECT count(*) FROM favorites WHERE user_id = $1)`, me.UserID); n != 0 {
		t.Fatalf("%d rows kept after forgetting", n)
	}
}
