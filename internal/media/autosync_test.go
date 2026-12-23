package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/web"

	"github.com/danotchuuy/radio/internal/whisper"
)

type fakeTranscriber struct {
	mu      sync.Mutex
	heard   []whisper.Unit
	how     whisper.Heard // separation, error and gated count to report
	err     error
	calls   int
	srcData string
	prompt  string
}

func (f *fakeTranscriber) Transcribe(_ context.Context, src, _ string, prompt string) (whisper.Heard, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	b, _ := os.ReadFile(src)
	f.srcData, f.prompt = string(b), prompt
	h := f.how
	h.Units = f.heard
	return h, f.err
}

func withTranscriber(tr Transcriber) envOpt {
	return func(c *config.Config, o *Options) {
		c.LyricsSyncModel = "/models/ggml-small.bin"
		o.Transcriber = tr
	}
}

// syncableTrack is a live track by artist with its original in storage.
func (e *env) syncableTrack(artist uuid.UUID) uuid.UUID {
	e.t.Helper()
	id := e.track(web.Identity{ArtistID: artist}, "live")
	key := originalKey(id)
	e.exec(`UPDATE tracks SET original_key = $2, duration_ms = 180000 WHERE id = $1`, id, key)
	if err := e.storage.Put(context.Background(), key, strings.NewReader("master-audio"), 12, "audio/flac"); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func autosyncJob(id uuid.UUID, attempt int) *river.Job[AutosyncArgs] {
	return &river.Job[AutosyncArgs]{JobRow: &rivertype.JobRow{Attempt: attempt, MaxAttempts: 2}, Args: AutosyncArgs{RequestID: id}}
}

// lastRequest is the id of the newest auto-sync request for a track.
func (e *env) lastRequest(track uuid.UUID) uuid.UUID {
	var id uuid.UUID
	e.scan(`SELECT id FROM lyrics_autosyncs WHERE track_id = $1 ORDER BY requested_at DESC LIMIT 1`, []any{track}, &id)
	return id
}

func TestAutosyncFlow(t *testing.T) {
	tr := &fakeTranscriber{heard: heardOf("hello there world out there", 1000, 1000)}
	e := newEnv(t, withTranscriber(tr))
	a := e.artist()
	track := e.syncableTrack(a.ArtistID)
	path := "/api/artist/tracks/" + track.String() + "/lyrics/autosync"
	// A [cue] is not sung, so it stays out of the prompt.
	body := map[string]any{"lines": []string{" Hello there ", "", "World [softly] out there"}}

	if code, _ := e.do(a, "GET", path, nil); code != 404 {
		t.Fatalf("before any request: %d", code)
	}
	if code, _ := e.do(e.artist(), "POST", path, body); code != 404 {
		t.Errorf("another artist's track: %d", code)
	}
	if code, _ := e.do(a, "POST", path, map[string]any{"lines": []string{"", "  ", "!!", "[Chorus]"}}); code != 422 {
		t.Errorf("no sung words: %d", code)
	}
	code, got := e.do(a, "POST", path, body)
	if code != 202 || got["status"] != "queued" {
		t.Fatalf("start: %d %v", code, got)
	}
	var kind, queue string
	e.scan(`SELECT kind, queue FROM river_job ORDER BY id DESC LIMIT 1`, nil, &kind, &queue)
	if kind != "media_lyrics_autosync" || queue != AutosyncQueue {
		t.Errorf("job %s on queue %s", kind, queue)
	}

	req := e.lastRequest(track)
	if err := (&autosyncWorker{m: e.m}).Work(context.Background(), autosyncJob(req, 1)); err != nil {
		t.Fatal(err)
	}
	if tr.srcData != "master-audio" || tr.prompt != "Hello there World out there" {
		t.Errorf("transcriber got %q with prompt %q", tr.srcData, tr.prompt)
	}
	code, got = e.do(a, "GET", path, nil)
	if code != 200 || got["status"] != "done" {
		t.Fatalf("after the job: %d %v", code, got)
	}
	s := got["suggestions"].([]any)
	first, third := s[0].(map[string]any), s[2].(map[string]any)
	if first["timeMs"] != float64(1000-alignLeadMs) || third["timeMs"] != float64(3000-alignLeadMs) || first["sure"] != true {
		t.Errorf("suggestions %v", s)
	}
	if lines := got["lines"].([]any); len(lines) != 3 || lines[0] != "Hello there" {
		t.Errorf("lines %v", lines)
	}
	if code, _ := e.do(e.artist(), "GET", path, nil); code != 404 {
		t.Errorf("another artist reads the result: %d", code)
	}
}

func TestAutosyncSupersede(t *testing.T) {
	tr := &fakeTranscriber{heard: heardOf("one two", 0, 1000)}
	e := newEnv(t, withTranscriber(tr))
	a := e.artist()
	track := e.syncableTrack(a.ArtistID)
	path := "/api/artist/tracks/" + track.String() + "/lyrics/autosync"
	e.do(a, "POST", path, map[string]any{"lines": []string{"one"}})
	first := e.lastRequest(track)
	e.clock.Advance(time.Second)
	e.do(a, "POST", path, map[string]any{"lines": []string{"one", "two"}})
	second := e.lastRequest(track)

	if err := (&autosyncWorker{m: e.m}).Work(context.Background(), autosyncJob(first, 1)); err != nil || tr.calls != 0 {
		t.Fatalf("the replaced request ran: err %v, calls %d", err, tr.calls)
	}
	_, got := e.do(a, "GET", path, nil)
	if got["status"] != "queued" || len(got["lines"].([]any)) != 2 {
		t.Errorf("GET shows %v, want the newer request", got)
	}
	if err := (&autosyncWorker{m: e.m}).Work(context.Background(), autosyncJob(second, 1)); err != nil || tr.calls != 1 {
		t.Fatalf("err %v, calls %d", err, tr.calls)
	}
}

func TestAutosyncFailures(t *testing.T) {
	run := func(t *testing.T, tr *fakeTranscriber, lines []string, attempt int, setup func(e *env, track uuid.UUID)) (error, map[string]any) {
		t.Helper()
		e := newEnv(t, withTranscriber(tr))
		a := e.artist()
		track := e.syncableTrack(a.ArtistID)
		path := "/api/artist/tracks/" + track.String() + "/lyrics/autosync"
		if code, got := e.do(a, "POST", path, map[string]any{"lines": lines}); code != 202 {
			t.Fatalf("start: %d %v", code, got)
		}
		if setup != nil {
			setup(e, track)
		}
		err := (&autosyncWorker{m: e.m}).Work(context.Background(), autosyncJob(e.lastRequest(track), attempt))
		_, got := e.do(a, "GET", path, nil)
		return err, got
	}

	t.Run("the recogniser is missing: failed at once with a clear message", func(t *testing.T) {
		err, got := run(t, &fakeTranscriber{err: fmt.Errorf("%w: no such file", whisper.ErrUnavailable)}, []string{"words"}, 1, nil)
		if !strings.Contains(fmt.Sprint(err), "not available") || got["status"] != "failed" || !strings.Contains(got["error"].(string), "not available") {
			t.Errorf("err %v, got %v", err, got)
		}
	})
	t.Run("nothing matches: failed with a message", func(t *testing.T) {
		_, got := run(t, &fakeTranscriber{heard: heardOf("thank you for watching", 0, 100)}, []string{"completely different"}, 1, nil)
		if got["status"] != "failed" || !strings.Contains(got["error"].(string), "could not be matched") {
			t.Errorf("got %v", got)
		}
	})
	t.Run("a passing failure is retried, then reported on the last attempt", func(t *testing.T) {
		boom := errors.New("disk full")
		err, got := run(t, &fakeTranscriber{err: boom}, []string{"words"}, 1, nil)
		if !errors.Is(err, boom) || got["status"] != "running" {
			t.Errorf("first attempt: err %v, got %v", err, got)
		}
		_, got = run(t, &fakeTranscriber{err: boom}, []string{"words"}, 2, nil)
		if got["status"] != "failed" || !strings.Contains(got["error"].(string), "Try again later") {
			t.Errorf("last attempt: %v", got)
		}
	})
	t.Run("a track taken down after the request is not listened to", func(t *testing.T) {
		tr := &fakeTranscriber{heard: heardOf("words", 0, 100)}
		_, got := run(t, tr, []string{"words"}, 1, func(e *env, track uuid.UUID) {
			e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, track)
		})
		if got["status"] != "failed" || tr.calls != 0 {
			t.Errorf("got %v, calls %d", got, tr.calls)
		}
	})
	t.Run("the standby site leaves the job for later", func(t *testing.T) {
		tr := &fakeTranscriber{}
		e := newEnv(t, withTranscriber(tr))
		e.cfg.SiteActive = false
		err := (&autosyncWorker{m: e.m}).Work(context.Background(), autosyncJob(uuid.New(), 1))
		var snooze *river.JobSnoozeError
		if !errors.As(err, &snooze) {
			t.Errorf("err %v, want a snooze", err)
		}
	})
}

func TestAutosyncRequests(t *testing.T) {
	t.Run("off unless a model is set", func(t *testing.T) {
		e := newEnv(t)
		a := e.artist()
		track := e.syncableTrack(a.ArtistID)
		if code, _ := e.do(a, "POST", "/api/artist/tracks/"+track.String()+"/lyrics/autosync", map[string]any{"lines": []string{"x"}}); code != 503 {
			t.Errorf("status %d", code)
		}
	})
	e := newEnv(t, withTranscriber(&fakeTranscriber{}))
	a := e.artist()
	body := map[string]any{"lines": []string{"words"}}
	t.Run("only live tracks", func(t *testing.T) {
		track := e.track(a, "processing")
		if code, _ := e.do(a, "POST", "/api/artist/tracks/"+track.String()+"/lyrics/autosync", body); code != 409 {
			t.Errorf("status %d", code)
		}
	})
	t.Run("not very long tracks", func(t *testing.T) {
		track := e.syncableTrack(a.ArtistID)
		e.exec(`UPDATE tracks SET duration_ms = $2 WHERE id = $1`, track, (autosyncMaxTrack + time.Second).Milliseconds())
		if code, _ := e.do(a, "POST", "/api/artist/tracks/"+track.String()+"/lyrics/autosync", body); code != 422 {
			t.Errorf("status %d", code)
		}
	})
	t.Run("a daily limit per artist", func(t *testing.T) {
		track := e.syncableTrack(a.ArtistID)
		path := "/api/artist/tracks/" + track.String() + "/lyrics/autosync"
		for i := range autosyncPerDay {
			if code, got := e.do(a, "POST", path, body); code != 202 {
				t.Fatalf("request %d: %d %v", i+1, code, got)
			}
		}
		if code, _ := e.do(a, "POST", path, body); code != 429 {
			t.Errorf("over the limit: %d", code)
		}
		e.clock.Advance(25 * time.Hour)
		if code, _ := e.do(a, "POST", path, body); code != 202 {
			t.Errorf("a day later: %d", code)
		}
	})
}

// Each request records what was heard: the separated vocals, the full mix
// after a failed separation (with why), or nothing with separation off. A
// fallback still finishes the sync.
func TestAutosyncRecordsSeparation(t *testing.T) {
	for name, c := range map[string]struct {
		how     whisper.Heard
		sep     *string
		sepErr  *string
		heard   string
		status  string
		message string
	}{
		"separation off":   {whisper.Heard{}, nil, nil, "hello world", "done", ""},
		"vocals separated": {whisper.Heard{Separation: whisper.SeparatedVocals, Gated: 3}, ptr("vocals"), nil, "hello world", "done", ""},
		"fell back":        {whisper.Heard{Separation: whisper.FullMix, SeparationError: "separation took longer than 15m0s"}, ptr("full_mix"), ptr("separation took longer than 15m0s"), "hello world", "done", ""},
		"fell back, no match": {whisper.Heard{Separation: whisper.FullMix, SeparationError: "demucs: out of memory"}, ptr("full_mix"), ptr("demucs: out of memory"),
			"thank you for watching", "failed", "The singing could not be matched"},
	} {
		t.Run(name, func(t *testing.T) {
			tr := &fakeTranscriber{heard: heardOf(c.heard, 1000, 1000), how: c.how}
			e := newEnv(t, withTranscriber(tr))
			a := e.artist()
			track := e.syncableTrack(a.ArtistID)
			path := "/api/artist/tracks/" + track.String() + "/lyrics/autosync"
			if code, got := e.do(a, "POST", path, map[string]any{"lines": []string{"Hello", "World"}}); code != 202 {
				t.Fatalf("start: %d %v", code, got)
			}
			req := e.lastRequest(track)
			_ = (&autosyncWorker{m: e.m}).Work(context.Background(), autosyncJob(req, 1))
			var status string
			var sep, sepErr, msg *string
			e.scan(`SELECT status, separation, separation_error, error FROM lyrics_autosyncs WHERE id = $1`, []any{req}, &status, &sep, &sepErr, &msg)
			if status != c.status || !samePtr(sep, c.sep) || !samePtr(sepErr, c.sepErr) {
				t.Errorf("recorded %s, separation %v, error %v", status, deref(sep), deref(sepErr))
			}
			if c.message != "" && (msg == nil || !strings.Contains(*msg, c.message)) {
				t.Errorf("message %v", deref(msg))
			}
		})
	}
}

func ptr(s string) *string { return &s }

func samePtr(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func deref(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}
