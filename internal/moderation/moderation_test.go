package moderation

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
	"github.com/danotchuuy/radio/internal/catalog"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/testdb"
	"github.com/danotchuuy/radio/internal/web"
)

type env struct {
	t     *testing.T
	pool  *pgxpool.Pool
	mod   *Module
	mux   *http.ServeMux
	admin web.Identity
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testdb.New(t)
	e := &env{t: t, pool: pool, mux: http.NewServeMux()}
	e.mod = New(&app.Deps{Cfg: &config.Config{MediaBaseURL: "https://media.test"}, Pool: pool})
	e.mod.IntakeLimit = 1000
	e.mod.Routes(e.mux)
	e.admin = web.Identity{UserID: uuid.New(), IsAdmin: true}
	e.exec(`INSERT INTO users (id, email, is_admin) VALUES ($1, 'admin@example.test', true)`, e.admin.UserID)
	return e
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("exec %s: %v", sql, err)
	}
}

func (e *env) scan(sql string, args []any, dest ...any) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(dest...); err != nil {
		e.t.Fatalf("query %s: %v", sql, err)
	}
}

func (e *env) artist(slug string) web.Identity {
	e.t.Helper()
	uid, aid := uuid.New(), uuid.New()
	e.exec(`INSERT INTO users (id, email) VALUES ($1, $2)`, uid, slug+"@example.test")
	e.exec(`INSERT INTO artists (id, user_id, slug, name, terms_accepted_at) VALUES ($1, $2, $3, $4, now())`, aid, uid, slug, slug)
	return web.Identity{UserID: uid, ArtistID: aid}
}

// track inserts a track; converted says whether it has HLS output.
func (e *env) track(artist web.Identity, status string, converted bool) uuid.UUID {
	e.t.Helper()
	id := uuid.New()
	var hls, preview *string
	if converted {
		h, p := "hls/"+id.String(), "previews/"+id.String()+".mp3"
		hls, preview = &h, &p
	}
	e.exec(`INSERT INTO tracks (id, artist_id, title, status, hls_prefix, preview_key) VALUES ($1, $2, 'Song', $3, $4, $5)`,
		id, artist.ArtistID, status, hls, preview)
	return id
}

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

type obj = map[string]any

var anon web.Identity

func notice(track uuid.UUID) obj {
	return obj{"trackId": track, "claimantName": "Rights Holder", "claimantEmail": "rights@example.test",
		"noticeText": "This recording is mine.", "swornStatement": true}
}

// file submits a notice through the public route and returns its id.
func (e *env) file(track uuid.UUID) uuid.UUID {
	e.t.Helper()
	e.want(202, e.do(anon, "POST", "/api/takedowns", notice(track), nil), "file notice")
	var id uuid.UUID
	e.scan(`SELECT id FROM takedowns WHERE track_id = $1 ORDER BY received_at DESC, id LIMIT 1`, []any{track}, &id)
	return id
}

func (e *env) act(id uuid.UUID, action, note string) (Takedown, int) {
	e.t.Helper()
	var td Takedown
	code := e.do(e.admin, "POST", "/api/admin/takedowns/"+id.String()+"/action", obj{"action": action, "note": note}, &td)
	return td, code
}

func (e *env) trackStatus(id uuid.UUID) string {
	e.t.Helper()
	var s string
	e.scan(`SELECT status FROM tracks WHERE id = $1`, []any{id}, &s)
	return s
}

func (e *env) strikes(a web.Identity) (int, bool) {
	e.t.Helper()
	var n int
	var suspended *time.Time
	e.scan(`SELECT strikes, suspended_at FROM artists WHERE id = $1`, []any{a.ArtistID}, &n, &suspended)
	return n, suspended != nil
}

func (e *env) auditCount(action, subjectID string) int {
	e.t.Helper()
	var n int
	e.scan(`SELECT count(*) FROM audit_entries WHERE action = $1 AND subject_id = $2`, []any{action, subjectID}, &n)
	return n
}

func TestIntakeValidation(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	track := e.track(a, "live", true)

	cases := map[string]func(obj){
		"unsworn":       func(o obj) { o["swornStatement"] = false },
		"missing sworn": func(o obj) { delete(o, "swornStatement") },
		"no name":       func(o obj) { o["claimantName"] = "  " },
		"bad email":     func(o obj) { o["claimantEmail"] = "not-an-email" },
		"no text":       func(o obj) { o["noticeText"] = "" },
		"bad track id":  func(o obj) { o["trackId"] = "nope" },
		"unknown track": func(o obj) { o["trackId"] = uuid.New() },
	}
	for name, change := range cases {
		body := notice(track)
		change(body)
		e.want(422, e.do(anon, "POST", "/api/takedowns", body, nil), name)
	}
	var n int
	e.scan(`SELECT count(*) FROM takedowns`, nil, &n)
	if n != 0 {
		t.Fatalf("%d takedowns stored from invalid notices", n)
	}

	id := e.file(track)
	var status, email string
	e.scan(`SELECT status, claimant_email FROM takedowns WHERE id = $1`, []any{id}, &status, &email)
	if status != "received" || email != "rights@example.test" {
		t.Fatalf("stored status %q email %q", status, email)
	}
	// Filing a notice does not by itself take the track down.
	if s := e.trackStatus(track); s != "live" {
		t.Fatalf("track status %q", s)
	}
}

func TestIntakeRateLimit(t *testing.T) {
	e := newEnv(t)
	track := e.track(e.artist("alpha"), "live", true)
	e.mod.IntakeLimit = 2
	now := time.Now()
	e.mod.now = func() time.Time { return now }

	post := func(addr string) int {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(notice(track))
		req := httptest.NewRequest("POST", "/api/takedowns", &buf)
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		e.mux.ServeHTTP(rec, req)
		return rec.Code
	}
	e.want(202, post("203.0.113.5:1000"), "first")
	e.want(202, post("203.0.113.5:2000"), "second, other port")
	e.want(429, post("203.0.113.5:3000"), "third")
	e.want(202, post("203.0.113.9:1000"), "other address")
	now = now.Add(e.mod.IntakeWindow + time.Second)
	e.want(202, post("203.0.113.5:4000"), "after the window")
}

func TestGuards(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	id := e.file(e.track(a, "live", true))
	action := "/api/admin/takedowns/" + id.String() + "/action"

	e.want(401, e.do(anon, "GET", "/api/admin/takedowns", nil, nil), "anonymous list")
	e.want(403, e.do(a, "GET", "/api/admin/takedowns", nil, nil), "artist list")
	e.want(403, e.do(a, "POST", action, obj{"action": "reject", "note": ""}, nil), "artist action")
	e.want(401, e.do(anon, "GET", "/api/artist/takedowns", nil, nil), "anonymous artist list")
	e.want(403, e.do(e.admin, "GET", "/api/artist/takedowns", nil, nil), "admin without artist profile")
	if n := e.auditCount("takedown.reject", id.String()); n != 0 {
		t.Fatalf("%d audit entries from refused action", n)
	}
}

func TestLifecycle(t *testing.T) {
	e := newEnv(t)
	a, b := e.artist("alpha"), e.artist("bravo")
	track := e.track(a, "live", true)
	id := e.file(track)

	// Admin list, filtered by status.
	var list catalog.List[Takedown]
	e.want(200, e.do(e.admin, "GET", "/api/admin/takedowns?status=received", nil, &list), "list received")
	if len(list.Items) != 1 || list.Items[0].ID != id || list.Items[0].Track.ID != track ||
		list.Items[0].Track.Artist.Slug != "alpha" || list.Items[0].ClaimantName != "Rights Holder" {
		t.Fatalf("list = %+v", list.Items)
	}
	e.want(200, e.do(e.admin, "GET", "/api/admin/takedowns?status=removed", nil, &list), "list removed")
	if len(list.Items) != 0 {
		t.Fatalf("removed list = %+v", list.Items)
	}
	e.want(422, e.do(e.admin, "GET", "/api/admin/takedowns?status=bogus", nil, nil), "bad status filter")

	// A counter-notice needs a removal first.
	counter := "/api/artist/takedowns/" + id.String() + "/counter-notice"
	e.want(409, e.do(a, "POST", counter, obj{"text": "It is mine."}, nil), "counter-notice before removal")

	// Remove.
	e.want(422, e.do(e.admin, "POST", "/api/admin/takedowns/"+id.String()+"/action", obj{"action": "delete", "note": ""}, nil), "bad action")
	e.want(404, e.do(e.admin, "POST", "/api/admin/takedowns/"+uuid.NewString()+"/action", obj{"action": "remove", "note": ""}, nil), "unknown takedown")
	td, code := e.act(id, "remove", "valid notice")
	e.want(200, code, "remove")
	if td.Status != "removed" || td.ActionNote != "valid notice" || td.Track.Status != "taken_down" || td.Track.PreviewURL != nil {
		t.Fatalf("after remove = %+v", td)
	}
	if s := e.trackStatus(track); s != "taken_down" {
		t.Fatalf("track status %q", s)
	}
	if n, suspended := e.strikes(a); n != 1 || suspended {
		t.Fatalf("strikes %d suspended %v", n, suspended)
	}
	var by uuid.UUID
	e.scan(`SELECT action_by FROM takedowns WHERE id = $1 AND action_at IS NOT NULL`, []any{id}, &by)
	if by != e.admin.UserID {
		t.Fatalf("action_by = %s", by)
	}
	var actor string
	var actorID uuid.UUID
	var details []byte
	e.scan(`SELECT actor, actor_user_id, details FROM audit_entries WHERE action = 'takedown.remove' AND subject_type = 'takedown' AND subject_id = $1`,
		[]any{id.String()}, &actor, &actorID, &details)
	var d map[string]any
	_ = json.Unmarshal(details, &d)
	if actor != "admin" || actorID != e.admin.UserID || d["trackId"] != track.String() || d["note"] != "valid notice" || d["strikes"] != float64(1) {
		t.Fatalf("audit actor %q %s details %s", actor, actorID, details)
	}
	_, code = e.act(id, "remove", "again")
	e.want(409, code, "remove twice")
	_, code = e.act(id, "reject", "")
	e.want(409, code, "reject after removal")
	if n, _ := e.strikes(a); n != 1 {
		t.Fatalf("strikes after refused actions = %d", n)
	}

	// The artist sees it; another artist does not and cannot answer it.
	e.want(200, e.do(a, "GET", "/api/artist/takedowns", nil, &list), "artist list")
	if len(list.Items) != 1 || list.Items[0].ID != id || list.Items[0].CounterNotice != nil {
		t.Fatalf("artist list = %+v", list.Items)
	}
	e.want(200, e.do(b, "GET", "/api/artist/takedowns", nil, &list), "other artist list")
	if len(list.Items) != 0 {
		t.Fatalf("other artist sees %+v", list.Items)
	}
	e.want(404, e.do(b, "POST", counter, obj{"text": "Not mine to answer."}, nil), "foreign counter-notice")
	e.want(422, e.do(a, "POST", counter, obj{"text": " "}, nil), "empty counter-notice")

	e.want(200, e.do(a, "POST", counter, obj{"text": "I wrote and recorded this."}, &td), "counter-notice")
	if td.Status != "counter_noticed" || td.CounterNotice == nil || *td.CounterNotice != "I wrote and recorded this." {
		t.Fatalf("after counter-notice = %+v", td)
	}
	// A counter-notice alone does not put the track back.
	if s := e.trackStatus(track); s != "taken_down" {
		t.Fatalf("track status after counter-notice %q", s)
	}
	e.want(409, e.do(a, "POST", counter, obj{"text": "Again."}, nil), "second counter-notice")
	if n := e.auditCount("takedown.counter_notice", id.String()); n != 1 {
		t.Fatalf("%d counter-notice audit entries", n)
	}

	// Restore.
	td, code = e.act(id, "restore", "counter-notice accepted")
	e.want(200, code, "restore")
	if td.Status != "restored" || td.Track.Status != "live" || td.Track.PreviewURL == nil {
		t.Fatalf("after restore = %+v", td)
	}
	if n := e.auditCount("takedown.restore", id.String()); n != 1 {
		t.Fatalf("%d restore audit entries", n)
	}
	_, code = e.act(id, "restore", "")
	e.want(409, code, "restore twice")
}

func TestRejectAndReconsider(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	track := e.track(a, "live", true)
	id := e.file(track)

	td, code := e.act(id, "reject", "not a valid notice")
	e.want(200, code, "reject")
	if td.Status != "rejected" || td.Track.Status != "live" {
		t.Fatalf("after reject = %+v", td)
	}
	if n, _ := e.strikes(a); n != 0 {
		t.Fatalf("strikes = %d", n)
	}
	if n := e.auditCount("takedown.reject", id.String()); n != 1 {
		t.Fatalf("%d reject audit entries", n)
	}
	_, code = e.act(id, "restore", "")
	e.want(409, code, "restore a rejected notice")
	_, code = e.act(id, "remove", "claimant sent proof")
	e.want(200, code, "remove after reject")
	if s := e.trackStatus(track); s != "taken_down" {
		t.Fatalf("track status %q", s)
	}
}

func TestRestoreNeedsConvertedAudio(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	track := e.track(a, "processing", false)
	id := e.file(track)
	_, code := e.act(id, "remove", "")
	e.want(200, code, "remove")
	td, code := e.act(id, "restore", "")
	e.want(200, code, "restore")
	if s := e.trackStatus(track); s == "live" || s == "taken_down" || td.Track.Status != s {
		t.Fatalf("track without HLS output restored to %q (response %q)", s, td.Track.Status)
	}
}

func TestSecondNoticeKeepsTrackDown(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	track := e.track(a, "live", true)
	first, second := e.file(track), e.file(track)
	if first == second {
		t.Fatal("same takedown twice")
	}
	_, code := e.act(first, "remove", "")
	e.want(200, code, "remove first")
	_, code = e.act(second, "remove", "")
	e.want(200, code, "remove second")
	// Same track: one strike.
	if n, _ := e.strikes(a); n != 1 {
		t.Fatalf("strikes = %d, want 1", n)
	}
	_, code = e.act(first, "restore", "")
	e.want(200, code, "restore first")
	if s := e.trackStatus(track); s != "taken_down" {
		t.Fatalf("track %q while another removal stands", s)
	}
	_, code = e.act(second, "restore", "")
	e.want(200, code, "restore second")
	if s := e.trackStatus(track); s != "live" {
		t.Fatalf("track %q after both restored", s)
	}
}

func TestStrikesSuspendArtist(t *testing.T) {
	e := newEnv(t)
	a, b := e.artist("alpha"), e.artist("bravo")
	other := e.track(b, "live", true)

	for i := 1; i <= StrikeThreshold; i++ {
		id := e.file(e.track(a, "live", true))
		_, code := e.act(id, "remove", fmt.Sprint("strike ", i))
		e.want(200, code, "remove")
		n, suspended := e.strikes(a)
		if n != i || suspended != (i >= StrikeThreshold) {
			t.Fatalf("after %d removals: strikes %d suspended %v", i, n, suspended)
		}
	}
	if n := e.auditCount("artist.suspend", a.ArtistID.String()); n != 1 {
		t.Fatalf("%d artist.suspend audit entries", n)
	}
	var removals int
	e.scan(`SELECT count(*) FROM audit_entries WHERE action = 'takedown.remove' AND actor_user_id = $1`, []any{e.admin.UserID}, &removals)
	if removals != StrikeThreshold {
		t.Fatalf("%d takedown.remove audit entries", removals)
	}
	// A further strike keeps the original suspension time and adds no second entry.
	var before, after time.Time
	e.scan(`SELECT suspended_at FROM artists WHERE id = $1`, []any{a.ArtistID}, &before)
	_, code := e.act(e.file(e.track(a, "live", true)), "remove", "")
	e.want(200, code, "fourth removal")
	e.scan(`SELECT suspended_at FROM artists WHERE id = $1`, []any{a.ArtistID}, &after)
	if !before.Equal(after) || e.auditCount("artist.suspend", a.ArtistID.String()) != 1 {
		t.Fatalf("suspension rewritten: %v -> %v", before, after)
	}
	// Nobody else is affected.
	if n, suspended := e.strikes(b); n != 0 || suspended || e.trackStatus(other) != "live" {
		t.Fatalf("other artist affected: strikes %d suspended %v", n, suspended)
	}
}

func TestListPagination(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	track := e.track(a, "live", true)
	var want []uuid.UUID
	for i := 0; i < 5; i++ {
		id := uuid.New()
		e.exec(`INSERT INTO takedowns (id, track_id, claimant_name, claimant_email, notice_text, received_at)
		        VALUES ($1, $2, 'c', 'c@example.test', 'n', now() - $3::interval)`, id, track, fmt.Sprintf("%d minutes", i))
		want = append(want, id) // newest first
	}
	for who, path := range map[*web.Identity]string{&e.admin: "/api/admin/takedowns", &a: "/api/artist/takedowns"} {
		var got []uuid.UUID
		cursor := ""
		for {
			var page catalog.List[Takedown]
			e.want(200, e.do(*who, "GET", path+"?limit=2&cursor="+cursor, nil, &page), path)
			if len(page.Items) > 2 {
				t.Fatalf("page of %d", len(page.Items))
			}
			for _, td := range page.Items {
				got = append(got, td.ID)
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

// The claimant's email must not leak to the artist or into list responses.
func TestClaimantEmailNotExposed(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	e.file(e.track(a, "live", true))
	req := httptest.NewRequest("GET", "/api/artist/takedowns", nil)
	req = req.WithContext(web.WithIdentity(req.Context(), a))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != 200 || bytes.Contains(rec.Body.Bytes(), []byte("rights@example.test")) {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

// Once the artist withdraws a track, a pending notice against it leaves their
// list; a removal that stands stays, and can still be answered. Admins keep
// the whole history.
func TestWithdrawnTracks(t *testing.T) {
	e := newEnv(t)
	a := e.artist("alpha")
	pending := e.file(e.track(a, "live", true))
	removedTrack := e.track(a, "live", true)
	removed := e.file(removedTrack)
	_, code := e.act(removed, "remove", "")
	e.want(200, code, "remove")
	e.exec(`UPDATE tracks SET deleted_at = now() WHERE artist_id = $1`, a.ArtistID)

	var list catalog.List[Takedown]
	e.want(200, e.do(a, "GET", "/api/artist/takedowns", nil, &list), "artist list")
	if len(list.Items) != 1 || list.Items[0].ID != removed {
		t.Fatalf("artist list = %+v", list.Items)
	}
	e.want(200, e.do(e.admin, "GET", "/api/admin/takedowns", nil, &list), "admin list")
	if len(list.Items) != 2 {
		t.Fatalf("admin list = %+v", list.Items)
	}
	e.want(200, e.do(a, "POST", "/api/artist/takedowns/"+removed.String()+"/counter-notice", obj{"text": "Mine."}, nil), "counter-notice")

	// A withdrawn track can still be taken down, and the strike counts.
	_, code = e.act(pending, "remove", "")
	e.want(200, code, "remove withdrawn track")
	if n, _ := e.strikes(a); n != 2 {
		t.Fatalf("strikes = %d", n)
	}
	// Restoring does not undo the artist's withdrawal.
	_, code = e.act(removed, "restore", "")
	e.want(200, code, "restore")
	var withdrawn bool
	e.scan(`SELECT deleted_at IS NOT NULL FROM tracks WHERE id = $1`, []any{removedTrack}, &withdrawn)
	if !withdrawn || e.trackStatus(removedTrack) != "live" {
		t.Fatalf("withdrawn %v status %s", withdrawn, e.trackStatus(removedTrack))
	}
}
