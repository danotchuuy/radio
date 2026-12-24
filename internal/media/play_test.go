package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/danotchuuy/radio/internal/web"
)

func (e *env) play(who web.Identity, track uuid.UUID) string {
	e.t.Helper()
	code, body := e.do(who, "POST", "/api/play/"+track.String(), map[string]any{"device": "web"})
	if code != http.StatusOK {
		e.t.Fatalf("play: %d %v", code, body)
	}
	return body["sessionId"].(string)
}

func (e *env) heartbeat(who web.Identity, session string) (int, map[string]any) {
	e.t.Helper()
	// The browser's numbers are deliberately absurd: they must not matter.
	return e.do(who, "POST", "/api/play/sessions/"+session+"/heartbeat", map[string]any{"positionMs": 99999999, "segment": 5000})
}

// listen sends a heartbeat every step for total, as a playing client would.
func (e *env) listen(who web.Identity, session string, total, step time.Duration) {
	e.t.Helper()
	for done := time.Duration(0); done < total; done += step {
		e.clock.Advance(step)
		if code, body := e.heartbeat(who, session); code != http.StatusOK {
			e.t.Fatalf("heartbeat: %d %v", code, body)
		}
	}
}

func TestAccrue(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s float64) time.Time { return start.Add(time.Duration(s * float64(time.Second))) }
	cases := []struct {
		name       string
		seconds    int
		last, now  float64 // seconds after the session started
		durationMs int
		want       int
		wantLast   float64
	}{
		{"a normal interval", 0, 0, 10, 300_000, 10, 10},
		{"fraction is carried, not lost", 10, 10, 20.7, 300_000, 20, 20},
		{"carried fraction completes a second", 20, 20, 31.4, 300_000, 31, 31},
		{"jitter inside the slack counts in full", 0, 0, 14, 300_000, 14, 14},
		{"a long gap adds only interval plus slack", 20, 20, 620, 300_000, 35, 620},
		{"same instant adds nothing", 20, 20, 20, 300_000, 20, 20},
		{"clock going backwards adds nothing", 20, 20, 15, 300_000, 20, 20},
		{"never more than the session's age", 50, 10, 20, 300_000, 50, 20},
		{"stops at the track length plus margin", 58, 60, 70, 60_000, 65, 70},
		{"unknown duration is not a cap", 58, 60, 70, 0, 68, 70},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, last := accrue(c.seconds, start, at(c.last), at(c.now), c.durationMs)
			if got != c.want || !last.Equal(at(c.wantLast)) {
				t.Errorf("accrue = %d, last +%.1fs; want %d, last +%.1fs", got, last.Sub(start).Seconds(), c.want, c.wantLast)
			}
		})
	}
}

func TestNeedsRefresh(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ttl := 20 * time.Minute
	check := func(age, sincePrev time.Duration, want bool) {
		t.Helper()
		now := start.Add(age)
		if got := needsRefresh(start, now.Add(-sincePrev), now, ttl); got != want {
			t.Errorf("age %v, previous heartbeat %v ago: refresh = %v, want %v", age, sincePrev, got, want)
		}
	}
	check(10*time.Second, 10*time.Second, false)
	check(14*time.Minute+50*time.Second, 10*time.Second, false) // more than 5 minutes left
	check(15*time.Minute, 10*time.Second, true)                 // 5 minutes left
	check(15*time.Minute+20*time.Second, 10*time.Second, true)  // repeated in case a response was lost
	check(15*time.Minute+40*time.Second, 10*time.Second, false)
	check(30*time.Minute+5*time.Second, 10*time.Second, true) // second token, 5 minutes before it expires
	check(8*time.Minute, 6*time.Minute, true)                 // back from a pause
}

func TestPlayGrant(t *testing.T) {
	e := newEnv(t)
	artist, member := e.artist(), e.member()
	track := e.liveTrack(artist, 4*time.Minute)

	code, body := e.do(member, "POST", "/api/play/"+track.String(), map[string]any{"device": "web"})
	if code != http.StatusOK {
		t.Fatalf("play: %d %v", code, body)
	}
	if got, want := body["playlistUrl"], testMediaURL+"/hls/"+track.String()+"/index.m3u8"; got != want {
		t.Errorf("playlistUrl = %v, want %v", got, want)
	}
	if body["heartbeatSeconds"] != float64(10) {
		t.Errorf("heartbeatSeconds = %v", body["heartbeatSeconds"])
	}
	wantExp := e.clock.Now().Add(20 * time.Minute).Format(time.RFC3339)
	if body["expiresAt"] != wantExp {
		t.Errorf("expiresAt = %v, want %v", body["expiresAt"], wantExp)
	}

	pub, _ := base64.StdEncoding.DecodeString(e.m.PublicKeyBase64())
	claims, err := VerifyToken(body["token"].(string), pub, testIssuer, e.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	sid := body["sessionId"].(string)
	if claims.Subject != member.UserID.String() || claims.TrackID != track.String() || claims.SessionID != sid || claims.Scope != "" {
		t.Errorf("claims = %+v", claims)
	}
	// The segment token for native players: the same session, track and expiry, scope "seg".
	seg, err := VerifyToken(body["segmentToken"].(string), pub, testIssuer, e.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if seg.Scope != "seg" || seg.SessionID != sid || seg.TrackID != claims.TrackID || seg.Subject != claims.Subject || seg.ExpiresAt != claims.ExpiresAt {
		t.Errorf("segment claims = %+v", seg)
	}

	s := e.session(sid)
	if s.ArtistID != artist.ArtistID {
		t.Errorf("artist_id = %v, want the track's artist", s.ArtistID)
	}
	want := sha256.Sum256([]byte("test-salt203.0.113.9"))
	if !bytes.Equal(s.IPHash, want[:]) {
		t.Errorf("ip_hash is not sha256(salt + ip)")
	}
	if s.Device != "web" || s.Listened != 0 || s.Credited != 0 {
		t.Errorf("new session = %+v", s)
	}
}

func TestPlayGuardsAndTrackState(t *testing.T) {
	e := newEnv(t)
	artist := e.artist()
	live := e.liveTrack(artist, time.Minute)

	if code, _ := e.do(web.Identity{}, "POST", "/api/play/"+live.String(), nil); code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", code)
	}
	lapsed := web.Identity{UserID: e.user()}
	if code, body := e.do(lapsed, "POST", "/api/play/"+live.String(), nil); code != http.StatusPaymentRequired || errCode(body) != "membership_required" {
		t.Errorf("no membership: %d %v", code, body)
	}

	member := e.member()
	for _, status := range []string{"pending_upload", "processing", "failed", "taken_down"} {
		id := e.track(artist, status)
		if code, _ := e.do(member, "POST", "/api/play/"+id.String(), nil); code != http.StatusNotFound {
			t.Errorf("%s track: %d, want 404", status, code)
		}
	}
	// A track that was live and is then taken down stops being playable,
	// even though its stream columns are still set.
	e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, live)
	if code, _ := e.do(member, "POST", "/api/play/"+live.String(), nil); code != http.StatusNotFound {
		t.Errorf("taken-down track: %d, want 404", code)
	}
	if code, _ := e.do(member, "POST", "/api/play/"+uuid.NewString(), nil); code != http.StatusNotFound {
		t.Errorf("unknown track: %d", code)
	}
	if code, _ := e.do(member, "POST", "/api/play/not-a-uuid", nil); code != http.StatusNotFound {
		t.Errorf("bad id: %d", code)
	}
}

func TestThirtySecondRule(t *testing.T) {
	e := newEnv(t)
	member := e.member()
	sid := e.play(member, e.liveTrack(e.artist(), 5*time.Minute))

	e.listen(member, sid, 20*time.Second, 10*time.Second)
	if s := e.session(sid); s.Listened != 20 || s.Credited != 0 {
		t.Fatalf("after 20s: %+v, want 20 listened and nothing credited", s)
	}
	e.clock.Advance(9 * time.Second)
	e.heartbeat(member, sid)
	if s := e.session(sid); s.Listened != 29 || s.Credited != 0 {
		t.Fatalf("after 29s: %+v, want nothing credited", s)
	}
	e.clock.Advance(1 * time.Second)
	e.heartbeat(member, sid)
	if s := e.session(sid); s.Listened != 30 || s.Credited != 30 {
		t.Fatalf("after 30s: %+v, want all 30 credited", s)
	}
	e.listen(member, sid, 30*time.Second, 10*time.Second)
	if s := e.session(sid); s.Listened != 60 || s.Credited != 60 {
		t.Fatalf("after 60s: %+v", s)
	}
}

func TestListeningIsBoundedByRealTime(t *testing.T) {
	e := newEnv(t)
	member := e.member()
	sid := e.play(member, e.liveTrack(e.artist(), 10*time.Minute))

	// 200 heartbeats in 20 seconds of wall clock earn 20 seconds.
	for i := 0; i < 200; i++ {
		e.clock.Advance(100 * time.Millisecond)
		if code, _ := e.heartbeat(member, sid); code != http.StatusOK {
			t.Fatal(code)
		}
	}
	if s := e.session(sid); s.Listened != 20 {
		t.Fatalf("200 fast heartbeats over 20s: listened = %d, want 20", s.Listened)
	}

	// Heartbeats that carry no time at all earn nothing.
	for i := 0; i < 20; i++ {
		e.heartbeat(member, sid)
	}
	if s := e.session(sid); s.Listened != 20 {
		t.Fatalf("heartbeats without elapsed time added listening: %d", s.Listened)
	}

	// A player that went quiet for five minutes earns one capped interval,
	// not the five minutes.
	e.clock.Advance(5 * time.Minute)
	e.heartbeat(member, sid)
	if s := e.session(sid); s.Listened != 35 {
		t.Fatalf("after a 5 minute gap: listened = %d, want 35", s.Listened)
	}
}

func TestListeningStopsAtTrackLength(t *testing.T) {
	e := newEnv(t)
	member := e.member()
	sid := e.play(member, e.liveTrack(e.artist(), 42*time.Second))

	e.listen(member, sid, 3*time.Minute, 10*time.Second)
	if s := e.session(sid); s.Listened != 47 || s.Credited != 47 {
		t.Fatalf("3 minutes of heartbeats on a 42s track: %+v, want 47 (length + margin)", s)
	}
}

func TestDailyCap(t *testing.T) {
	e := newEnv(t)
	artist, member := e.artist(), e.member()
	track := e.liveTrack(artist, 10*time.Minute)
	other := e.liveTrack(artist, 10*time.Minute)

	// Earlier today the member was already credited all but 45 seconds of 24 hours.
	e.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, last_heartbeat_at, seconds_listened, credited_seconds)
	        VALUES ($1, $2, $3, $4, $4, $5, $5)`,
		member.UserID, other, artist.ArtistID, e.clock.Now().Add(-11*time.Hour), dailyCapSeconds-45)
	// Yesterday's listening is not part of today's allowance.
	e.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, last_heartbeat_at, seconds_listened, credited_seconds)
	        VALUES ($1, $2, $3, $4, $4, 50000, 50000)`,
		member.UserID, other, artist.ArtistID, e.clock.Now().Add(-24*time.Hour))
	// Another member's listening is not either.
	e.exec(`INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, last_heartbeat_at, seconds_listened, credited_seconds)
	        VALUES ($1, $2, $3, $4, $4, 80000, 80000)`,
		e.user(), other, artist.ArtistID, e.clock.Now().Add(-2*time.Hour))

	sid := e.play(member, track)
	e.listen(member, sid, 40*time.Second, 10*time.Second)
	if s := e.session(sid); s.Listened != 40 || s.Credited != 40 {
		t.Fatalf("inside the cap: %+v", s)
	}
	e.listen(member, sid, 60*time.Second, 10*time.Second)
	if s := e.session(sid); s.Listened != 100 || s.Credited != 45 {
		t.Fatalf("past the cap: %+v, want 100 listened and 45 credited", s)
	}

	var total int
	e.scan(`SELECT sum(credited_seconds) FROM play_sessions WHERE user_id = $1 AND started_at >= $2`,
		[]any{member.UserID, e.clock.Now().Truncate(24 * time.Hour)}, &total)
	if total != dailyCapSeconds {
		t.Fatalf("credited today = %d, want exactly %d", total, dailyCapSeconds)
	}

	// With the day used up, a further session credits nothing at all.
	e.do(member, "POST", "/api/play/sessions/"+sid+"/end", nil)
	sid2 := e.play(member, other)
	e.listen(member, sid2, 60*time.Second, 10*time.Second)
	if s := e.session(sid2); s.Listened != 60 || s.Credited != 0 {
		t.Fatalf("after the cap: %+v", s)
	}
}

func TestRepeatLimit(t *testing.T) {
	e := newEnv(t, withRules(AbuseRules{MaxSimultaneousSessions: 2, MaxCreditedPlaysPerTrackPerDay: 3}))
	artist, member := e.artist(), e.member()
	track := e.liveTrack(artist, 40*time.Second)
	other := e.liveTrack(artist, 40*time.Second)

	playThrough := func(who web.Identity, id uuid.UUID, d time.Duration) string {
		t.Helper()
		sid := e.play(who, id)
		e.listen(who, sid, d, 10*time.Second)
		if code, _ := e.do(who, "POST", "/api/play/sessions/"+sid+"/end", nil); code != http.StatusNoContent {
			t.Fatalf("end: %d", code)
		}
		return sid
	}

	// A skip (under 30 seconds) is not a play and does not use up a repeat.
	if s := e.session(playThrough(member, track, 10*time.Second)); s.Credited != 0 {
		t.Fatalf("skip credited %d", s.Credited)
	}
	for i := 1; i <= 3; i++ {
		if s := e.session(playThrough(member, track, 40*time.Second)); s.Credited != 40 {
			t.Fatalf("play %d: %+v, want 40 credited", i, s)
		}
	}
	for i := 4; i <= 5; i++ {
		if s := e.session(playThrough(member, track, 40*time.Second)); s.Listened != 40 || s.Credited != 0 {
			t.Fatalf("play %d: %+v, want listened but not credited", i, s)
		}
	}
	// The limit is per track and per member...
	if s := e.session(playThrough(member, other, 40*time.Second)); s.Credited != 40 {
		t.Fatalf("another track: %+v", s)
	}
	if s := e.session(playThrough(e.member(), track, 40*time.Second)); s.Credited != 40 {
		t.Fatalf("another member: %+v", s)
	}
	// ...and per UTC day.
	e.clock.Advance(24 * time.Hour)
	if s := e.session(playThrough(member, track, 40*time.Second)); s.Credited != 40 {
		t.Fatalf("next day: %+v", s)
	}
}

func TestHeartbeatFromAnotherUserIsRejected(t *testing.T) {
	e := newEnv(t)
	owner, intruder := e.member(), e.member()
	sid := e.play(owner, e.liveTrack(e.artist(), 5*time.Minute))

	e.clock.Advance(10 * time.Second)
	if code, body := e.heartbeat(intruder, sid); code != http.StatusNotFound {
		t.Fatalf("intruder heartbeat: %d %v", code, body)
	}
	if code, _ := e.do(intruder, "POST", "/api/play/sessions/"+sid+"/end", nil); code != http.StatusNotFound {
		t.Fatalf("intruder end: %d", code)
	}
	if s := e.session(sid); s.Listened != 0 {
		t.Fatalf("intruder changed the session: %+v", s)
	}
	// The owner is unaffected and the session was not ended.
	if code, _ := e.heartbeat(owner, sid); code != http.StatusOK {
		t.Fatal(code)
	}
	if s := e.session(sid); s.Listened != 10 {
		t.Fatalf("owner: %+v", s)
	}

	if code, _ := e.heartbeat(web.Identity{UserID: owner.UserID}, sid); code != http.StatusPaymentRequired {
		t.Errorf("lapsed membership heartbeat: %d", code)
	}
	if code, _ := e.heartbeat(owner, uuid.NewString()); code != http.StatusNotFound {
		t.Errorf("unknown session: %d", code)
	}
}

func TestSimultaneousSessionLimit(t *testing.T) {
	e := newEnv(t, withRules(AbuseRules{MaxSimultaneousSessions: 2, MaxCreditedPlaysPerTrackPerDay: 3}))
	artist, member := e.artist(), e.member()
	tracks := []uuid.UUID{e.liveTrack(artist, 5*time.Minute), e.liveTrack(artist, 5*time.Minute), e.liveTrack(artist, 5*time.Minute)}

	a := e.play(member, tracks[0])
	e.clock.Advance(time.Second)
	b := e.play(member, tracks[1])
	e.clock.Advance(time.Second)

	code, body := e.do(member, "POST", "/api/play/"+tracks[2].String(), nil)
	if code != http.StatusTooManyRequests || errCode(body) != "rate_limited" {
		t.Fatalf("third simultaneous stream: %d %v", code, body)
	}
	// Another member is not affected.
	e.play(e.member(), tracks[2])

	// Ending a session frees its place at once.
	if code, _ := e.do(member, "POST", "/api/play/sessions/"+a+"/end", nil); code != http.StatusNoContent {
		t.Fatal(code)
	}
	c := e.play(member, tracks[2])

	// A heartbeat for an ended session is refused; ending twice is harmless.
	if code, _ := e.heartbeat(member, a); code != http.StatusConflict {
		t.Errorf("heartbeat after end: %d", code)
	}
	if code, _ := e.do(member, "POST", "/api/play/sessions/"+a+"/end", nil); code != http.StatusNoContent {
		t.Errorf("second end: %d", code)
	}

	// A session that stops heartbeating stops counting after the live window.
	e.clock.Advance(20 * time.Second)
	e.heartbeat(member, c)
	e.clock.Advance(20 * time.Second) // b: 41s without a heartbeat; c: 20s
	d := e.play(member, tracks[0])

	// b comes back while two newer sessions are live: it no longer counts.
	e.clock.Advance(5 * time.Second)
	e.heartbeat(member, c)
	e.heartbeat(member, d)
	before := e.session(b)
	if code, body := e.heartbeat(member, b); code != http.StatusTooManyRequests {
		t.Fatalf("superseded session heartbeat: %d %v", code, body)
	}
	if after := e.session(b); after.Listened != before.Listened {
		t.Fatalf("superseded session still accrued: %d -> %d", before.Listened, after.Listened)
	}
}

func TestEndCountsTheFinalInterval(t *testing.T) {
	e := newEnv(t)
	member := e.member()
	sid := e.play(member, e.liveTrack(e.artist(), 5*time.Minute))
	e.listen(member, sid, 30*time.Second, 10*time.Second)
	e.clock.Advance(4 * time.Second)
	if code, _ := e.do(member, "POST", "/api/play/sessions/"+sid+"/end", nil); code != http.StatusNoContent {
		t.Fatal(code)
	}
	if s := e.session(sid); s.Listened != 34 || s.Credited != 34 {
		t.Fatalf("after end: %+v", s)
	}
}

func TestHeartbeatRefreshesToken(t *testing.T) {
	e := newEnv(t)
	member := e.member()
	track := e.liveTrack(e.artist(), 40*time.Minute)
	sid := e.play(member, track)
	pub, _ := base64.StdEncoding.DecodeString(e.m.PublicKeyBase64())

	tokens := map[time.Duration]bool{}
	var firstRefresh map[string]any
	for age := 10 * time.Second; age <= 16*time.Minute; age += 10 * time.Second {
		e.clock.Advance(10 * time.Second)
		code, body := e.heartbeat(member, sid)
		if code != http.StatusOK {
			t.Fatal(code)
		}
		if tok, ok := body["token"]; ok {
			tokens[age] = true
			if firstRefresh == nil {
				firstRefresh = body
			}
			if _, err := VerifyToken(tok.(string), pub, testIssuer, e.clock.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := map[time.Duration]bool{15 * time.Minute: true, 15*time.Minute + 10*time.Second: true, 15*time.Minute + 20*time.Second: true}
	if fmt.Sprint(tokens) != fmt.Sprint(want) {
		t.Fatalf("tokens were issued at %v, want %v", tokens, want)
	}
	claims, _ := VerifyToken(firstRefresh["token"].(string), pub, testIssuer, e.clock.Now())
	if claims.SessionID != sid || claims.TrackID != track.String() || claims.Subject != member.UserID.String() {
		t.Errorf("refreshed claims = %+v", claims)
	}
	seg, err := VerifyToken(firstRefresh["segmentToken"].(string), pub, testIssuer, e.clock.Now())
	if err != nil || seg.Scope != "seg" || seg.SessionID != sid || seg.ExpiresAt != claims.ExpiresAt {
		t.Errorf("refreshed segment claims = %+v, %v", seg, err)
	}
	// Issued with 5 minutes left on the first token, valid for a further 20.
	start := e.clock.Now().Add(-16 * time.Minute)
	if got, want := firstRefresh["expiresAt"], start.Add(35*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("refreshed expiresAt = %v, want %v", got, want)
	}

	// No refresh for a member whose membership has lapsed: the guard answers first.
	e.clock.Advance(14*time.Minute + 30*time.Second)
	if code, body := e.heartbeat(web.Identity{UserID: member.UserID}, sid); code != http.StatusPaymentRequired || body["token"] != nil {
		t.Errorf("lapsed member: %d %v", code, body)
	}
}

func TestArtistPlaysOwnMusicWithoutMembershipAndUncredited(t *testing.T) {
	e := newEnv(t)
	artist := e.artist() // no membership
	own := e.liveTrack(artist, 5*time.Minute)
	other := e.liveTrack(e.artist(), 5*time.Minute)

	// Someone else's track still needs a membership.
	if code, body := e.do(artist, "POST", "/api/play/"+other.String(), nil); code != http.StatusPaymentRequired || errCode(body) != "membership_required" {
		t.Fatalf("other artist's track without membership: %d %v", code, body)
	}

	sid := e.play(artist, own)
	e.listen(artist, sid, 2*time.Minute, 10*time.Second)
	if s := e.session(sid); s.Listened != 120 || s.Credited != 0 {
		t.Fatalf("own track: %+v, want 120 listened and nothing credited", s)
	}
	if code, _ := e.do(artist, "POST", "/api/play/sessions/"+sid+"/end", nil); code != http.StatusNoContent {
		t.Fatalf("end: %d", code)
	}
	if s := e.session(sid); s.Credited != 0 {
		t.Fatalf("after end: %+v, want nothing credited", s)
	}

	// An artist who is also a member: other artists' tracks are credited, their own are not.
	both := artist
	both.MemberActive = true
	sOwn := e.play(both, own)
	e.listen(both, sOwn, time.Minute, 10*time.Second)
	if s := e.session(sOwn); s.Credited != 0 {
		t.Fatalf("own track as a member: %+v, want nothing credited", s)
	}
	e.do(both, "POST", "/api/play/sessions/"+sOwn+"/end", nil)
	sOther := e.play(both, other)
	e.listen(both, sOther, time.Minute, 10*time.Second)
	if s := e.session(sOther); s.Credited != 60 {
		t.Fatalf("other artist's track as a member: %+v, want 60 credited", s)
	}
}

func TestLapsedMemberHeartbeatOnOthersMusicIsRefused(t *testing.T) {
	e := newEnv(t)
	member := e.member()
	sid := e.play(member, e.liveTrack(e.artist(), 5*time.Minute))
	lapsed := member
	lapsed.MemberActive = false
	e.clock.Advance(10 * time.Second)
	if code, body := e.heartbeat(lapsed, sid); code != http.StatusPaymentRequired || errCode(body) != "membership_required" {
		t.Fatalf("heartbeat after the membership lapsed: %d %v", code, body)
	}
}

// fakeSubscribers answers Twitch tier checks from a map of user -> tier, and
// Patreon checks from a map of user -> cents.
type fakeSubscribers struct {
	tiers  map[uuid.UUID]int
	cents  map[uuid.UUID]int
	err    error
	calls  []string // broadcaster ids asked about
	patron []string // campaign ids asked about
}

func (f *fakeSubscribers) PatronCents(_ context.Context, userID, _ uuid.UUID, campaignID string) (int, error) {
	f.patron = append(f.patron, campaignID)
	return f.cents[userID], f.err
}

func (f *fakeSubscribers) TwitchTier(_ context.Context, userID, _ uuid.UUID, broadcasterID string) (int, error) {
	f.calls = append(f.calls, broadcasterID)
	return f.tiers[userID], f.err
}

func TestTwitchSubscriberPlaysWithoutMembershipAndUncredited(t *testing.T) {
	e := newEnv(t)
	subs := &fakeSubscribers{tiers: map[uuid.UUID]int{}}
	e.m.SetSubscriberChecker(subs)
	artist := e.artist()
	single := e.liveTrack(artist, 5*time.Minute) // in no release: the default tier
	rel := e.release(artist)
	inRelease := e.liveTrack(artist, 5*time.Minute)
	e.exec(`UPDATE tracks SET release_id = $2 WHERE id = $1`, inRelease, rel)

	fan := web.Identity{UserID: e.user()}
	refused := func(track uuid.UUID, why string) {
		t.Helper()
		if code, body := e.do(fan, "POST", "/api/play/"+track.String(), nil); code != http.StatusPaymentRequired || errCode(body) != "membership_required" {
			t.Fatalf("%s: %d %v", why, code, body)
		}
	}

	// Access off: Twitch is not even asked.
	subs.tiers[fan.UserID] = 3
	refused(single, "access off")
	if len(subs.calls) != 0 {
		t.Fatalf("asked Twitch with access off: %v", subs.calls)
	}

	// Default Tier 2.
	e.exec(`UPDATE artists SET twitch_broadcaster_id = 'chan-1', twitch_default_tier = 2 WHERE id = $1`, artist.ArtistID)
	subs.tiers[fan.UserID] = 1
	refused(single, "tier 1 against a tier 2 default")
	subs.tiers[fan.UserID] = 2
	sid := e.play(fan, single)
	if subs.calls[len(subs.calls)-1] != "chan-1" {
		t.Fatalf("asked about %v", subs.calls)
	}
	e.listen(fan, sid, 2*time.Minute, 10*time.Second)
	var via bool
	e.scan(`SELECT via_twitch FROM play_sessions WHERE id = $1`, []any{sid}, &via)
	if s := e.session(sid); s.Listened != 120 || s.Credited != 0 || !via {
		t.Fatalf("subscriber play: %+v via %v, want 120 listened, nothing credited", s, via)
	}
	if code, _ := e.do(fan, "POST", "/api/play/sessions/"+sid+"/end", nil); code != http.StatusNoContent {
		t.Fatalf("end: %d", code)
	}

	// A release's own rule beats the default: lower, members only, back to the default.
	subs.tiers[fan.UserID] = 1
	e.exec(`UPDATE releases SET twitch_tier = 1 WHERE id = $1`, rel)
	e.do(fan, "POST", "/api/play/sessions/"+e.play(fan, inRelease)+"/end", nil)
	subs.tiers[fan.UserID] = 3
	e.exec(`UPDATE releases SET twitch_tier = 0 WHERE id = $1`, rel)
	refused(inRelease, "members-only release")
	e.exec(`UPDATE releases SET twitch_tier = NULL WHERE id = $1`, rel)
	e.do(fan, "POST", "/api/play/sessions/"+e.play(fan, inRelease)+"/end", nil)

	// Twitch cannot be asked: no access.
	subs.err = fmt.Errorf("twitch is down")
	refused(single, "check failed")
	subs.err = nil

	// A member who also subscribes plays as a member, credited as usual.
	member := fan
	member.MemberActive = true
	calls := len(subs.calls)
	msid := e.play(member, single)
	e.listen(member, msid, time.Minute, 10*time.Second)
	e.scan(`SELECT via_twitch FROM play_sessions WHERE id = $1`, []any{msid}, &via)
	if s := e.session(msid); s.Credited != 60 || via || len(subs.calls) != calls {
		t.Fatalf("member play: %+v via %v, %d new checks", s, via, len(subs.calls)-calls)
	}

	// With no checker wired, subscriber access is off.
	e.m.SetSubscriberChecker(nil)
	refused(single, "no checker")
}

func TestPatronPlaysWithoutMembershipAndUncredited(t *testing.T) {
	e := newEnv(t)
	subs := &fakeSubscribers{tiers: map[uuid.UUID]int{}, cents: map[uuid.UUID]int{}}
	e.m.SetSubscriberChecker(subs)
	artist := e.artist()
	single := e.liveTrack(artist, 5*time.Minute)
	rel := e.release(artist)
	inRelease := e.liveTrack(artist, 5*time.Minute)
	e.exec(`UPDATE tracks SET release_id = $2 WHERE id = $1`, inRelease, rel)
	fan := web.Identity{UserID: e.user()}
	refused := func(track uuid.UUID, why string) {
		t.Helper()
		if code, body := e.do(fan, "POST", "/api/play/"+track.String(), nil); code != http.StatusPaymentRequired || errCode(body) != "membership_required" {
			t.Fatalf("%s: %d %v", why, code, body)
		}
	}

	subs.cents[fan.UserID] = 1000
	refused(single, "patron access off")
	if len(subs.patron) != 0 {
		t.Fatalf("asked Patreon with access off: %v", subs.patron)
	}

	// $5 and above.
	e.exec(`UPDATE artists SET patreon_campaign_id = 'camp-1', patreon_min_cents = 500 WHERE id = $1`, artist.ArtistID)
	subs.cents[fan.UserID] = 300
	refused(single, "$3 against $5")
	subs.cents[fan.UserID] = 500
	sid := e.play(fan, single)
	if subs.patron[len(subs.patron)-1] != "camp-1" {
		t.Fatalf("asked about %v", subs.patron)
	}
	e.listen(fan, sid, 2*time.Minute, 10*time.Second)
	var viaPatreon, viaTwitch bool
	e.scan(`SELECT via_patreon, via_twitch FROM play_sessions WHERE id = $1`, []any{sid}, &viaPatreon, &viaTwitch)
	if s := e.session(sid); s.Listened != 120 || s.Credited != 0 || !viaPatreon || viaTwitch {
		t.Fatalf("patron play: %+v patreon %v twitch %v", s, viaPatreon, viaTwitch)
	}
	e.do(fan, "POST", "/api/play/sessions/"+sid+"/end", nil)

	// A release's own rule: higher, members only, then the artist's again.
	e.exec(`UPDATE releases SET patreon_min_cents = 1000 WHERE id = $1`, rel)
	refused(inRelease, "$5 against a $10 release")
	e.exec(`UPDATE releases SET patreon_min_cents = 0 WHERE id = $1`, rel)
	subs.cents[fan.UserID] = 5000
	refused(inRelease, "members-only release")
	e.exec(`UPDATE releases SET patreon_min_cents = NULL WHERE id = $1`, rel)
	e.do(fan, "POST", "/api/play/sessions/"+e.play(fan, inRelease)+"/end", nil)

	// Twitch is tried first; either one is enough.
	e.exec(`UPDATE artists SET twitch_broadcaster_id = 'chan-1', twitch_default_tier = 1 WHERE id = $1`, artist.ArtistID)
	subs.tiers[fan.UserID] = 1
	tsid := e.play(fan, single)
	e.scan(`SELECT via_patreon, via_twitch FROM play_sessions WHERE id = $1`, []any{tsid}, &viaPatreon, &viaTwitch)
	if !viaTwitch || viaPatreon {
		t.Fatalf("both: patreon %v twitch %v", viaPatreon, viaTwitch)
	}
}

func TestScheduledReleasePlaysOnlyForItsArtist(t *testing.T) {
	e := newEnv(t)
	artist := e.artist()
	rel := e.release(artist)
	track := e.liveTrack(artist, 3*time.Minute)
	e.exec(`UPDATE tracks SET release_id = $2 WHERE id = $1`, track, rel)
	e.exec(`UPDATE releases SET publish_at = now() + interval '1 day' WHERE id = $1`, rel)
	fan := e.member()
	if code, _ := e.do(fan, "POST", "/api/play/"+track.String(), nil); code != http.StatusNotFound {
		t.Fatalf("member played a scheduled track: %d", code)
	}
	own := e.play(artist, track)
	if code, _ := e.heartbeat(artist, own); code != http.StatusOK {
		t.Fatalf("artist heartbeat on their scheduled track: %d", code)
	}
	e.exec(`UPDATE releases SET publish_at = now() - interval '1 minute' WHERE id = $1`, rel)
	sid := e.play(fan, track)
	if code, _ := e.heartbeat(fan, sid); code != http.StatusOK {
		t.Fatalf("heartbeat once out: %d", code)
	}
}

type fakeGrants map[[2]uuid.UUID]bool

func (f fakeGrants) HasAccess(_ context.Context, userID, artistID uuid.UUID) (bool, error) {
	return f[[2]uuid.UUID{userID, artistID}], nil
}

func TestGrantPlaysWithoutMembershipAndUncredited(t *testing.T) {
	e := newEnv(t)
	grants := fakeGrants{}
	e.m.SetAccessChecker(grants)
	artist, other := e.artist(), e.artist()
	track := e.liveTrack(artist, 5*time.Minute)
	otherTrack := e.liveTrack(other, 5*time.Minute)
	fan := web.Identity{UserID: e.user()}
	if code, _ := e.do(fan, "POST", "/api/play/"+track.String(), nil); code != http.StatusPaymentRequired {
		t.Fatalf("no grant: %d", code)
	}
	grants[[2]uuid.UUID{fan.UserID, artist.ArtistID}] = true
	sid := e.play(fan, track)
	e.listen(fan, sid, 2*time.Minute, 10*time.Second)
	var viaGrant bool
	e.scan(`SELECT via_grant FROM play_sessions WHERE id = $1`, []any{sid}, &viaGrant)
	if s := e.session(sid); s.Listened != 120 || s.Credited != 0 || !viaGrant {
		t.Fatalf("grant play: %+v via_grant %v", s, viaGrant)
	}
	if code, _ := e.do(fan, "POST", "/api/play/"+otherTrack.String(), nil); code != http.StatusPaymentRequired {
		t.Fatalf("grant covers another artist: %d", code)
	}
}
