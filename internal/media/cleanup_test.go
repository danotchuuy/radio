package media

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func (e *env) sweep() {
	e.t.Helper()
	if err := (&sweepWorker{m: e.m}).Work(context.Background(), &river.Job[SweepArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 1}}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) sessionTimes(id string) (started, last time.Time, ended *time.Time) {
	e.scan(`SELECT started_at, last_heartbeat_at, ended_at FROM play_sessions WHERE id = $1`, []any{id}, &started, &last, &ended)
	return
}

func TestEndedAt(t *testing.T) {
	e := newEnv(t)
	member := e.member()
	track := e.liveTrack(e.artist(), 5*time.Minute)

	// Ended by the player.
	sid := e.play(member, track)
	start := e.clock.Now()
	e.listen(member, sid, 30*time.Second, 10*time.Second)
	if _, last, ended := e.sessionTimes(sid); ended != nil || !last.Equal(start.Add(30*time.Second)) {
		t.Fatalf("while playing: last %v, ended %v", last, ended)
	}
	e.clock.Advance(4 * time.Second)
	if code, _ := e.do(member, "POST", "/api/play/sessions/"+sid+"/end", nil); code != http.StatusNoContent {
		t.Fatal(code)
	}
	started, last, ended := e.sessionTimes(sid)
	if ended == nil || !ended.Equal(start.Add(34*time.Second)) {
		t.Fatalf("ended_at = %v, want the time of the end call", ended)
	}
	// last_heartbeat_at still means the last heartbeat: not before the start,
	// and not moved by the end call.
	if !last.Equal(start.Add(30*time.Second)) || last.Before(started) {
		t.Fatalf("last_heartbeat_at = %v, want the last heartbeat at +30s", last)
	}
	// A second end does not move ended_at.
	e.clock.Advance(time.Minute)
	e.do(member, "POST", "/api/play/sessions/"+sid+"/end", nil)
	if _, _, again := e.sessionTimes(sid); !again.Equal(*ended) {
		t.Fatalf("ended_at moved to %v", again)
	}
	if code, _ := e.heartbeat(member, sid); code != http.StatusConflict {
		t.Errorf("heartbeat after end: %d", code)
	}

	// Closed by a heartbeat, because the track stopped being playable.
	sid2 := e.play(member, track)
	e.listen(member, sid2, 20*time.Second, 10*time.Second)
	lastBeat := e.clock.Now()
	e.withdraw(track)
	e.clock.Advance(10 * time.Second)
	if code, _ := e.heartbeat(member, sid2); code != http.StatusNotFound {
		t.Fatal(code)
	}
	_, last, ended = e.sessionTimes(sid2)
	if ended == nil || !ended.Equal(e.clock.Now()) || !last.Equal(lastBeat) {
		t.Fatalf("closed by heartbeat: last %v, ended %v", last, ended)
	}
}

func TestSweepClosesAbandonedSessions(t *testing.T) {
	e := newEnv(t, withRules(AbuseRules{MaxSimultaneousSessions: 5, MaxCreditedPlaysPerTrackPerDay: 3}))
	member := e.member()
	track := e.liveTrack(e.artist(), 10*time.Minute)

	abandoned := e.play(member, track)
	e.listen(member, abandoned, 40*time.Second, 10*time.Second)
	lastBeat := e.clock.Now()

	e.clock.Advance(abandonedAfter - time.Minute)
	e.sweep()
	if _, _, ended := e.sessionTimes(abandoned); ended != nil {
		t.Fatalf("closed too early: %v", ended)
	}

	e.clock.Advance(2 * time.Minute)
	recent := e.play(member, track)
	already := e.play(member, track)
	e.do(member, "POST", "/api/play/sessions/"+already+"/end", nil)
	_, _, alreadyEnded := e.sessionTimes(already)
	e.sweep()

	_, last, ended := e.sessionTimes(abandoned)
	if ended == nil || !ended.Equal(lastBeat) || !last.Equal(lastBeat) {
		t.Fatalf("abandoned session: last %v, ended %v, want both at the last heartbeat %v", last, ended, lastBeat)
	}
	if s := e.session(abandoned); s.Listened != 40 || s.Credited != 40 {
		t.Errorf("closing changed the totals: %+v", s)
	}
	if _, _, ended := e.sessionTimes(recent); ended != nil {
		t.Errorf("a current session was closed")
	}
	if _, _, again := e.sessionTimes(already); !again.Equal(*alreadyEnded) {
		t.Errorf("an ended session's ended_at was rewritten")
	}
	if code, _ := e.heartbeat(member, abandoned); code != http.StatusConflict {
		t.Errorf("heartbeat on a closed session: %d", code)
	}
}

func TestSweepRequeuesStuckConversions(t *testing.T) {
	tr := &fakeTranscoder{segments: 2}
	e := newEnv(t, withTranscoder(tr))
	ctx := context.Background()

	// finish marks every conversion job of a track as ended at the given time.
	finish := func(track uuid.UUID, state string, at time.Time) {
		t.Helper()
		e.exec(`UPDATE river_job SET state = $2::river_job_state, finalized_at = $3, attempted_at = $3
		        WHERE kind = 'media_convert' AND args->>'trackId' = $1`, track.String(), state, at)
	}
	enqueue := func(track uuid.UUID) {
		t.Helper()
		if _, err := e.m.d.River.Insert(ctx, ConvertArgs{TrackID: track}, nil); err != nil {
			t.Fatal(err)
		}
	}
	now := e.clock.Now()

	lost, _ := e.uploaded([]byte("master")) // processing, and no job at all
	queued, _ := e.uploaded([]byte("master"))
	enqueue(queued) // waiting its turn
	running, _ := e.uploaded([]byte("master"))
	enqueue(running)
	e.exec(`UPDATE river_job SET state = 'running', attempted_at = $2 WHERE kind = 'media_convert' AND args->>'trackId' = $1`, running.String(), now.Add(-40*time.Minute))
	retrying, _ := e.uploaded([]byte("master"))
	enqueue(retrying)
	e.exec(`UPDATE river_job SET state = 'retryable' WHERE kind = 'media_convert' AND args->>'trackId' = $1`, retrying.String())
	justDied, _ := e.uploaded([]byte("master"))
	enqueue(justDied)
	finish(justDied, "discarded", now.Add(-10*time.Minute))
	longDead, _ := e.uploaded([]byte("master"))
	enqueue(longDead)
	finish(longDead, "discarded", now.Add(-31*time.Minute))
	withdrawn, _ := e.uploaded([]byte("master"))
	e.withdraw(withdrawn)
	noMaster := e.track(e.artist(), "processing")
	takenDown, _ := e.uploaded([]byte("master"))
	e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, takenDown)

	active := func(track uuid.UUID) int {
		var n int
		e.scan(`SELECT count(*) FROM river_job WHERE kind = 'media_convert' AND args->>'trackId' = $1
		        AND state NOT IN ('completed','cancelled','discarded')`, []any{track.String()}, &n)
		return n
	}

	// The standby site requeues nothing.
	e.cfg.SiteActive = false
	e.sweep()
	if active(lost) != 0 {
		t.Fatal("the standby site requeued a conversion")
	}
	e.cfg.SiteActive = true

	e.sweep()
	for name, c := range map[string]struct {
		track uuid.UUID
		want  int
	}{
		"no job at all":            {lost, 1},
		"job waiting":              {queued, 1},
		"job running a long time":  {running, 1},
		"job waiting to retry":     {retrying, 1},
		"job ended 10 minutes ago": {justDied, 0},
		"job ended 31 minutes ago": {longDead, 1},
		"withdrawn":                {withdrawn, 0},
		"no master":                {noMaster, 0},
		"taken down":               {takenDown, 0},
	} {
		if got := active(c.track); got != c.want {
			t.Errorf("%s: %d active conversion jobs, want %d", name, got, c.want)
		}
	}
	if n := len(e.convertJobs(longDead)); n != 2 {
		t.Errorf("long-dead track has %d jobs in all, want the old one and a new one", n)
	}

	// Sweeping again does not pile up jobs.
	e.sweep()
	e.sweep()
	for _, id := range []uuid.UUID{lost, queued, running, retrying, longDead} {
		if got := active(id); got != 1 {
			t.Errorf("after more sweeps: %d active jobs", got)
		}
	}

	// Once the recent failure is old enough, that track is picked up too.
	e.clock.Advance(25 * time.Minute)
	e.sweep()
	if got := active(justDied); got != 1 {
		t.Errorf("job ended 35 minutes ago: %d active jobs", got)
	}

	// The requeued job converts the track; after that nothing is requeued.
	if err := (&convertWorker{m: e.m}).Work(ctx, job(lost, "", 1)); err != nil {
		t.Fatal(err)
	}
	if s := e.trackStatus(lost); s != "live" {
		t.Fatalf("status = %s", s)
	}
	finish(lost, "completed", e.clock.Now().Add(-time.Hour))
	e.sweep()
	if got := active(lost); got != 0 {
		t.Errorf("a live track was requeued")
	}
	var audits int
	e.scan(`SELECT count(*) FROM audit_entries WHERE action = 'track.convert.requeued' AND subject_id = $1`, []any{lost.String()}, &audits)
	if audits != 1 {
		t.Errorf("requeue audit entries = %d", audits)
	}
}
