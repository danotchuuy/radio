package media

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func (e *env) withdraw(track uuid.UUID) {
	e.exec(`UPDATE tracks SET deleted_at = now() WHERE id = $1`, track)
}

// converted runs a real (fake-transcoder) conversion so the track is live
// with its files in storage.
func (e *env) converted() uuid.UUID {
	e.t.Helper()
	track, etag := e.uploaded([]byte("master"))
	if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1)); err != nil {
		e.t.Fatal(err)
	}
	if s := e.trackStatus(track); s != "live" {
		e.t.Fatalf("status = %s", s)
	}
	return track
}

func (e *env) streamColumns(track uuid.UUID) (prefix, preview *string, key []byte) {
	e.scan(`SELECT hls_prefix, preview_key, enc_key FROM tracks WHERE id = $1`, []any{track}, &prefix, &preview, &key)
	return
}

func (e *env) jobsOfKind(kind string) int {
	var n int
	e.scan(`SELECT count(*) FROM river_job WHERE kind = $1`, []any{kind}, &n)
	return n
}

func TestPlayRefusesWithdrawnAndSuspended(t *testing.T) {
	e := newEnv(t)
	member := e.member()

	// A withdrawn track keeps status 'live' but cannot be played.
	withdrawn := e.liveTrack(e.artist(), time.Minute)
	e.withdraw(withdrawn)
	if code, _ := e.do(member, "POST", "/api/play/"+withdrawn.String(), nil); code != http.StatusNotFound {
		t.Errorf("withdrawn track: %d, want 404", code)
	}

	// Nor can a live track of a suspended artist.
	suspended := e.artist()
	track := e.liveTrack(suspended, time.Minute)
	e.exec(`UPDATE artists SET suspended_at = now() WHERE id = $1`, suspended.ArtistID)
	if code, _ := e.do(member, "POST", "/api/play/"+track.String(), nil); code != http.StatusNotFound {
		t.Errorf("suspended artist: %d, want 404", code)
	}

	// A 'live' track whose stream files were purged is not playable either.
	purged := e.liveTrack(e.artist(), time.Minute)
	e.exec(`UPDATE tracks SET hls_prefix = NULL WHERE id = $1`, purged)
	if code, _ := e.do(member, "POST", "/api/play/"+purged.String(), nil); code != http.StatusNotFound {
		t.Errorf("track without streams: %d, want 404", code)
	}

	var sessions int
	e.scan(`SELECT count(*) FROM play_sessions`, nil, &sessions)
	if sessions != 0 {
		t.Errorf("%d play sessions were created", sessions)
	}
}

func TestHeartbeatStopsWhenTrackBecomesUnplayable(t *testing.T) {
	for name, remove := range map[string]func(e *env, track, artist uuid.UUID){
		"withdrawn": func(e *env, track, _ uuid.UUID) { e.withdraw(track) },
		"taken down": func(e *env, track, _ uuid.UUID) {
			e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, track)
		},
		"artist suspended": func(e *env, _, artist uuid.UUID) {
			e.exec(`UPDATE artists SET suspended_at = now() WHERE id = $1`, artist)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, withRules(AbuseRules{MaxSimultaneousSessions: 1, MaxCreditedPlaysPerTrackPerDay: 3}))
			artist, member := e.artist(), e.member()
			track := e.liveTrack(artist, 5*time.Minute)
			sid := e.play(member, track)
			e.listen(member, sid, 40*time.Second, 10*time.Second)

			remove(e, track, artist.ArtistID)

			e.clock.Advance(10 * time.Second)
			if code, body := e.heartbeat(member, sid); code != http.StatusNotFound {
				t.Fatalf("heartbeat: %d %v, want 404", code, body)
			}
			// What was earned before stays; nothing is added after.
			if s := e.session(sid); s.Listened != 40 || s.Credited != 40 {
				t.Fatalf("session = %+v, want 40/40", s)
			}
			e.clock.Advance(10 * time.Second)
			if code, _ := e.heartbeat(member, sid); code != http.StatusConflict && code != http.StatusNotFound {
				t.Errorf("later heartbeat: %d", code)
			}
			if s := e.session(sid); s.Listened != 40 || s.Credited != 40 {
				t.Fatalf("session kept accruing: %+v", s)
			}
			// The session was closed: with a limit of one stream, the member
			// can start another track straight away.
			e.play(member, e.liveTrack(e.artist(), time.Minute))
		})
	}

	t.Run("end does not credit the final interval", func(t *testing.T) {
		e := newEnv(t)
		member := e.member()
		track := e.liveTrack(e.artist(), 5*time.Minute)
		sid := e.play(member, track)
		e.listen(member, sid, 40*time.Second, 10*time.Second)
		e.withdraw(track)
		e.clock.Advance(8 * time.Second)
		if code, _ := e.do(member, "POST", "/api/play/sessions/"+sid+"/end", nil); code != http.StatusNoContent {
			t.Fatal(code)
		}
		if s := e.session(sid); s.Listened != 40 {
			t.Fatalf("session = %+v", s)
		}
	})
}

func TestUploadRefusesWithdrawn(t *testing.T) {
	e := newEnv(t)
	artist := e.artist()
	link := map[string]any{"contentType": "audio/wav", "sizeBytes": 4}

	track := e.track(artist, "pending_upload")
	base := "/api/artist/tracks/" + track.String()
	if code, _ := e.do(artist, "POST", base+"/upload", link); code != http.StatusOK {
		t.Fatal(code)
	}
	e.storage.clientUpload(t, originalKey(track), []byte("RIFF"))
	e.withdraw(track)

	if code, _ := e.do(artist, "POST", base+"/upload", link); code != http.StatusNotFound {
		t.Errorf("upload link for a withdrawn track: %d", code)
	}
	if code, _ := e.do(artist, "POST", base+"/upload/complete", nil); code != http.StatusNotFound {
		t.Errorf("complete for a withdrawn track: %d", code)
	}
	if s := e.trackStatus(track); s != "pending_upload" || len(e.convertJobs(track)) != 0 {
		t.Errorf("status %s, jobs %d", s, len(e.convertJobs(track)))
	}

	release := e.release(artist)
	rbase := "/api/artist/releases/" + release.String() + "/artwork"
	code, img := e.do(artist, "POST", rbase, map[string]any{"contentType": "image/png", "sizeBytes": len(pngBytes)})
	if code != http.StatusOK {
		t.Fatal(code)
	}
	key := img["key"].(string)
	e.storage.clientUpload(t, key, pngBytes)
	e.exec(`UPDATE releases SET deleted_at = now() WHERE id = $1`, release)
	if code, _ := e.do(artist, "POST", rbase, map[string]any{"contentType": "image/png", "sizeBytes": 10}); code != http.StatusNotFound {
		t.Errorf("artwork link for a withdrawn release: %d", code)
	}
	if code, _ := e.do(artist, "POST", rbase+"/complete", map[string]any{"key": key}); code != http.StatusNotFound {
		t.Errorf("artwork complete for a withdrawn release: %d", code)
	}
	var stored *string
	e.scan(`SELECT artwork_key FROM releases WHERE id = $1`, []any{release}, &stored)
	if stored != nil {
		t.Errorf("artwork_key = %v", *stored)
	}
}

func TestConvertNeverPublishesWithdrawn(t *testing.T) {
	tr := &fakeTranscoder{segments: 2}
	e := newEnv(t, withTranscoder(tr))
	w := &convertWorker{m: e.m}

	// Withdrawn before the job runs: nothing happens.
	before, etag := e.uploaded([]byte("master"))
	e.withdraw(before)
	if err := w.Work(context.Background(), job(before, etag, 1)); err != nil {
		t.Fatal(err)
	}
	if tr.calls != 0 || e.trackStatus(before) != "processing" || len(e.streamKeys(before)) != 0 {
		t.Errorf("calls %d, status %s, objects %v", tr.calls, e.trackStatus(before), e.streamKeys(before))
	}

	// Withdrawn while ffmpeg runs: the guarded update refuses to publish and
	// the output is removed.
	during, etag2 := e.uploaded([]byte("master"))
	tr.during = func() { e.withdraw(during) }
	if err := w.Work(context.Background(), job(during, etag2, 1)); err != nil {
		t.Fatal(err)
	}
	if s := e.trackStatus(during); s == "live" {
		t.Error("a withdrawn track went live")
	}
	if got := e.streamKeys(during); len(got) != 0 {
		t.Errorf("a withdrawn track has playable files: %v", got)
	}
	if prefix, _, _ := e.streamColumns(during); prefix != nil {
		t.Errorf("hls_prefix = %v", *prefix)
	}
}

func TestPurgeJob(t *testing.T) {
	e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 3}))
	w := &purgeWorker{m: e.m}
	run := func(id uuid.UUID) {
		t.Helper()
		if err := w.Work(context.Background(), &river.Job[PurgeArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 25}, Args: PurgeArgs{TrackID: id}}); err != nil {
			t.Fatal(err)
		}
	}

	// A playable track is left alone (for instance, restored before the job ran).
	live := e.converted()
	run(live)
	if got := e.streamKeys(live); len(got) != 6 {
		t.Fatalf("a live track lost files: %v", got)
	}

	for name, remove := range map[string]func(uuid.UUID){
		"taken down": func(id uuid.UUID) { e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, id) },
		"withdrawn":  e.withdraw,
	} {
		track := e.converted()
		remove(track)
		run(track)
		if got := e.streamKeys(track); len(got) != 0 {
			t.Errorf("%s: playable files remain: %v", name, got)
		}
		if _, ok := e.storage.get(originalKey(track)); !ok {
			t.Errorf("%s: the private master was removed", name)
		}
		if prefix, preview, key := e.streamColumns(track); prefix != nil || preview != nil || key != nil {
			t.Errorf("%s: stream columns were not cleared", name)
		}
		run(track) // running again is harmless
	}
	// Other tracks' files are untouched throughout.
	if got := e.streamKeys(live); len(got) != 6 {
		t.Fatalf("another track lost files: %v", got)
	}

	// A track row that no longer exists: all of its files go, master included.
	gone := e.converted()
	e.exec(`DELETE FROM tracks WHERE id = $1`, gone)
	run(gone)
	if _, ok := e.storage.get(originalKey(gone)); ok || len(e.streamKeys(gone)) != 0 {
		t.Errorf("files of a deleted track remain")
	}

	// The standby site does not purge.
	standby := e.converted()
	e.withdraw(standby)
	e.cfg.SiteActive = false
	err := w.Work(context.Background(), &river.Job[PurgeArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 25}, Args: PurgeArgs{TrackID: standby}})
	var snooze *rivertype.JobSnoozeError
	if !errors.As(err, &snooze) || len(e.streamKeys(standby)) != 6 {
		t.Errorf("standby: err %v, files %v", err, e.streamKeys(standby))
	}
}

func TestEnqueuePurgeTx(t *testing.T) {
	e := newEnv(t)
	track := e.liveTrack(e.artist(), time.Minute)
	ctx := context.Background()

	// Rolled back with the caller's transaction...
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.EnqueuePurgeTx(ctx, tx, track); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(ctx)
	if n := e.jobsOfKind("media_purge"); n != 0 {
		t.Fatalf("%d purge jobs after a rollback", n)
	}
	// ...and committed with it.
	tx, _ = e.pool.Begin(ctx)
	if err := e.m.EnqueuePurgeTx(ctx, tx, track); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var args string
	e.scan(`SELECT args::text FROM river_job WHERE kind = 'media_purge'`, nil, &args)
	if want := `{"trackId": "` + track.String() + `"}`; args != want {
		t.Errorf("job args = %s, want %s", args, want)
	}
}

func TestSweepPurgesAndReconverts(t *testing.T) {
	tr := &fakeTranscoder{segments: 3}
	e := newEnv(t, withTranscoder(tr))
	sweep := func() {
		t.Helper()
		if err := (&sweepWorker{m: e.m}).Work(context.Background(), &river.Job[SweepArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 1}}); err != nil {
			t.Fatal(err)
		}
	}

	live, takenDown, withdrawn := e.converted(), e.converted(), e.converted()
	e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, takenDown)
	e.withdraw(withdrawn)

	// The standby site's sweep does nothing.
	e.cfg.SiteActive = false
	sweep()
	if len(e.streamKeys(takenDown)) != 6 {
		t.Fatal("the standby site purged")
	}
	e.cfg.SiteActive = true

	// Nobody enqueued anything: the sweep alone finds both.
	sweep()
	if got := append(e.streamKeys(takenDown), e.streamKeys(withdrawn)...); len(got) != 0 {
		t.Fatalf("playable files remain after the sweep: %v", got)
	}
	if len(e.streamKeys(live)) != 6 {
		t.Fatal("the sweep removed a live track's files")
	}
	for _, id := range []uuid.UUID{takenDown, withdrawn} {
		if _, ok := e.storage.get(originalKey(id)); !ok {
			t.Errorf("the sweep removed a private master")
		}
	}
	if n := len(e.convertJobs(live)) + len(e.convertJobs(takenDown)) + len(e.convertJobs(withdrawn)); n != 0 {
		t.Fatalf("%d conversion jobs queued for tracks that need none", n)
	}

	// The takedown is reversed: status goes back to 'live', but the files are
	// gone, so the track is not playable until it has been converted again.
	e.exec(`UPDATE tracks SET status = 'live' WHERE id = $1`, takenDown)
	member := e.member()
	if code, _ := e.do(member, "POST", "/api/play/"+takenDown.String(), nil); code != http.StatusNotFound {
		t.Fatalf("play before reconversion: %d", code)
	}
	sweep()
	if s := e.trackStatus(takenDown); s != "processing" {
		t.Fatalf("restored track status = %s, want processing", s)
	}
	jobs := e.convertJobs(takenDown)
	if len(jobs) != 1 {
		t.Fatalf("%d conversion jobs for the restored track", len(jobs))
	}
	sweep() // a second sweep does not queue it twice
	if n := len(e.convertJobs(takenDown)); n != 1 {
		t.Fatalf("%d conversion jobs after a second sweep", n)
	}
	if err := (&convertWorker{m: e.m}).Work(context.Background(), job(takenDown, jobs[0].ETag, 1)); err != nil {
		t.Fatal(err)
	}
	if s := e.trackStatus(takenDown); s != "live" || len(e.streamKeys(takenDown)) != 6 {
		t.Fatalf("after reconversion: status %s, files %v", s, e.streamKeys(takenDown))
	}
	if code, _ := e.do(member, "POST", "/api/play/"+takenDown.String(), nil); code != http.StatusOK {
		t.Fatalf("play after reconversion: %d", code)
	}

	// A withdrawn track is never reconverted, whatever its status says.
	sweep()
	if s := e.trackStatus(withdrawn); s != "live" || len(e.convertJobs(withdrawn)) != 0 || len(e.streamKeys(withdrawn)) != 0 {
		t.Errorf("withdrawn track: status %s, jobs %d, files %v", s, len(e.convertJobs(withdrawn)), e.streamKeys(withdrawn))
	}
}

func TestEnqueueReconvertTx(t *testing.T) {
	e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 2}))
	ctx := context.Background()
	call := func(id uuid.UUID) bool {
		t.Helper()
		tx, err := e.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		queued, err := e.m.EnqueueReconvertTx(ctx, tx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return queued
	}

	// Still has its files: nothing to do.
	intact := e.converted()
	if call(intact) || e.trackStatus(intact) != "live" {
		t.Error("a track with its streams was sent back to conversion")
	}

	// Taken down, purged, restored by moderation in one transaction.
	track := e.converted()
	e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, track)
	if _, err := e.m.purgeTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	if call(track) {
		t.Error("a taken-down track was queued for conversion")
	}
	e.exec(`UPDATE tracks SET status = 'live' WHERE id = $1`, track)
	if !call(track) || e.trackStatus(track) != "processing" || len(e.convertJobs(track)) != 1 {
		t.Errorf("restore: status %s, jobs %d", e.trackStatus(track), len(e.convertJobs(track)))
	}

	// Withdrawn tracks are never reconverted.
	gone := e.converted()
	e.withdraw(gone)
	if _, err := e.m.purgeTrack(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if call(gone) {
		t.Error("a withdrawn track was queued for conversion")
	}
}
