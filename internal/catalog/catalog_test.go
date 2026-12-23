package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/testdb"
	"github.com/danotchuuy/radio/internal/web"
)

const mediaBase = "https://media.test"

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	mux  *http.ServeMux
	m    *Module
}

func newEnv(t *testing.T, uploadsPerDay int) *env {
	t.Helper()
	pool := testdb.New(t)
	mux := http.NewServeMux()
	m := New(&app.Deps{Cfg: &config.Config{MediaBaseURL: mediaBase, UploadsPerDay: uploadsPerDay}, Pool: pool})
	m.Routes(mux)
	return &env{t: t, pool: pool, mux: mux, m: m}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("exec %s: %v", sql, err)
	}
}

func (e *env) scan(dest any, sql string, args ...any) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(dest); err != nil {
		e.t.Fatalf("query %s: %v", sql, err)
	}
}

// artist inserts a user and an artist who accepted the terms.
func (e *env) artist(slug, name string) web.Identity {
	e.t.Helper()
	uid, aid := uuid.New(), uuid.New()
	e.exec(`INSERT INTO users (id, email) VALUES ($1, $2)`, uid, slug+"@example.test")
	e.exec(`INSERT INTO artists (id, user_id, slug, name, terms_version, terms_accepted_at, image_key)
	        VALUES ($1, $2, $3, $4, '1', now(), $5)`, aid, uid, slug, name, "art/"+slug+".jpg")
	return web.Identity{UserID: uid, ArtistID: aid}
}

func (e *env) release(artist web.Identity, title, age string) uuid.UUID {
	e.t.Helper()
	id := uuid.New()
	e.exec(`INSERT INTO releases (id, artist_id, title, kind, artwork_key, created_at)
	        VALUES ($1, $2, $3, 'album', 'art/cover.jpg', now() - $4::interval)`, id, artist.ArtistID, title, age)
	return id
}

func (e *env) track(artist web.Identity, release *uuid.UUID, title, status string, pos int) uuid.UUID {
	e.t.Helper()
	id := uuid.New()
	var preview, hls *string
	if status == "live" || status == "taken_down" {
		p, h := "previews/"+id.String()+".mp3", "hls/"+id.String()
		preview, hls = &p, &h
	}
	e.exec(`INSERT INTO tracks (id, artist_id, release_id, title, position, status, preview_key, hls_prefix, created_at)
	        VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now() - interval '2 days')`,
		id, artist.ArtistID, release, title, pos, status, preview, hls)
	return id
}

// do sends a request as who (zero value: anonymous) and decodes the JSON body into out.
func (e *env) do(who web.Identity, method, path string, body any, out any) int {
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
	e.mux.ServeHTTP(rec, req)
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

var anon web.Identity

// fresh is who with a just-used confirmation link.
func fresh(who web.Identity) web.Identity {
	who.ConfirmedAt = time.Now()
	return who
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	e.scan(&n, sql, args...)
	return n
}

type obj = map[string]any

func TestPublicVisibility(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	rel := e.release(a, "First", "1 hour")
	live := e.track(a, &rel, "Live one", "live", 2)
	e.track(a, &rel, "Draft", "pending_upload", 1)
	down := e.track(a, &rel, "Down", "taken_down", 3)
	single := e.track(a, nil, "Single", "live", 1)
	e.track(a, nil, "Standalone draft", "pending_upload", 1)
	draftRel := e.release(a, "Unreleased", "2 hours")
	e.track(a, &draftRel, "Processing", "processing", 1)

	hidden := e.artist("hidden", "Hidden") // no live tracks
	e.release(hidden, "Nothing", "1 hour")

	banned := e.artist("banned", "Banned")
	bannedRel := e.release(banned, "Banned album", "1 minute")
	bannedTrack := e.track(banned, &bannedRel, "Banned song", "live", 1)
	e.exec(`UPDATE artists SET suspended_at = now() WHERE id = $1`, banned.ArtistID)

	// Artist list: only the unsuspended artist with a live track.
	var artists List[ArtistCard]
	e.want(200, e.do(anon, "GET", "/api/artists", nil, &artists), "list artists")
	if len(artists.Items) != 1 || artists.Items[0].Slug != "alpha" || artists.Next != "" {
		t.Fatalf("artists = %+v", artists)
	}
	if got := artists.Items[0].ImageURL; got == nil || *got != mediaBase+"/art/alpha.jpg" {
		t.Fatalf("imageUrl = %v", got)
	}

	// Artist page: one release, live track only.
	var page ArtistPage
	e.want(200, e.do(anon, "GET", "/api/artists/ALPHA", nil, &page), "artist page (case-insensitive slug)")
	if len(page.Releases) != 1 || page.Releases[0].ID != rel {
		t.Fatalf("page releases = %+v", page.Releases)
	}
	tracks := page.Releases[0].Tracks
	if len(tracks) != 1 || tracks[0].ID != live || tracks[0].Status != "live" {
		t.Fatalf("page tracks = %+v", tracks)
	}
	if len(page.Tracks) != 1 || page.Tracks[0].ID != single || page.Tracks[0].ArtworkURL != nil {
		t.Fatalf("page standalone tracks = %+v", page.Tracks)
	}
	if page.Links == nil || len(page.Links) != 0 {
		t.Fatalf("links = %#v", page.Links)
	}
	e.exec(`UPDATE artists SET links = '[{"label":"Twitch","url":"https://www.twitch.tv/alpha"},{"label":"Shop","url":"https://shop.example/"}]' WHERE id = $1`, a.ArtistID)
	e.want(200, e.do(anon, "GET", "/api/artists/alpha", nil, &page), "page with links")
	if len(page.Links) != 2 || page.Links[0].Platform != "twitch" || page.Links[1].Platform != "website" || page.Links[1].Label != "Shop" {
		t.Fatalf("links = %+v", page.Links)
	}
	if got := tracks[0].PreviewURL; got == nil || *got != mediaBase+"/previews/"+live.String()+".mp3" {
		t.Fatalf("previewUrl = %v", got)
	}
	if got := tracks[0].ArtworkURL; got == nil || *got != mediaBase+"/art/cover.jpg" {
		t.Fatalf("artworkUrl = %v", got)
	}
	e.want(404, e.do(anon, "GET", "/api/artists/banned", nil, nil), "suspended artist page")
	e.want(404, e.do(anon, "GET", "/api/artists/nobody", nil, nil), "unknown artist page")
	e.want(200, e.do(anon, "GET", "/api/artists/hidden", nil, &page), "artist without live tracks")
	if len(page.Releases) != 0 || page.Tracks == nil || len(page.Tracks) != 0 {
		t.Fatalf("hidden page = %+v", page)
	}

	// Release and track by id.
	var r Release
	e.want(200, e.do(anon, "GET", "/api/releases/"+rel.String(), nil, &r), "release")
	if len(r.Tracks) != 1 || r.Tracks[0].ID != live {
		t.Fatalf("release tracks = %+v", r.Tracks)
	}
	e.want(404, e.do(anon, "GET", "/api/releases/"+draftRel.String(), nil, nil), "release without live tracks")
	e.want(404, e.do(anon, "GET", "/api/releases/"+bannedRel.String(), nil, nil), "suspended artist's release")
	e.want(404, e.do(anon, "GET", "/api/releases/not-a-uuid", nil, nil), "bad release id")
	e.want(200, e.do(anon, "GET", "/api/tracks/"+live.String(), nil, nil), "live track")
	e.want(404, e.do(anon, "GET", "/api/tracks/"+down.String(), nil, nil), "taken-down track")
	e.want(404, e.do(anon, "GET", "/api/tracks/"+bannedTrack.String(), nil, nil), "suspended artist's track")
	// Even the owner gets the public view on public routes.
	e.want(404, e.do(a, "GET", "/api/tracks/"+down.String(), nil, nil), "taken-down track as owner")

	var recent List[Release]
	e.want(200, e.do(anon, "GET", "/api/browse/recent", nil, &recent), "recent")
	if len(recent.Items) != 1 || recent.Items[0].ID != rel {
		t.Fatalf("recent = %+v", recent.Items)
	}

	// The owner sees everything on the artist routes, with no preview for non-live tracks.
	var own List[Release]
	e.want(200, e.do(a, "GET", "/api/artist/releases", nil, &own), "own releases")
	if len(own.Items) != 2 || own.Items[0].ID != rel || len(own.Items[0].Tracks) != 3 {
		t.Fatalf("own = %+v", own.Items)
	}
	for _, tr := range own.Items[0].Tracks {
		if (tr.PreviewURL != nil) != (tr.Status == "live") {
			t.Fatalf("track %s status %s previewUrl %v", tr.Title, tr.Status, tr.PreviewURL)
		}
	}
	if own.Items[0].Tracks[0].Title != "Draft" {
		t.Fatalf("tracks not ordered by position: %+v", own.Items[0].Tracks)
	}
}

func TestArtistSearchAndPagination(t *testing.T) {
	e := newEnv(t, 10)
	for i, name := range []string{"Delta", "alpha", "Charlie", "Bravo", "100% Echo"} {
		a := e.artist(fmt.Sprintf("s%d", i), name)
		e.track(a, nil, "song", "live", 1)
	}
	var names []string
	cursor, pages := "", 0
	for {
		var page List[ArtistCard]
		e.want(200, e.do(anon, "GET", "/api/artists?limit=2&cursor="+cursor, nil, &page), "page")
		for _, a := range page.Items {
			names = append(names, a.Name)
		}
		pages++
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if got := fmt.Sprint(names); got != "[100% Echo alpha Bravo Charlie Delta]" || pages != 3 {
		t.Fatalf("names = %s in %d pages", got, pages)
	}

	var found List[ArtistCard]
	e.want(200, e.do(anon, "GET", "/api/artists?q=RAV", nil, &found), "search")
	if len(found.Items) != 1 || found.Items[0].Name != "Bravo" {
		t.Fatalf("search = %+v", found.Items)
	}
	// % is matched literally, not as a wildcard.
	e.want(200, e.do(anon, "GET", "/api/artists?q=%25", nil, &found), "search %")
	if len(found.Items) != 1 || found.Items[0].Name != "100% Echo" {
		t.Fatalf("search %% = %+v", found.Items)
	}
	e.want(400, e.do(anon, "GET", "/api/artists?cursor=garbage", nil, nil), "bad cursor")
	e.want(400, e.do(anon, "GET", "/api/artists?limit=0", nil, nil), "bad limit")
}

func TestReleasePagination(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	var want []uuid.UUID
	for i := 0; i < 5; i++ {
		rel := e.release(a, fmt.Sprintf("R%d", i), fmt.Sprintf("%d minutes", i+1)) // R0 newest
		e.track(a, &rel, "song", "live", 1)
		want = append(want, rel)
	}
	for _, path := range []string{"/api/browse/recent", "/api/artist/releases"} {
		var got []uuid.UUID
		cursor := ""
		for {
			var page List[Release]
			e.want(200, e.do(a, "GET", path+"?limit=2&cursor="+cursor, nil, &page), path)
			if len(page.Items) > 2 {
				t.Fatalf("%s: page of %d", path, len(page.Items))
			}
			for _, r := range page.Items {
				got = append(got, r.ID)
			}
			if page.Next == "" {
				break
			}
			cursor = page.Next
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s: got %v want %v", path, got, want)
		}
	}
}

func TestGuards(t *testing.T) {
	e := newEnv(t, 10)
	listener := web.Identity{UserID: uuid.New()}
	e.want(401, e.do(anon, "GET", "/api/artist/releases", nil, nil), "anonymous")
	e.want(403, e.do(listener, "POST", "/api/artist/tracks", obj{"title": "x"}, nil), "not an artist")
}

func TestReleaseCRUDAndOwnership(t *testing.T) {
	e := newEnv(t, 10)
	a, b := e.artist("alpha", "Alpha"), e.artist("bravo", "Bravo")

	var rel Release
	e.want(200, e.do(a, "POST", "/api/artist/releases", obj{"title": " Debut ", "kind": "ep", "releaseDate": "2026-03-01"}, &rel), "create")
	if rel.Title != "Debut" || rel.Kind != "ep" || rel.ReleaseDate == nil || *rel.ReleaseDate != "2026-03-01" ||
		rel.Artist.ID != a.ArtistID || rel.Tracks == nil || len(rel.Tracks) != 0 {
		t.Fatalf("created = %+v", rel)
	}
	path := "/api/artist/releases/" + rel.ID.String()

	e.want(422, e.do(a, "POST", "/api/artist/releases", obj{"title": "x", "kind": "mixtape"}, nil), "bad kind")
	e.want(422, e.do(a, "POST", "/api/artist/releases", obj{"title": "", "kind": "ep"}, nil), "no title")
	e.want(422, e.do(a, "POST", "/api/artist/releases", obj{"title": "x", "kind": "ep", "releaseDate": "March"}, nil), "bad date")
	e.want(400, e.do(a, "POST", "/api/artist/releases", obj{"title": "x", "kind": "ep", "artistId": b.ArtistID}, nil), "unknown field")

	// Partial update keeps the other fields; null clears the date.
	e.want(200, e.do(a, "PATCH", path, obj{"title": "Renamed"}, &rel), "patch title")
	if rel.Title != "Renamed" || rel.Kind != "ep" || rel.ReleaseDate == nil {
		t.Fatalf("patched = %+v", rel)
	}
	e.want(200, e.do(a, "PATCH", path, obj{"releaseDate": nil, "kind": "album"}, &rel), "patch date")
	if rel.ReleaseDate != nil || rel.Kind != "album" || rel.Title != "Renamed" {
		t.Fatalf("patched = %+v", rel)
	}

	// Twitch subscriber rule: absent keeps it, a number sets it, null is the default again.
	if rel.TwitchTier != nil {
		t.Fatalf("new release tier = %v", *rel.TwitchTier)
	}
	for _, bad := range []any{-1, 4} {
		e.want(422, e.do(a, "PATCH", path, obj{"twitchTier": bad}, nil), "bad tier")
	}
	e.want(200, e.do(a, "PATCH", path, obj{"twitchTier": 0}, &rel), "members only")
	if rel.TwitchTier == nil || *rel.TwitchTier != 0 {
		t.Fatalf("members only = %+v", rel)
	}
	e.want(200, e.do(a, "PATCH", path, obj{"title": "Renamed"}, &rel), "untouched tier")
	if rel.TwitchTier == nil || *rel.TwitchTier != 0 {
		t.Fatalf("tier after a title change = %+v", rel.TwitchTier)
	}
	e.want(200, e.do(a, "PATCH", path, obj{"twitchTier": nil}, &rel), "default tier")
	if rel.TwitchTier != nil {
		t.Fatalf("default = %v", *rel.TwitchTier)
	}
	var made Release
	e.want(200, e.do(a, "POST", "/api/artist/releases", obj{"title": "Tiered", "kind": "single", "twitchTier": 3}, &made), "create with tier")
	if made.TwitchTier == nil || *made.TwitchTier != 3 {
		t.Fatalf("created tier = %+v", made.TwitchTier)
	}

	// Patron rule: the same shape, in cents.
	for _, bad := range []any{-1, 2000000} {
		e.want(422, e.do(a, "PATCH", path, obj{"patreonMinCents": bad}, nil), "bad amount")
	}
	e.want(200, e.do(a, "PATCH", path, obj{"patreonMinCents": 1000}, &rel), "patron amount")
	if rel.PatreonMinCents == nil || *rel.PatreonMinCents != 1000 || rel.TwitchTier != nil {
		t.Fatalf("patron amount = %+v", rel)
	}
	e.want(200, e.do(a, "PATCH", path, obj{"title": "Renamed"}, &rel), "untouched amount")
	if rel.PatreonMinCents == nil || *rel.PatreonMinCents != 1000 {
		t.Fatalf("amount after a title change = %+v", rel.PatreonMinCents)
	}
	e.want(200, e.do(a, "PATCH", path, obj{"patreonMinCents": nil}, &rel), "artist's rule")
	if rel.PatreonMinCents != nil {
		t.Fatalf("artist's rule = %v", *rel.PatreonMinCents)
	}
	e.want(200, e.do(a, "POST", "/api/artist/releases", obj{"title": "Patrons", "kind": "single", "patreonMinCents": 0}, &made), "create members only")
	if made.PatreonMinCents == nil || *made.PatreonMinCents != 0 {
		t.Fatalf("created amount = %+v", made.PatreonMinCents)
	}

	// Artist B cannot see, edit or delete it.
	e.want(404, e.do(b, "PATCH", path, obj{"title": "Stolen"}, nil), "foreign patch")
	e.want(404, e.do(fresh(b), "DELETE", path, nil, nil), "foreign delete")
	var title string
	e.scan(&title, `SELECT title FROM releases WHERE id = $1`, rel.ID)
	if title != "Renamed" {
		t.Fatalf("title changed to %q", title)
	}
	var own List[Release]
	e.want(200, e.do(b, "GET", "/api/artist/releases", nil, &own), "b's releases")
	if len(own.Items) != 0 {
		t.Fatalf("b sees %+v", own.Items)
	}

	// An empty release needs a fresh confirmation too, and is then gone.
	e.want(403, e.do(a, "DELETE", path, nil, nil), "delete without confirmation")
	e.want(404, e.do(fresh(b), "DELETE", path, nil, nil), "foreign delete, confirmed")
	e.want(204, e.do(fresh(a), "DELETE", path, nil, nil), "delete")
	e.want(404, e.do(fresh(a), "DELETE", path, nil, nil), "delete again")
	if n := e.count(`SELECT count(*) FROM releases WHERE id = $1`, rel.ID); n != 0 {
		t.Fatalf("empty release kept (%d rows)", n)
	}
}

func TestDeleteReleaseWithdrawsItsTracks(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	rel := e.release(a, "Album", "1 hour")
	live := e.track(a, &rel, "Live", "live", 1)
	down := e.track(a, &rel, "Down", "taken_down", 2)
	draft := e.track(a, &rel, "Draft", "pending_upload", 3)
	keep := e.release(a, "Other", "2 hours")
	kept := e.track(a, &keep, "Kept", "live", 1)
	e.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id) VALUES ($1, $2, $3)`, a.UserID, live, a.ArtistID)
	path := "/api/artist/releases/" + rel.String()

	var body struct{ Error web.Error }
	e.want(403, e.do(a, "DELETE", path, nil, &body), "delete without confirmation")
	if body.Error.Code != "confirmation_required" {
		t.Fatalf("error = %+v", body.Error)
	}
	stale := a
	stale.ConfirmedAt = time.Now().Add(-web.FreshWindow - time.Minute)
	e.want(403, e.do(stale, "DELETE", path, nil, nil), "delete with stale confirmation")
	e.want(200, e.do(anon, "GET", "/api/releases/"+rel.String(), nil, nil), "still public")

	e.want(204, e.do(fresh(a), "DELETE", path, nil, nil), "delete")

	// Uploaded tracks and the release are kept as withdrawn rows, with their
	// status and play history; the never-uploaded draft is really gone.
	if n := e.count(`SELECT count(*) FROM tracks WHERE id IN ($1, $2) AND deleted_at IS NOT NULL AND release_id = $3`, live, down, rel); n != 2 {
		t.Fatalf("%d withdrawn tracks, want 2", n)
	}
	if n := e.count(`SELECT count(*) FROM tracks WHERE id = $1`, draft); n != 0 {
		t.Fatalf("draft kept")
	}
	if n := e.count(`SELECT count(*) FROM releases WHERE id = $1 AND deleted_at IS NOT NULL`, rel); n != 1 {
		t.Fatalf("release not withdrawn")
	}
	if n := e.count(`SELECT count(*) FROM tracks WHERE id = $1 AND status = 'taken_down'`, down); n != 1 {
		t.Fatalf("taken_down status lost")
	}
	if n := e.count(`SELECT count(*) FROM play_sessions WHERE track_id = $1`, live); n != 1 {
		t.Fatalf("play history lost")
	}

	// Hidden from every route, public and owner.
	e.want(404, e.do(anon, "GET", "/api/releases/"+rel.String(), nil, nil), "public release")
	e.want(404, e.do(anon, "GET", "/api/tracks/"+live.String(), nil, nil), "public track")
	e.want(404, e.do(a, "GET", "/api/artist/tracks/"+live.String(), nil, nil), "owner track")
	e.want(404, e.do(a, "PATCH", "/api/artist/tracks/"+live.String(), obj{"title": "x"}, nil), "patch withdrawn track")
	e.want(404, e.do(a, "PATCH", path, obj{"title": "x"}, nil), "patch withdrawn release")
	e.want(404, e.do(fresh(a), "DELETE", path, nil, nil), "delete again")
	e.want(404, e.do(fresh(a), "DELETE", "/api/artist/tracks/"+live.String(), nil, nil), "delete withdrawn track")
	e.want(422, e.do(a, "PATCH", "/api/artist/tracks/"+kept.String(), obj{"releaseId": rel}, nil), "move into withdrawn release")
	var releases List[Release]
	for _, p := range []string{"/api/browse/recent", "/api/artist/releases"} {
		e.want(200, e.do(a, "GET", p, nil, &releases), p)
		if len(releases.Items) != 1 || releases.Items[0].ID != keep {
			t.Fatalf("%s = %+v", p, releases.Items)
		}
	}
	var tracks List[Track]
	e.want(200, e.do(a, "GET", "/api/artist/tracks", nil, &tracks), "own tracks")
	if len(tracks.Items) != 1 || tracks.Items[0].ID != kept {
		t.Fatalf("own tracks = %+v", tracks.Items)
	}
	var page ArtistPage
	e.want(200, e.do(anon, "GET", "/api/artists/alpha", nil, &page), "page")
	if len(page.Releases) != 1 || len(page.Tracks) != 0 {
		t.Fatalf("page = %+v", page)
	}

	// An artist whose only live tracks are withdrawn leaves the directory.
	e.want(204, e.do(fresh(a), "DELETE", "/api/artist/releases/"+keep.String(), nil, nil), "delete other")
	var artists List[ArtistCard]
	e.want(200, e.do(anon, "GET", "/api/artists", nil, &artists), "artists")
	if len(artists.Items) != 0 {
		t.Fatalf("artists = %+v", artists.Items)
	}
}

func TestTrackCRUDAndOwnership(t *testing.T) {
	e := newEnv(t, 10)
	a, b := e.artist("alpha", "Alpha"), e.artist("bravo", "Bravo")
	relA, relB := e.release(a, "A", "1 hour"), e.release(b, "B", "1 hour")

	var tr Track
	e.want(200, e.do(a, "POST", "/api/artist/tracks", obj{"title": "Standalone"}, &tr), "create standalone")
	if tr.Status != "pending_upload" || tr.ReleaseID != nil || tr.Position != 1 || tr.PreviewURL != nil ||
		tr.ArtworkURL != nil || tr.Credits == nil || tr.Artist.Slug != "alpha" {
		t.Fatalf("created = %+v", tr)
	}
	e.want(200, e.do(a, "POST", "/api/artist/tracks", obj{"title": "One", "releaseId": relA,
		"credits": []obj{{"role": "writer", "name": "Ann"}}}, &tr), "create in release")
	if tr.Position != 1 || *tr.ReleaseID != relA || len(tr.Credits) != 1 || tr.Credits[0].Name != "Ann" ||
		tr.ArtworkURL == nil {
		t.Fatalf("created = %+v", tr)
	}
	var two Track
	e.want(200, e.do(a, "POST", "/api/artist/tracks", obj{"title": "Two", "releaseId": relA}, &two), "create second")
	if two.Position != 2 {
		t.Fatalf("auto position = %d", two.Position)
	}

	e.want(422, e.do(a, "POST", "/api/artist/tracks", obj{"title": "x", "releaseId": relB}, nil), "foreign release")
	e.want(422, e.do(a, "POST", "/api/artist/tracks", obj{"title": " "}, nil), "blank title")
	e.want(422, e.do(a, "POST", "/api/artist/tracks", obj{"title": "x", "position": 0}, nil), "bad position")
	e.want(422, e.do(a, "POST", "/api/artist/tracks", obj{"title": "x", "credits": []obj{{"role": "", "name": "n"}}}, nil), "bad credit")
	e.want(400, e.do(a, "POST", "/api/artist/tracks", obj{"title": "x", "status": "live"}, nil), "status on create")

	path := "/api/artist/tracks/" + tr.ID.String()
	e.want(200, e.do(a, "PATCH", path, obj{"title": "Uno", "position": 5}, &tr), "patch")
	if tr.Title != "Uno" || tr.Position != 5 || *tr.ReleaseID != relA || len(tr.Credits) != 1 {
		t.Fatalf("patched = %+v", tr)
	}
	e.want(200, e.do(a, "PATCH", path, obj{"releaseId": nil, "credits": []obj{}}, &tr), "detach")
	if tr.ReleaseID != nil || len(tr.Credits) != 0 || tr.Title != "Uno" {
		t.Fatalf("patched = %+v", tr)
	}
	e.want(422, e.do(a, "PATCH", path, obj{"releaseId": relB}, nil), "move to foreign release")

	// Artist B cannot edit or delete A's track.
	e.want(404, e.do(b, "PATCH", path, obj{"title": "Stolen"}, nil), "foreign patch")
	e.want(404, e.do(b, "DELETE", path, nil, nil), "foreign delete")
	var title string
	e.scan(&title, `SELECT title FROM tracks WHERE id = $1`, tr.ID)
	if title != "Uno" {
		t.Fatalf("title changed to %q", title)
	}

	// Own tracks: by id at any status, and the full list including standalone ones.
	var got Track
	e.want(200, e.do(a, "GET", path, nil, &got), "own track by id")
	if got.ID != tr.ID || got.Status != "pending_upload" {
		t.Fatalf("own track = %+v", got)
	}
	e.want(404, e.do(b, "GET", path, nil, nil), "foreign track by id")
	e.want(404, e.do(anon, "GET", "/api/tracks/"+tr.ID.String(), nil, nil), "draft on the public route")
	var ids []uuid.UUID
	cursor := ""
	for {
		var page List[Track]
		e.want(200, e.do(a, "GET", "/api/artist/tracks?limit=2&cursor="+cursor, nil, &page), "own tracks")
		for _, x := range page.Items {
			ids = append(ids, x.ID)
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if len(ids) != 3 {
		t.Fatalf("own tracks = %v", ids)
	}
	var theirs List[Track]
	e.want(200, e.do(b, "GET", "/api/artist/tracks", nil, &theirs), "b's tracks")
	if len(theirs.Items) != 0 {
		t.Fatalf("b sees %+v", theirs.Items)
	}

	// A draft deletes without a confirmation and leaves no row.
	e.want(204, e.do(a, "DELETE", path, nil, nil), "delete")
	e.want(404, e.do(a, "DELETE", path, nil, nil), "delete again")
	if n := e.count(`SELECT count(*) FROM tracks WHERE id = $1`, tr.ID); n != 0 {
		t.Fatal("draft kept")
	}
}

func TestPatchCannotChangeStatus(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	down := e.track(a, nil, "Down", "taken_down", 1)
	path := "/api/artist/tracks/" + down.String()

	e.want(400, e.do(a, "PATCH", path, obj{"status": "live"}, nil), "patch status")
	var tr Track
	e.want(200, e.do(a, "PATCH", path, obj{"title": "Still down"}, &tr), "patch title")
	var status string
	e.scan(&status, `SELECT status FROM tracks WHERE id = $1`, down)
	if status != "taken_down" || tr.Status != "taken_down" || tr.PreviewURL != nil {
		t.Fatalf("status = %s, response = %+v", status, tr)
	}
}

func TestDeleteTrackWithdraws(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	live := e.track(a, nil, "Live", "live", 1)
	e.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id) VALUES ($1, $2, $3)`, a.UserID, live, a.ArtistID)
	noticed := e.track(a, nil, "Noticed", "taken_down", 1)
	e.exec(`INSERT INTO takedowns (track_id, claimant_name, claimant_email, notice_text) VALUES ($1, 'c', 'c@example.test', 'n')`, noticed)
	failed := e.track(a, nil, "Failed", "failed", 1)
	e.exec(`UPDATE tracks SET original_key = 'originals/x' WHERE id = $1`, failed)
	// A draft a notice already points at cannot be hard-deleted either.
	draft := e.track(a, nil, "Draft", "pending_upload", 1)
	e.exec(`INSERT INTO takedowns (track_id, claimant_name, claimant_email, notice_text) VALUES ($1, 'c', 'c@example.test', 'n')`, draft)

	// Live: confirmation required.
	var body struct{ Error web.Error }
	e.want(403, e.do(a, "DELETE", "/api/artist/tracks/"+live.String(), nil, &body), "live without confirmation")
	if body.Error.Code != "confirmation_required" {
		t.Fatalf("error = %+v", body.Error)
	}
	e.want(200, e.do(anon, "GET", "/api/tracks/"+live.String(), nil, nil), "still public")
	e.want(204, e.do(fresh(a), "DELETE", "/api/artist/tracks/"+live.String(), nil, nil), "live with confirmation")
	e.want(404, e.do(anon, "GET", "/api/tracks/"+live.String(), nil, nil), "withdrawn")

	// Not live: no confirmation needed.
	for _, id := range []uuid.UUID{noticed, failed, draft} {
		e.want(204, e.do(a, "DELETE", "/api/artist/tracks/"+id.String(), nil, nil), "non-live delete")
		e.want(404, e.do(a, "GET", "/api/artist/tracks/"+id.String(), nil, nil), "hidden from owner")
	}
	if n := e.count(`SELECT count(*) FROM tracks WHERE artist_id = $1 AND deleted_at IS NOT NULL`, a.ArtistID); n != 4 {
		t.Fatalf("%d withdrawn rows, want 4", n)
	}
	if n := e.count(`SELECT count(*) FROM tracks WHERE id = $1 AND status = 'taken_down'`, noticed); n != 1 {
		t.Fatal("taken_down status lost")
	}
	if n := e.count(`SELECT (SELECT count(*) FROM takedowns) + (SELECT count(*) FROM play_sessions)`); n != 3 {
		t.Fatalf("%d referencing records left, want 3", n)
	}
}

func TestUploadRules(t *testing.T) {
	e := newEnv(t, 3)
	a, b := e.artist("alpha", "Alpha"), e.artist("bravo", "Bravo")

	// Yesterday's tracks do not count against today.
	e.track(a, nil, "Old", "live", 1)
	e.exec(`UPDATE tracks SET created_at = date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' - interval '1 second'
	        WHERE artist_id = $1`, a.ArtistID)

	for i := 0; i < 3; i++ {
		e.want(200, e.do(a, "POST", "/api/artist/tracks", obj{"title": fmt.Sprint("t", i)}, nil), "within limit")
	}
	var body struct{ Error web.Error }
	e.want(429, e.do(a, "POST", "/api/artist/tracks", obj{"title": "over"}, &body), "over limit")
	if body.Error.Code != "rate_limited" {
		t.Fatalf("error = %+v", body.Error)
	}
	// Withdrawing an uploaded track does not free a slot.
	var mine List[Track]
	e.want(200, e.do(a, "GET", "/api/artist/tracks?limit=1", nil, &mine), "own tracks")
	e.exec(`UPDATE tracks SET status = 'processing', original_key = 'originals/x' WHERE id = $1`, mine.Items[0].ID)
	e.want(204, e.do(a, "DELETE", "/api/artist/tracks/"+mine.Items[0].ID.String(), nil, nil), "withdraw")
	e.want(429, e.do(a, "POST", "/api/artist/tracks", obj{"title": "still over"}, nil), "over limit after withdrawal")
	// The limit is per artist.
	e.want(200, e.do(b, "POST", "/api/artist/tracks", obj{"title": "b"}, nil), "other artist")

	// Terms must have been accepted; suspended artists cannot add tracks.
	e.exec(`UPDATE artists SET terms_accepted_at = NULL WHERE id = $1`, b.ArtistID)
	e.want(403, e.do(b, "POST", "/api/artist/tracks", obj{"title": "no terms"}, nil), "terms not accepted")
	e.exec(`UPDATE artists SET terms_accepted_at = now(), suspended_at = now() WHERE id = $1`, b.ArtistID)
	e.want(403, e.do(b, "POST", "/api/artist/tracks", obj{"title": "suspended"}, nil), "suspended")

	var n int
	e.scan(&n, `SELECT count(*) FROM tracks WHERE artist_id = $1 AND status = 'pending_upload'`, a.ArtistID)
	if n != 2 {
		t.Fatalf("%d pending tracks, want 2", n)
	}
}

func TestURLs(t *testing.T) {
	u := URLs{Base: mediaBase}
	key, bare, empty := "art/x.png", "x.png", ""
	if got := u.Art(&key); *got != mediaBase+"/art/x.png" {
		t.Fatal(*got)
	}
	if got := u.Art(&bare); *got != mediaBase+"/art/x.png" {
		t.Fatal(*got)
	}
	if u.Art(nil) != nil || u.Art(&empty) != nil {
		t.Fatal("want nil")
	}
	id := uuid.New()
	if u.Preview(id, "taken_down", &key) != nil || u.Preview(id, "live", nil) != nil {
		t.Fatal("want nil preview")
	}
}

func TestTrackOwnArtworkTakesPrecedence(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	rel := e.release(a, "First", "1 hour")
	own := e.track(a, &rel, "Own art", "live", 1)
	plain := e.track(a, &rel, "Release art", "live", 2)
	single := e.track(a, nil, "Single", "live", 1)
	e.exec(`UPDATE tracks SET artwork_key = 'art/own.jpg' WHERE id = ANY($1)`, []uuid.UUID{own, single})

	var page ArtistPage
	e.want(200, e.do(anon, "GET", "/api/artists/alpha", nil, &page), "artist page")
	byID := map[uuid.UUID]Track{}
	for _, tr := range append(page.Releases[0].Tracks, page.Tracks...) {
		byID[tr.ID] = tr
	}
	check := func(id uuid.UUID, want string, wantOwn bool) {
		t.Helper()
		tr := byID[id]
		if tr.ArtworkURL == nil || *tr.ArtworkURL != mediaBase+"/"+want || tr.OwnArtwork != wantOwn {
			t.Errorf("%s: artworkUrl = %v, ownArtwork = %v", tr.Title, tr.ArtworkURL, tr.OwnArtwork)
		}
	}
	check(own, "art/own.jpg", true)
	check(plain, "art/cover.jpg", false)
	check(single, "art/own.jpg", true)

	var one Track
	e.want(200, e.do(anon, "GET", "/api/tracks/"+own.String(), nil, &one), "one track")
	if one.ArtworkURL == nil || *one.ArtworkURL != mediaBase+"/art/own.jpg" || !one.OwnArtwork {
		t.Errorf("track page: %+v", one)
	}
}

func TestArtworkColorFollowsArtwork(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	rel := e.release(a, "First", "1 hour")
	e.exec(`UPDATE releases SET artwork_color = '#112233' WHERE id = $1`, rel)
	own := e.track(a, &rel, "Own art", "live", 1)
	plain := e.track(a, &rel, "Release art", "live", 2)
	pending := e.track(a, &rel, "Own art, no colour yet", "live", 3)
	single := e.track(a, nil, "Single", "live", 1)
	bare := e.track(a, nil, "No art", "live", 2)
	e.exec(`UPDATE tracks SET artwork_key = 'art/own.jpg', artwork_color = '#aa0000' WHERE id = ANY($1)`, []uuid.UUID{own, single})
	e.exec(`UPDATE tracks SET artwork_key = 'art/pending.jpg' WHERE id = $1`, pending)
	// A colour left on a track without artwork never shows.
	e.exec(`UPDATE tracks SET artwork_color = '#00ff00' WHERE id = $1`, bare)

	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	want := map[uuid.UUID]string{own: "#aa0000", plain: "#112233", pending: "<nil>", single: "#aa0000", bare: "<nil>"}
	checkAll := func(where string, tracks []Track) {
		t.Helper()
		for _, tr := range tracks {
			if w, ok := want[tr.ID]; ok && str(tr.ArtworkColor) != w {
				t.Errorf("%s: %s: artworkColor = %s, want %s", where, tr.Title, str(tr.ArtworkColor), w)
			}
		}
	}

	var page ArtistPage
	e.want(200, e.do(anon, "GET", "/api/artists/alpha", nil, &page), "artist page")
	if len(page.Releases) != 1 || str(page.Releases[0].ArtworkColor) != "#112233" {
		t.Fatalf("release colour = %+v", page.Releases)
	}
	checkAll("artist page", append(page.Releases[0].Tracks, page.Tracks...))
	if page.ImageColor != nil {
		t.Errorf("imageColor without a photo = %s", *page.ImageColor)
	}
	e.exec(`UPDATE artists SET image_key = 'art/me.jpg', image_color = '#445566' WHERE id = $1`, a.ArtistID)
	var withPhoto ArtistPage
	e.want(200, e.do(anon, "GET", "/api/artists/alpha", nil, &withPhoto), "artist page with photo")
	if str(withPhoto.ImageColor) != "#445566" {
		t.Errorf("imageColor = %s", str(withPhoto.ImageColor))
	}
	if len(page.Releases[0].Tracks)+len(page.Tracks) != 5 {
		t.Fatalf("tracks: %d + %d", len(page.Releases[0].Tracks), len(page.Tracks))
	}

	var r Release
	e.want(200, e.do(anon, "GET", "/api/releases/"+rel.String(), nil, &r), "release")
	if str(r.ArtworkColor) != "#112233" {
		t.Errorf("release artworkColor = %s", str(r.ArtworkColor))
	}
	checkAll("release", r.Tracks)

	for id := range want {
		var one Track
		e.want(200, e.do(anon, "GET", "/api/tracks/"+id.String(), nil, &one), "one track")
		checkAll("track page", []Track{one})
	}

	// Absent from the JSON when unknown.
	var raw map[string]any
	e.want(200, e.do(anon, "GET", "/api/tracks/"+pending.String(), nil, &raw), "raw track")
	if _, ok := raw["artworkColor"]; ok {
		t.Errorf("artworkColor present without a colour: %v", raw)
	}
}

func TestReleaseAsSingle(t *testing.T) {
	e := newEnv(t, 10)
	a, b := e.artist("alpha", "Alpha"), e.artist("bravo", "Bravo")
	song := e.track(a, nil, "Lighthouse", "live", 0)
	e.exec(`UPDATE tracks SET artwork_key = 'art/11111111-1111-1111-1111-111111111111.jpg', artwork_color = '#abcdef' WHERE id = $1`, song)
	path := "/api/artist/tracks/" + song.String() + "/single"

	e.want(404, e.do(b, "POST", path, obj{}, nil), "someone else's track")
	e.want(422, e.do(a, "POST", path, obj{"title": "  "}, nil), "blank title")
	e.want(422, e.do(a, "POST", path, obj{"releaseDate": "soon"}, nil), "bad date")

	var rel Release
	e.want(200, e.do(a, "POST", path, obj{}, &rel), "release as single")
	if rel.Title != "Lighthouse" || rel.Kind != "single" || len(rel.Tracks) != 1 || rel.Tracks[0].ID != song ||
		rel.Tracks[0].Position != 1 || rel.ArtworkURL == nil || rel.ReleaseDate != nil {
		t.Fatalf("single = %+v", rel)
	}
	// The artwork moved to the release; the track shows it from there.
	if rel.Tracks[0].OwnArtwork || rel.Tracks[0].ArtworkURL == nil || *rel.Tracks[0].ArtworkURL != *rel.ArtworkURL {
		t.Fatalf("track artwork = %+v", rel.Tracks[0])
	}
	if n := e.count(`SELECT count(*) FROM tracks WHERE id = $1 AND artwork_key IS NULL`, song); n != 1 {
		t.Fatal("the artwork key is shared, not moved")
	}
	// Its colour moved with it.
	if rel.ArtworkColor == nil || *rel.ArtworkColor != "#abcdef" || rel.Tracks[0].ArtworkColor == nil || *rel.Tracks[0].ArtworkColor != "#abcdef" {
		t.Fatalf("colour after release as single: %v %v", rel.ArtworkColor, rel.Tracks[0].ArtworkColor)
	}
	if n := e.count(`SELECT count(*) FROM tracks WHERE id = $1 AND artwork_color IS NULL`, song); n != 1 {
		t.Fatal("the track kept the colour of artwork it no longer has")
	}
	e.want(409, e.do(a, "POST", path, obj{}, nil), "already in a release")

	// A title and date of its own; no artwork to move.
	other := e.track(a, nil, "Untitled 4", "pending_upload", 0)
	e.want(200, e.do(a, "POST", "/api/artist/tracks/"+other.String()+"/single", obj{"title": "Night Swim", "releaseDate": "2027-01-15"}, &rel), "with a title")
	if rel.Title != "Night Swim" || rel.ReleaseDate == nil || *rel.ReleaseDate != "2027-01-15" || rel.ArtworkURL != nil {
		t.Fatalf("titled single = %+v", rel)
	}

	down := e.track(a, nil, "Gone", "taken_down", 0)
	e.want(409, e.do(a, "POST", "/api/artist/tracks/"+down.String()+"/single", obj{}, nil), "taken down")
}
