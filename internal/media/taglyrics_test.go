package media

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/media/store"
	"github.com/danotchuuy/radio/internal/web"
)

// fakeTagReader returns the same tags for every file.
type fakeTagReader struct {
	mu    sync.Mutex
	tags  map[string]string
	err   error
	calls int
}

func (f *fakeTagReader) ReadTags(context.Context, string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.tags, f.err
}

func withTags(r TagReader) envOpt {
	return func(_ *config.Config, o *Options) { o.TagReader = r }
}

// withLyricSync turns automatic lyric sync on without a transcriber that works.
func withLyricSync() envOpt {
	return func(c *config.Config, _ *Options) { c.LyricsSyncModel = "/models/ggml-small.bin" }
}

func TestParseFFMetadata(t *testing.T) {
	in := ";FFMETADATA1\n" +
		"title=Starship\n" +
		"artist=A \\= B\n" +
		"LYRICS=line one\\\nline two\\\n\\\nline \\;three\\# \\\\ end\n" +
		"# a comment=not a key\n" +
		"; another\n" +
		"empty=\n" +
		"title=second title is ignored\n" +
		"[STREAM]\n" +
		"lyrics-eng=stream lyrics\n" +
		"[CHAPTER]\n" +
		"title=chapter\n"
	got := parseFFMetadata(in)
	want := map[string]string{
		"title":  "Starship",
		"artist": "A = B",
		"lyrics": "line one\nline two\n\nline ;three# \\ end",
		"empty":  "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
	if got := parseFFMetadata(""); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
	// CRLF line ends and a key with an escaped '='.
	if got := parseFFMetadata("a\\=b=c\r\n"); got["a=b"] != "c\r" {
		t.Fatalf("escaped key: %#v", got)
	}
}

func TestLyricsFromMetadata(t *testing.T) {
	cases := []struct {
		tags map[string]string
		want string
	}{
		{map[string]string{"lyrics": "a", "lyrics-eng": "b"}, "a"},
		{map[string]string{"lyrics": "  ", "lyrics-eng": "b", "lyrics-fra": "c"}, "b"},
		{map[string]string{"lyrics-fra": "c", "lyrics-deu": "d", "unsyncedlyrics": "u"}, "d"},
		{map[string]string{"unsyncedlyrics": "u", "title": "t"}, "u"},
		{map[string]string{"title": "t"}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := lyricsFromMetadata(c.tags); got != c.want {
			t.Errorf("%v: got %q want %q", c.tags, got, c.want)
		}
	}
}

func ms(v int32) *int32 { return &v }

func TestTagLyricLines(t *testing.T) {
	t.Run("suno glued labels", func(t *testing.T) {
		// How Suno writes USLT: each section label stuck to the line before it.
		in := "[Intro]\r\nengines humming\r\nno more waiting time[Verse 1]\r\nstars go by\r\nwe ride[Chorus]\r\nstarship phonk\r\n\r\n\r\n\r\nfly away [Outro] [Fade out]"
		got, ok := tagLyricLines(in)
		want := []tagLine{
			{Text: "[Intro]"},
			{Text: "engines humming"},
			{Text: "no more waiting time"},
			{},
			{Text: "[Verse 1]"},
			{Text: "stars go by"},
			{Text: "we ride"},
			{},
			{Text: "[Chorus]"},
			{Text: "starship phonk"},
			{},
			{Text: "fly away"},
			{},
			{Text: "[Outro] [Fade out]"},
		}
		if !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %s", dump(got))
		}
		if tagLinesSynced(got) {
			t.Fatal("plain lyrics reported synced")
		}
	})
	t.Run("cues and ordinary brackets stay", func(t *testing.T) {
		got, ok := tagLyricLines("[whispered] I know\nI said [laughs]\nthe end of the line")
		if !ok || len(got) != 3 || got[0].Text != "[whispered] I know" || got[1].Text != "I said [laughs]" {
			t.Fatalf("got %s", dump(got))
		}
	})
	t.Run("lrc", func(t *testing.T) {
		in := "[ar:Someone]\n[ti:Song]\n[offset:+0]\n[00:01.50]first line\n[00:03.250][Chorus]\n[00:04.1]second line\n[01:02.03][01:30.00]third line\nno time here"
		got, ok := tagLyricLines(in)
		want := []tagLine{
			{Text: "first line", TimeMs: ms(1500)},
			{Text: "[Chorus]"},
			{Text: "second line", TimeMs: ms(4100)},
			{Text: "third line", TimeMs: ms(62030)},
			{Text: "no time here"},
		}
		if !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %s", dump(got))
		}
		if tagLinesSynced(got) {
			t.Fatal("a line without a time, yet synced")
		}
		full, _ := tagLyricLines("[00:01.00]a\n\n[00:02.00]b")
		if !tagLinesSynced(full) || len(full) != 3 {
			t.Fatalf("fully timed: %s", dump(full))
		}
	})
	t.Run("times going backwards are all dropped", func(t *testing.T) {
		got, ok := tagLyricLines("[00:05.00]one\n[00:02.00]two\n[00:09.00]three")
		if !ok || len(got) != 3 {
			t.Fatalf("got %s", dump(got))
		}
		for _, l := range got {
			if l.TimeMs != nil {
				t.Fatalf("kept a time: %s", dump(got))
			}
		}
	})
	t.Run("gaps", func(t *testing.T) {
		got, _ := tagLyricLines("\n\n  \nfirst\n\n\n\t\nsecond\n\n")
		if want := []tagLine{{Text: "first"}, {}, {Text: "second"}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %s", dump(got))
		}
	})
	t.Run("nothing sung", func(t *testing.T) {
		for _, in := range []string{"", "\n\n", "[Intro]\n[Instrumental]\n[Outro]", "[ar:x]\n[ti:y]", "♪ ♪"} {
			if got, ok := tagLyricLines(in); ok {
				t.Errorf("%q kept: %s", in, dump(got))
			}
		}
	})
	t.Run("limits", func(t *testing.T) {
		if _, ok := tagLyricLines(strings.Repeat("la", 151)); ok {
			t.Error("a line over 300 characters was kept")
		}
		if _, ok := tagLyricLines(strings.Repeat("la", 150)); !ok {
			t.Error("a line of 300 characters was refused")
		}
		if _, ok := tagLyricLines(strings.Repeat("word\n", 501)); ok {
			t.Error("over 500 lines kept")
		}
		if _, ok := tagLyricLines(strings.Repeat("word\n", 500)); !ok {
			t.Error("500 lines refused")
		}
		long := strings.Repeat(strings.Repeat("x", 99)+" y\n", 200) // 200 lines of 101 runes
		if _, ok := tagLyricLines(long); ok {
			t.Error("over 20000 characters kept")
		}
	})
}

func dump(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestFFmpegTagReader writes lyrics into real files and reads them back.
func TestFFmpegTagReader(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	dir := t.TempDir()
	lyrics := "no more waiting time[Verse 1]\nstars go by = fast; # yes \\ no\n\nlast line"
	make := func(name string, args ...string) string {
		out := filepath.Join(dir, name)
		base := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1"}
		cmd := exec.Command(ff, append(append(base, args...), out)...)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %s: %v\n%s", name, err, b)
		}
		return out
	}
	// ID3 USLT, which ffmpeg names lyrics-<language>, as Suno's MP3s carry it.
	mp3 := make("song.mp3", "-c:a", "libmp3lame", "-id3v2_version", "3", "-metadata", "lyrics-eng="+lyrics)
	// A Vorbis comment in upper case, as most taggers write it in FLAC.
	flac := make("song.flac", "-c:a", "flac", "-metadata", "LYRICS="+lyrics)

	r := ffmpegTagReader{Path: ff}
	for _, f := range []string{mp3, flac} {
		tags, err := r.ReadTags(context.Background(), f)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if got := lyricsFromMetadata(tags); got != lyrics {
			t.Fatalf("%s: lyrics %q from %v", filepath.Base(f), got, tags)
		}
		lines, ok := tagLyricLines(lyricsFromMetadata(tags))
		if !ok || lines[0].Text != "no more waiting time" || lines[2].Text != "[Verse 1]" {
			t.Fatalf("%s: lines %s", filepath.Base(f), dump(lines))
		}
	}
	if _, err := r.ReadTags(context.Background(), filepath.Join(dir, "missing.mp3")); err == nil {
		t.Fatal("a missing file read without an error")
	}
	junk := filepath.Join(dir, "junk.mp3")
	if err := os.WriteFile(junk, []byte("not audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadTags(context.Background(), junk); err == nil {
		t.Fatal("a file that is not audio read without an error")
	}
}

const sunoLyrics = "[Intro]\nengines humming\nno more waiting time[Verse 1]\nstars go by\nwe ride"

// tagRow is a track's track_tag_lyrics row, if any.
func (e *env) tagRow(track uuid.UUID) (lines string, dismissed bool, found bool) {
	var raw []byte
	var d *time.Time
	e.scan(`SELECT lines, dismissed_at FROM track_tag_lyrics WHERE track_id = $1`, []any{track}, &raw, &d)
	return string(raw), d != nil, raw != nil
}

type autosyncRow struct {
	Source, Status string
	Lines          []string
	Jobs           int
}

func (e *env) autosyncs(track uuid.UUID) []autosyncRow {
	rows, err := e.pool.Query(context.Background(), `SELECT source, status, lines FROM lyrics_autosyncs WHERE track_id = $1 ORDER BY requested_at`, track)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []autosyncRow
	for rows.Next() {
		var r autosyncRow
		var raw []byte
		if err := rows.Scan(&r.Source, &r.Status, &raw); err != nil {
			e.t.Fatal(err)
		}
		_ = json.Unmarshal(raw, &r.Lines)
		out = append(out, r)
	}
	return out
}

func (e *env) autosyncJobs() int {
	var n int
	e.scan(`SELECT count(*) FROM river_job WHERE kind = $1`, []any{AutosyncArgs{}.Kind()}, &n)
	return n
}

func TestConvertKeepsTagLyrics(t *testing.T) {
	tags := &fakeTagReader{tags: map[string]string{"lyrics-eng": sunoLyrics, "title": "Starship"}}
	e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 4}), withTags(tags), withLyricSync())
	track, etag := e.uploaded([]byte("master"))
	var artist uuid.UUID
	e.scan(`SELECT artist_id FROM tracks WHERE id = $1`, []any{track}, &artist)
	owner := web.Identity{UserID: e.user(), ArtistID: artist}

	if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1)); err != nil {
		t.Fatal(err)
	}
	if s := e.trackStatus(track); s != "live" {
		t.Fatalf("status %s", s)
	}
	// Kept aside, not published as the track's lyrics.
	var published []byte
	e.scan(`SELECT lyrics FROM tracks WHERE id = $1`, []any{track}, &published)
	if published != nil {
		t.Fatalf("tag lyrics were published: %s", published)
	}
	if _, _, found := e.tagRow(track); !found {
		t.Fatal("tag lyrics not stored")
	}
	// A sync was asked for on the site's behalf, with the editor's lines.
	reqs := e.autosyncs(track)
	if len(reqs) != 1 || reqs[0].Source != "tags" || reqs[0].Status != "queued" || e.autosyncJobs() != 1 {
		t.Fatalf("requests %+v, jobs %d", reqs, e.autosyncJobs())
	}
	wantLines := []string{"[Intro]", "engines humming", "no more waiting time", "", "[Verse 1]", "stars go by", "we ride"}
	if !reflect.DeepEqual(reqs[0].Lines, wantLines) {
		t.Fatalf("sync lines %q", reqs[0].Lines)
	}
	var audits int
	e.scan(`SELECT count(*) FROM audit_entries WHERE action = 'lyrics.autosync.request' AND actor = 'system' AND subject_id = $1`, []any{track.String()}, &audits)
	if audits != 1 {
		t.Fatalf("audit entries %d", audits)
	}
	// It does not count towards the artist's own daily limit.
	n, err := store.New(e.pool).CountAutosyncsSince(context.Background(), store.CountAutosyncsSinceParams{ArtistID: artist, Since: e.clock.Now().Add(-24 * time.Hour)})
	if err != nil || n != 0 {
		t.Fatalf("counted %d %v", n, err)
	}

	// The owner sees them; nobody else does.
	stranger := e.artist()
	code, body := e.do(owner, "GET", "/api/artist/tracks/"+track.String()+"/lyrics/from-tags", nil)
	if code != 200 || body["synced"] != false || len(body["lines"].([]any)) != 7 {
		t.Fatalf("from-tags: %d %v", code, body)
	}
	if code, _ := e.do(stranger, "GET", "/api/artist/tracks/"+track.String()+"/lyrics/from-tags", nil); code != 404 {
		t.Fatalf("stranger read them: %d", code)
	}
	code, body = e.do(owner, "GET", "/api/artist/lyrics/to-confirm", nil)
	items, _ := body["items"].([]any)
	if code != 200 || len(items) != 1 {
		t.Fatalf("to-confirm: %d %v", code, body)
	}
	item := items[0].(map[string]any)
	if item["track"].(map[string]any)["id"] != track.String() || item["autosync"].(map[string]any)["source"] != "tags" || item["foundAt"] == nil {
		t.Fatalf("item %v", item)
	}
	if _, body := e.do(stranger, "GET", "/api/artist/lyrics/to-confirm", nil); len(body["items"].([]any)) != 0 {
		t.Fatalf("stranger's list: %v", body)
	}
	if code, _ := e.do(e.member(), "GET", "/api/artist/lyrics/to-confirm", nil); code != 403 {
		t.Fatalf("a member listed: %d", code)
	}

	// Dismissing: only the owner, then they are gone.
	if code, _ := e.do(stranger, "DELETE", "/api/artist/tracks/"+track.String()+"/lyrics/from-tags", nil); code != 404 {
		t.Fatalf("stranger dismissed: %d", code)
	}
	if code, _ := e.do(owner, "DELETE", "/api/artist/tracks/"+track.String()+"/lyrics/from-tags", nil); code != 204 {
		t.Fatalf("dismiss: %d", code)
	}
	if code, _ := e.do(owner, "DELETE", "/api/artist/tracks/"+track.String()+"/lyrics/from-tags", nil); code != 404 {
		t.Fatalf("dismissed twice: %d", code)
	}
	if code, _ := e.do(owner, "GET", "/api/artist/tracks/"+track.String()+"/lyrics/from-tags", nil); code != 404 {
		t.Fatalf("dismissed, still served: %d", code)
	}
	if _, body := e.do(owner, "GET", "/api/artist/lyrics/to-confirm", nil); len(body["items"].([]any)) != 0 {
		t.Fatalf("dismissed, still listed: %v", body)
	}

	// A new upload of the track offers its lyrics again.
	e.clock.Advance(time.Minute)
	key := originalKey(track)
	e.exec(`UPDATE tracks SET status = 'processing' WHERE id = $1`, track)
	e.storage.presigns[key] = PutSpec{ContentType: "audio/flac", Size: 7, Metadata: map[string]string{metaOwner: artist.String()}}
	e.storage.clientUpload(t, key, []byte("master2"))
	info, _ := e.storage.Head(context.Background(), key)
	if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, info.ETag, 1)); err != nil {
		t.Fatal(err)
	}
	if _, dismissed, found := e.tagRow(track); !found || dismissed {
		t.Fatalf("re-upload: found %v dismissed %v", found, dismissed)
	}
	if reqs := e.autosyncs(track); len(reqs) != 2 || reqs[0].Status != "superseded" || reqs[1].Source != "tags" {
		t.Fatalf("re-upload requests %+v", reqs)
	}

	// Saving lyrics confirms them: the hook forgets them.
	if err := e.m.ConfirmTagLyrics(context.Background(), track); err != nil {
		t.Fatal(err)
	}
	if _, _, found := e.tagRow(track); found {
		t.Fatal("confirmed lyrics still stored")
	}
}

func TestTagLyricsSkipped(t *testing.T) {
	t.Run("track with lyrics", func(t *testing.T) {
		tags := &fakeTagReader{tags: map[string]string{"lyrics": sunoLyrics}}
		e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 4}), withTags(tags), withLyricSync())
		track, etag := e.uploaded([]byte("master"))
		e.exec(`UPDATE tracks SET lyrics = '{"lines":[{"text":"mine","timeMs":null}]}' WHERE id = $1`, track)
		if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1)); err != nil {
			t.Fatal(err)
		}
		if _, _, found := e.tagRow(track); found {
			t.Fatal("stored over the artist's lyrics")
		}
		if n := len(e.autosyncs(track)); n != 0 || e.autosyncJobs() != 0 {
			t.Fatalf("queued %d", n)
		}
	})
	t.Run("synced lyrics", func(t *testing.T) {
		tags := &fakeTagReader{tags: map[string]string{"lyrics": "[00:01.00]one\n[00:02.00]two"}}
		e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 4}), withTags(tags), withLyricSync())
		track, etag := e.uploaded([]byte("master"))
		if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1)); err != nil {
			t.Fatal(err)
		}
		if _, _, found := e.tagRow(track); !found {
			t.Fatal("not stored")
		}
		if n := len(e.autosyncs(track)); n != 0 {
			t.Fatalf("synced lyrics queued a sync: %d", n)
		}
		var artist uuid.UUID
		e.scan(`SELECT artist_id FROM tracks WHERE id = $1`, []any{track}, &artist)
		_, body := e.do(web.Identity{UserID: e.user(), ArtistID: artist}, "GET", "/api/artist/lyrics/to-confirm", nil)
		item := body["items"].([]any)[0].(map[string]any)
		if item["synced"] != true || item["autosync"] != nil {
			t.Fatalf("item %v", item)
		}
	})
	t.Run("sync off", func(t *testing.T) {
		tags := &fakeTagReader{tags: map[string]string{"lyrics": sunoLyrics}}
		e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 4}), withTags(tags))
		track, etag := e.uploaded([]byte("master"))
		if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1)); err != nil {
			t.Fatal(err)
		}
		if _, _, found := e.tagRow(track); !found {
			t.Fatal("not stored")
		}
		if n := len(e.autosyncs(track)); n != 0 {
			t.Fatalf("queued with sync off: %d", n)
		}
	})
	t.Run("too long a track", func(t *testing.T) {
		tags := &fakeTagReader{tags: map[string]string{"lyrics": sunoLyrics}}
		// 6 s a segment: 301 segments is just over 30 minutes.
		e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 301}), withTags(tags), withLyricSync(), func(c *config.Config, _ *Options) { c.UploadMaxMinutes = 60 })
		track, etag := e.uploaded([]byte("master"))
		if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1)); err != nil {
			t.Fatal(err)
		}
		if s := e.trackStatus(track); s != "live" {
			t.Fatalf("status %s", s)
		}
		if n := len(e.autosyncs(track)); n != 0 {
			t.Fatalf("queued for a long track: %d", n)
		}
	})
	t.Run("too many words", func(t *testing.T) {
		words := strings.TrimSpace(strings.Repeat("la ", 60))
		tags := &fakeTagReader{tags: map[string]string{"lyrics": strings.Repeat(words+"\n", maxAlignUnits/60+1)}}
		e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 4}), withTags(tags), withLyricSync())
		track, etag := e.uploaded([]byte("master"))
		if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1)); err != nil {
			t.Fatal(err)
		}
		if n := len(e.autosyncs(track)); n != 0 {
			t.Fatalf("queued over the word limit: %d", n)
		}
	})
	t.Run("unreadable tags", func(t *testing.T) {
		tags := &fakeTagReader{err: errors.New("ffmpeg: invalid data")}
		e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 4}), withTags(tags), withLyricSync())
		track, etag := e.uploaded([]byte("master"))
		if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1)); err != nil {
			t.Fatal(err)
		}
		if s := e.trackStatus(track); s != "live" || tags.calls != 1 {
			t.Fatalf("status %s, reads %d", s, tags.calls)
		}
		if _, _, found := e.tagRow(track); found {
			t.Fatal("stored something")
		}
	})
}

func TestReleasedHeldUploadSyncsTagLyrics(t *testing.T) {
	tags := &fakeTagReader{tags: map[string]string{"lyrics-eng": sunoLyrics}}
	e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 10}), withFingerprints(t), withTags(tags), withLyricSync())
	alice, bob := e.artist(), e.artist()
	admin := web.Identity{UserID: e.user(), IsAdmin: true}
	e.convertFixture(alice, "a_wav")
	copied := e.convertFixture(bob, "a_trim_wav")
	if s := e.trackStatus(copied); s != "held" {
		t.Fatalf("copy: %s", s)
	}
	// Kept while held, but no sync until it is released.
	if _, _, found := e.tagRow(copied); !found {
		t.Fatal("held upload's lyrics not kept")
	}
	if n := len(e.autosyncs(copied)); n != 0 {
		t.Fatalf("held upload queued a sync: %d", n)
	}
	_, body := e.do(admin, "GET", "/api/admin/duplicates", nil)
	matchID := body["items"].([]any)[0].(map[string]any)["id"].(string)
	if code, b := e.do(admin, "POST", "/api/admin/duplicates/"+matchID+"/resolve", map[string]any{"action": "release"}); code != 204 {
		t.Fatalf("release: %d %v", code, b)
	}
	if reqs := e.autosyncs(copied); len(reqs) != 1 || reqs[0].Source != "tags" {
		t.Fatalf("after release: %+v", reqs)
	}
}
