package stations

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/danotchuuy/radio/internal/app"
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

func (e *env) scanIDs(out *[]uuid.UUID) {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT id FROM tracks ORDER BY created_at, id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			e.t.Fatal(err)
		}
		*out = append(*out, id)
	}
}

func (e *env) user() web.Identity {
	id := uuid.New()
	e.exec(`INSERT INTO users (id, email) VALUES ($1, $2)`, id, id.String()+"@example.test")
	return web.Identity{UserID: id}
}

func (e *env) artist(slug string) uuid.UUID {
	u := e.user()
	id := uuid.New()
	e.exec(`INSERT INTO artists (id, user_id, slug, name, terms_accepted_at) VALUES ($1, $2, $3, $4, now())`, id, u.UserID, slug, slug)
	return id
}

// release makes a release with genres and n live tracks.
func (e *env) release(artist uuid.UUID, title string, genres []string, n int) (uuid.UUID, []uuid.UUID) {
	rid := uuid.New()
	e.exec(`INSERT INTO releases (id, artist_id, title, kind, genres) VALUES ($1, $2, $3, 'album', $4)`, rid, artist, title, genres)
	var ids []uuid.UUID
	for i := range n {
		id := uuid.New()
		e.exec(`INSERT INTO tracks (id, artist_id, release_id, title, position, status, preview_key, duration_ms)
		        VALUES ($1, $2, $3, $4, $5, 'live', 'p', 180000)`, id, artist, rid, title+" "+string(rune('A'+i)), i+1)
		ids = append(ids, id)
	}
	return rid, ids
}

func (e *env) do(who web.Identity, method, path string, body, out any) int {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req = req.WithContext(web.WithIdentity(req.Context(), who))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if out != nil && rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			e.t.Fatalf("%s %s: %q: %v", method, path, rec.Body.String(), err)
		}
	}
	return rec.Code
}

type batch struct {
	Seed  seedJSON
	Items []struct {
		Track struct {
			ID     uuid.UUID
			Title  string
			Artist struct{ ID uuid.UUID }
		}
		Reason Reason
	}
}

func TestStation(t *testing.T) {
	e := newEnv(t)
	folkA, folkB, folkC, metal := e.artist("folk-a"), e.artist("folk-b"), e.artist("folk-c"), e.artist("metal")
	_, seedTracks := e.release(folkA, "Coast", []string{"folk", "acoustic"}, 6)
	e.release(folkB, "Hills", []string{"folk"}, 6)
	e.release(folkC, "Rivers", []string{"folk", "acoustic"}, 6)
	_, loud := e.release(metal, "Loud", []string{"metal"}, 6)
	me := e.user()

	var b batch
	if code := e.do(me, "POST", "/api/stations/next", map[string]any{"seed": "track:" + seedTracks[0].String()}, &b); code != 200 {
		t.Fatalf("next: %d", code)
	}
	if b.Seed.Kind != "track" || b.Seed.Title != "Coast A" || len(b.Items) != batchSize {
		t.Fatalf("seed %+v, %d items", b.Seed, len(b.Items))
	}
	if b.Items[0].Track.ID != seedTracks[0] || b.Items[0].Reason.Kind != "seed" {
		t.Fatalf("first item %+v", b.Items[0])
	}
	perArtist := map[uuid.UUID]int{}
	seen := map[uuid.UUID]bool{}
	discovery := 0
	for i, it := range b.Items {
		if seen[it.Track.ID] {
			t.Fatalf("track twice: %s", it.Track.Title)
		}
		seen[it.Track.ID] = true
		perArtist[it.Track.Artist.ID]++
		if i > 0 && it.Track.Artist.ID == b.Items[i-1].Track.Artist.ID {
			t.Fatalf("same artist twice in a row at %d", i)
		}
		if it.Reason.Kind == "discovery" {
			discovery++
			if it.Track.Artist.ID != metal {
				t.Fatalf("discovery pick shares genres: %+v", it)
			}
		}
		if it.Reason.Kind == "shared_genres" && len(it.Reason.Genres) == 0 {
			t.Fatalf("no shared genres given: %+v", it)
		}
	}
	// 4 artists × at most 3 is 12, so the batch of 20 widens past the per-artist limit,
	// but discovery is limited to what is left after the close matches.
	if discovery < 1 {
		t.Fatalf("no discovery picks: %v", perArtist)
	}

	// Exclude what was queued; thumbs down drops a track, thumbs up keeps one coming.
	var queued []uuid.UUID
	for _, it := range b.Items {
		queued = append(queued, it.Track.ID)
	}
	if code := e.do(me, "PUT", "/api/me/ratings/"+loud[0].String(), map[string]any{"rating": -1}, nil); code != 204 {
		t.Fatalf("thumbs down: %d", code)
	}
	if code := e.do(me, "PUT", "/api/me/ratings/"+seedTracks[1].String(), map[string]any{"rating": 2}, nil); code != 422 {
		t.Fatalf("bad rating: %d", code)
	}
	if code := e.do(me, "PUT", "/api/me/ratings/"+uuid.NewString(), map[string]any{"rating": 1}, nil); code != 404 {
		t.Fatalf("unknown track: %d", code)
	}
	if code := e.do(web.Identity{}, "PUT", "/api/me/ratings/"+loud[1].String(), map[string]any{"rating": 1}, nil); code != 401 {
		t.Fatalf("signed out: %d", code)
	}
	var b2 batch
	e.do(me, "POST", "/api/stations/next", map[string]any{"seed": "track:" + seedTracks[0].String(), "exclude": queued}, &b2)
	for _, it := range b2.Items {
		if seen[it.Track.ID] || it.Track.ID == loud[0] {
			t.Fatalf("second batch repeats or plays a thumbs-down track: %s", it.Track.Title)
		}
	}
	var ratings struct{ Ratings map[string]int }
	e.do(me, "GET", "/api/me/ratings?ids="+loud[0].String()+","+loud[1].String(), nil, &ratings)
	if len(ratings.Ratings) != 1 || ratings.Ratings[loud[0].String()] != -1 {
		t.Fatalf("ratings %v", ratings.Ratings)
	}
	e.do(me, "PUT", "/api/me/ratings/"+loud[0].String(), map[string]any{"rating": 0}, nil)
	ratings.Ratings = nil
	e.do(me, "GET", "/api/me/ratings?ids="+loud[0].String(), nil, &ratings)
	if len(ratings.Ratings) != 0 {
		t.Fatalf("cleared %v", ratings.Ratings)
	}

	// Recently played tracks are left out for that listener.
	e.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, last_heartbeat_at) VALUES ($1, $2, $3, now(), now())`, me.UserID, seedTracks[2], folkA)
	e.do(me, "POST", "/api/stations/next", map[string]any{"seed": "artist:folk-a"}, &b)
	if b.Seed.Title != "folk-a" || len(b.Seed.Genres) != 2 {
		t.Fatalf("artist seed %+v", b.Seed)
	}
	for _, it := range b.Items {
		if it.Track.ID == seedTracks[2] {
			t.Fatal("recently played track queued")
		}
	}

	// A track station started from a recently played track still starts with it.
	e.do(me, "POST", "/api/stations/next", map[string]any{"seed": "track:" + seedTracks[2].String()}, &b)
	if b.Items[0].Track.ID != seedTracks[2] {
		t.Fatalf("seed track left out: %+v", b.Items[0])
	}
	// When everything has been queued the station keeps going, but not with the last 20.
	var all []uuid.UUID
	e.scanIDs(&all)
	var more batch
	e.do(me, "POST", "/api/stations/next", map[string]any{"seed": "genre:folk", "exclude": all}, &more)
	if len(more.Items) == 0 {
		t.Fatal("station stopped")
	}
	lastTwenty := map[uuid.UUID]bool{}
	for _, id := range all[len(all)-20:] {
		lastTwenty[id] = true
	}
	for _, it := range more.Items {
		if lastTwenty[it.Track.ID] {
			t.Fatalf("replayed a track from the last 20: %s", it.Track.Title)
		}
	}

	// Genre and release seeds; unknown seeds.
	e.do(me, "POST", "/api/stations/next", map[string]any{"seed": "genre:metal"}, &b)
	if b.Seed.Title != "Metal" || b.Items[0].Track.Artist.ID != metal {
		t.Fatalf("genre seed %+v first %+v", b.Seed, b.Items[0])
	}
	for _, s := range []string{"genre:polka", "track:" + uuid.NewString(), "artist:nobody", "release:nope"} {
		if code := e.do(me, "POST", "/api/stations/next", map[string]any{"seed": s}, nil); code != 404 {
			t.Fatalf("%s: %d", s, code)
		}
	}
	if code := e.do(me, "POST", "/api/stations/next", map[string]any{"seed": "mood:happy"}, nil); code != 422 {
		t.Fatalf("bad kind: %d", code)
	}
	// Signed-out visitors can listen to a station too (they hear previews).
	if code := e.do(web.Identity{}, "POST", "/api/stations/next", map[string]any{"seed": "genre:folk"}, &b); code != 200 || len(b.Items) == 0 {
		t.Fatalf("signed out: %d", code)
	}

	// The admin data page.
	var data map[string]any
	if code := e.do(web.Identity{UserID: e.user().UserID, IsAdmin: true}, "GET", "/api/admin/stations/data", nil, &data); code != 200 || data["behaviourMatching"] != false {
		t.Fatalf("data %d %v", code, data)
	}
	if err := e.m.ForgetUser(context.Background(), me.UserID); err != nil {
		t.Fatal(err)
	}
}
