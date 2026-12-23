package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// fakeTranscoder writes what ffmpeg would, without ffmpeg.
type fakeTranscoder struct {
	segments int
	err      error
	during   func() // runs while the "conversion" is in progress
	calls    int
	gotKey   []byte
}

func (f *fakeTranscoder) Transcode(_ context.Context, src, outDir string, key []byte) (time.Duration, error) {
	f.calls++
	f.gotKey = append([]byte(nil), key...)
	if _, err := os.Stat(src); err != nil {
		return 0, fmt.Errorf("source was not downloaded: %w", err)
	}
	if f.during != nil {
		f.during()
	}
	if f.err != nil {
		return 0, f.err
	}
	var pl strings.Builder
	pl.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	pl.WriteString("#EXT-X-KEY:METHOD=AES-128,URI=\"key\"\n")
	for i := 0; i < f.segments; i++ {
		name := fmt.Sprintf("seg_%05d.ts", i)
		fmt.Fprintf(&pl, "#EXTINF:6.000000,\n%s\n", name)
		if err := os.WriteFile(filepath.Join(outDir, name), []byte("segment"), 0o600); err != nil {
			return 0, err
		}
	}
	pl.WriteString("#EXT-X-ENDLIST\n")
	// Files a real run leaves beside the outputs must never be uploaded.
	_ = os.WriteFile(filepath.Join(outDir, "enc.key"), key, 0o600)
	_ = os.WriteFile(filepath.Join(outDir, "enc.keyinfo"), []byte("key\n/tmp/enc.key\n"), 0o600)
	if err := os.WriteFile(filepath.Join(outDir, playlistName), []byte(pl.String()), 0o600); err != nil {
		return 0, err
	}
	if err := os.WriteFile(filepath.Join(outDir, previewName), []byte("preview"), 0o600); err != nil {
		return 0, err
	}
	return time.Duration(f.segments) * 6 * time.Second, nil
}

func job(track uuid.UUID, etag string, attempt int) *river.Job[ConvertArgs] {
	return &river.Job[ConvertArgs]{
		JobRow: &rivertype.JobRow{Attempt: attempt, MaxAttempts: convertMaxAttempts},
		Args:   ConvertArgs{TrackID: track, ETag: etag},
	}
}

// uploaded creates a track in 'processing' whose master is in storage.
func (e *env) uploaded(data []byte) (uuid.UUID, string) {
	e.t.Helper()
	artist := e.artist()
	track := e.track(artist, "processing")
	key := originalKey(track)
	e.exec(`UPDATE tracks SET original_key = $2 WHERE id = $1`, track, key)
	e.storage.presigns[key] = PutSpec{ContentType: "audio/flac", Size: int64(len(data)), Metadata: map[string]string{metaOwner: artist.ArtistID.String()}}
	e.storage.clientUpload(e.t, key, data)
	info, _ := e.storage.Head(context.Background(), key)
	return track, info.ETag
}

func (e *env) streamKeys(track uuid.UUID) []string {
	var out []string
	for _, k := range e.storage.keys() {
		if strings.HasPrefix(k, hlsPrefix(track)) || k == previewKey(track) {
			out = append(out, k)
		}
	}
	return out
}

func TestFFmpegArgs(t *testing.T) {
	got := ffmpegArgs("/work/source", "/work/out", "/work/out/enc.keyinfo")
	want := []string{
		"-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-i", "/work/source",
		"-map", "0:a:0", "-vn", "-sn", "-dn", "-map_metadata", "-1",
		"-c:a", "aac", "-b:a", "160k", "-ar", "44100", "-ac", "2",
		"-f", "hls", "-hls_time", "6", "-hls_playlist_type", "vod", "-hls_list_size", "0",
		"-hls_segment_type", "mpegts",
		"-hls_key_info_file", "/work/out/enc.keyinfo",
		"-hls_segment_filename", "/work/out/seg_%05d.ts",
		"/work/out/index.m3u8",
		"-map", "0:a:0", "-vn", "-sn", "-dn", "-map_metadata", "-1",
		"-t", "30", "-af", "afade=t=out:st=29:d=1",
		"-c:a", "libmp3lame", "-b:a", "128k", "-ar", "44100", "-ac", "2",
		"-f", "mp3", "/work/out/preview.mp3",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ffmpegArgs:\n got %q\nwant %q", got, want)
	}
	// A source path that looks like an option is still passed as the input.
	if a := ffmpegArgs("-evil", "/o", "/k"); a[5] != "-i" || a[6] != "-evil" {
		t.Errorf("input position changed: %q", a[:8])
	}
	if got := keyInfoFile("/work/out/enc.key"); got != "key\n/work/out/enc.key\n" {
		t.Errorf("keyInfoFile = %q", got)
	}
}

func TestPlaylistDuration(t *testing.T) {
	pl := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXT-X-KEY:METHOD=AES-128,URI=\"key\"\n" +
		"#EXTINF:6.013967,\nseg_00000.ts\n#EXTINF:5.990756,\nseg_00001.ts\n#EXTINF:1.5,title\r\nseg_00002.ts\n#EXT-X-ENDLIST\n"
	d, err := playlistDuration([]byte(pl))
	if err != nil {
		t.Fatal(err)
	}
	if want := 13504723 * time.Microsecond; d.Round(time.Microsecond) != want {
		t.Errorf("duration = %v, want %v", d, want)
	}
	for _, bad := range []string{"", "#EXTM3U\n#EXT-X-ENDLIST\n", "#EXTM3U\n#EXTINF:abc,\nseg.ts\n", "#EXTM3U\n#EXTINF:0,\nseg.ts\n"} {
		if _, err := playlistDuration([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestConvertMakesTrackLive(t *testing.T) {
	tr := &fakeTranscoder{segments: 4}
	e := newEnv(t, withTranscoder(tr))
	track, etag := e.uploaded([]byte("master audio"))
	// Leftovers from an earlier conversion are replaced, not mixed in.
	_ = e.storage.Put(context.Background(), hlsPrefix(track)+"seg_00099.ts", strings.NewReader("old"), 3, "video/mp2t")

	w := &convertWorker{m: e.m}
	if err := w.Work(context.Background(), job(track, etag, 1)); err != nil {
		t.Fatal(err)
	}

	var status, prefix, preview string
	var encKey []byte
	var durationMs int
	var published *time.Time
	e.scan(`SELECT status, hls_prefix, preview_key, enc_key, duration_ms, published_at FROM tracks WHERE id = $1`,
		[]any{track}, &status, &prefix, &preview, &encKey, &durationMs, &published)
	if status != "live" || prefix != "hls/"+track.String()+"/" || preview != "previews/"+track.String()+".mp3" || durationMs != 24000 {
		t.Errorf("track = %s %s %s %d", status, prefix, preview, durationMs)
	}
	if published == nil || !published.Equal(e.clock.Now()) {
		t.Errorf("published_at = %v", published)
	}
	if len(encKey) != 16 || !bytes.Equal(encKey, tr.gotKey) || bytes.Equal(encKey, make([]byte, 16)) {
		t.Errorf("enc_key = %x, transcoder got %x", encKey, tr.gotKey)
	}

	want := []string{
		prefix + "index.m3u8", prefix + "key",
		prefix + "seg_00000.ts", prefix + "seg_00001.ts", prefix + "seg_00002.ts", prefix + "seg_00003.ts",
		preview,
	}
	if got := e.streamKeys(track); !reflect.DeepEqual(got, want) {
		t.Errorf("stored objects:\n got %v\nwant %v", got, want)
	}
	if k, _ := e.storage.get(prefix + "key"); !bytes.Equal(k, encKey) {
		t.Errorf("stored key differs from enc_key")
	}
	if _, ok := e.storage.get(originalKey(track)); !ok {
		t.Error("the master was removed")
	}
	for key, ct := range map[string]string{prefix + "index.m3u8": "application/vnd.apple.mpegurl", prefix + "seg_00000.ts": "video/mp2t", preview: "audio/mpeg"} {
		if info, _ := e.storage.Head(context.Background(), key); info.ContentType != ct {
			t.Errorf("%s content type = %q", key, info.ContentType)
		}
	}

	// A second key is generated for every conversion.
	track2, etag2 := e.uploaded([]byte("another master"))
	if err := w.Work(context.Background(), job(track2, etag2, 1)); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(tr.gotKey, encKey) {
		t.Error("two tracks share a key")
	}

	// Running the job again for a live track does nothing.
	calls := tr.calls
	if err := w.Work(context.Background(), job(track, etag, 1)); err != nil || tr.calls != calls {
		t.Errorf("re-run: err %v, transcoder calls %d -> %d", err, calls, tr.calls)
	}
	// RemoveStreams (for takedowns) deletes the playable files, not the master.
	if err := e.m.RemoveStreams(context.Background(), track); err != nil {
		t.Fatal(err)
	}
	if got := e.streamKeys(track); len(got) != 0 {
		t.Errorf("after RemoveStreams: %v", got)
	}
	if _, ok := e.storage.get(originalKey(track)); !ok {
		t.Error("RemoveStreams removed the master")
	}
}

func TestConvertDoesNothingOnStandbySite(t *testing.T) {
	tr := &fakeTranscoder{segments: 2}
	e := newEnv(t, withTranscoder(tr))
	e.cfg.SiteActive = false
	track, etag := e.uploaded([]byte("master"))

	err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1))
	var snooze *rivertype.JobSnoozeError
	if !errors.As(err, &snooze) {
		t.Fatalf("err = %v, want a snooze", err)
	}
	if tr.calls != 0 || e.trackStatus(track) != "processing" || len(e.streamKeys(track)) != 0 {
		t.Errorf("the standby site did work: calls %d, status %s, objects %v", tr.calls, e.trackStatus(track), e.streamKeys(track))
	}
}

func TestTakenDownTrackNeverGoesLive(t *testing.T) {
	// Taken down before the job runs.
	tr := &fakeTranscoder{segments: 2}
	e := newEnv(t, withTranscoder(tr))
	track, etag := e.uploaded([]byte("master"))
	e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, track)
	w := &convertWorker{m: e.m}
	if err := w.Work(context.Background(), job(track, etag, 1)); err != nil {
		t.Fatal(err)
	}
	if tr.calls != 0 || e.trackStatus(track) != "taken_down" || len(e.streamKeys(track)) != 0 {
		t.Errorf("calls %d, status %s, objects %v", tr.calls, e.trackStatus(track), e.streamKeys(track))
	}

	// Taken down while ffmpeg is running: the output is discarded.
	track2, etag2 := e.uploaded([]byte("master"))
	tr.during = func() { e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, track2) }
	if err := w.Work(context.Background(), job(track2, etag2, 1)); err != nil {
		t.Fatal(err)
	}
	if s := e.trackStatus(track2); s != "taken_down" {
		t.Errorf("status = %s, want taken_down", s)
	}
	if got := e.streamKeys(track2); len(got) != 0 {
		t.Errorf("a taken-down track still has playable files: %v", got)
	}
	var prefix *string
	e.scan(`SELECT hls_prefix FROM tracks WHERE id = $1`, []any{track2}, &prefix)
	if prefix != nil {
		t.Errorf("hls_prefix was set: %v", *prefix)
	}

	// Taken down during the upload of the results (after ffmpeg finished).
	tr.during = nil
	track3, etag3 := e.uploaded([]byte("master"))
	e.storage.onPut = func(string) { e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, track3) }
	if err := w.Work(context.Background(), job(track3, etag3, 1)); err != nil {
		t.Fatal(err)
	}
	e.storage.onPut = nil
	if s := e.trackStatus(track3); s != "taken_down" || len(e.streamKeys(track3)) != 0 {
		t.Errorf("status %s, objects %v", s, e.streamKeys(track3))
	}

	// A job for a deleted track is not an error.
	if err := w.Work(context.Background(), job(uuid.New(), "", 1)); err != nil {
		t.Errorf("deleted track: %v", err)
	}
}

func TestConvertFailures(t *testing.T) {
	t.Run("an unusable file fails at once", func(t *testing.T) {
		tr := &fakeTranscoder{err: fmt.Errorf("%w: not audio", errUnusableSource)}
		e := newEnv(t, withTranscoder(tr))
		track, etag := e.uploaded([]byte("not audio"))
		err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1))
		var cancel *rivertype.JobCancelError
		if !errors.As(err, &cancel) {
			t.Fatalf("err = %v, want the job cancelled", err)
		}
		if s := e.trackStatus(track); s != "failed" {
			t.Errorf("status = %s", s)
		}
		if got := e.streamKeys(track); len(got) != 0 {
			t.Errorf("objects = %v", got)
		}
		var audits int
		e.scan(`SELECT count(*) FROM audit_entries WHERE action = 'track.convert.failed' AND subject_id = $1`, []any{track.String()}, &audits)
		if audits != 1 {
			t.Errorf("audit entries = %d", audits)
		}
	})

	t.Run("a storage error is retried, then fails on the last attempt", func(t *testing.T) {
		tr := &fakeTranscoder{segments: 2}
		e := newEnv(t, withTranscoder(tr))
		track, etag := e.uploaded([]byte("master"))
		e.storage.failPut = errors.New("bucket unavailable")
		w := &convertWorker{m: e.m}

		err := w.Work(context.Background(), job(track, etag, 1))
		var cancel *rivertype.JobCancelError
		if err == nil || errors.As(err, &cancel) {
			t.Fatalf("err = %v, want a plain error so River retries", err)
		}
		if s := e.trackStatus(track); s != "processing" {
			t.Fatalf("status after a retryable error = %s", s)
		}
		if err := w.Work(context.Background(), job(track, etag, convertMaxAttempts)); err == nil {
			t.Fatal("last attempt returned nil")
		}
		if s := e.trackStatus(track); s != "failed" {
			t.Fatalf("status after the last attempt = %s", s)
		}

		// The artist uploads again and the retry succeeds.
		e.storage.failPut = nil
		e.exec(`UPDATE tracks SET status = 'processing' WHERE id = $1`, track)
		if err := w.Work(context.Background(), job(track, etag, 1)); err != nil {
			t.Fatal(err)
		}
		if s := e.trackStatus(track); s != "live" {
			t.Fatalf("status = %s", s)
		}
	})

	t.Run("a missing master fails", func(t *testing.T) {
		tr := &fakeTranscoder{segments: 2}
		e := newEnv(t, withTranscoder(tr))
		track := e.track(e.artist(), "processing")
		if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, "", 1)); err == nil {
			t.Fatal("no error")
		}
		if s := e.trackStatus(track); s != "failed" || tr.calls != 0 {
			t.Errorf("status %s, transcoder calls %d", s, tr.calls)
		}
	})

	t.Run("a master replaced after the confirm is not converted", func(t *testing.T) {
		tr := &fakeTranscoder{segments: 2}
		e := newEnv(t, withTranscoder(tr))
		track, _ := e.uploaded([]byte("master"))
		if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, `"some-other-etag"`, 1)); err == nil {
			t.Fatal("no error")
		}
		if s := e.trackStatus(track); s != "failed" || tr.calls != 0 {
			t.Errorf("status %s, transcoder calls %d", s, tr.calls)
		}
	})

	t.Run("a failure never changes a taken-down track", func(t *testing.T) {
		tr := &fakeTranscoder{err: fmt.Errorf("%w: bad", errUnusableSource)}
		e := newEnv(t, withTranscoder(tr))
		track, etag := e.uploaded([]byte("x"))
		tr.during = func() { e.exec(`UPDATE tracks SET status = 'taken_down' WHERE id = $1`, track) }
		_ = (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1))
		if s := e.trackStatus(track); s != "taken_down" {
			t.Errorf("status = %s", s)
		}
	})
}

func TestWorkerRegisters(t *testing.T) {
	e := newEnv(t)
	workers := river.NewWorkers()
	e.m.Workers(workers)
	if n := len(e.m.Periodic()); n != 2 {
		t.Errorf("%d periodic jobs, want the sweep and the artwork colour backfill", n)
	}
	if (ConvertArgs{}).Kind() != "media_convert" || (PurgeArgs{}).Kind() != "media_purge" || (SweepArgs{}).Kind() != "media_sweep" {
		t.Error("a job kind changed; queued jobs would be orphaned")
	}
}

// --- real ffmpeg -------------------------------------------------------------

const ffmpegImage = "mwader/static-ffmpeg:7.1"

// realFFmpeg returns a path that runs ffmpeg with workDir visible at the same
// path: the local binary when there is one, otherwise a wrapper script around
// a Docker image. The test is skipped when neither is usable.
func realFFmpeg(t *testing.T, workDir string) string {
	t.Helper()
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("neither ffmpeg nor docker is installed")
	}
	if out, err := exec.Command(docker, "image", "inspect", ffmpegImage).CombinedOutput(); err != nil {
		if out, err = exec.Command(docker, "pull", "-q", ffmpegImage).CombinedOutput(); err != nil {
			t.Skipf("docker cannot provide %s: %v: %s", ffmpegImage, err, out)
		}
	}
	script := filepath.Join(workDir, "ffmpeg-in-docker")
	content := fmt.Sprintf("#!/bin/sh\nexec %s run --rm --network none -u %d:%d -v %s:%s %s \"$@\"\n",
		docker, os.Getuid(), os.Getgid(), workDir, workDir, ffmpegImage)
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(script, "-version").CombinedOutput(); err != nil {
		t.Skipf("cannot run ffmpeg through docker: %v: %s", err, out)
	}
	return script
}

func TestConvertWithRealFFmpeg(t *testing.T) {
	if testing.Short() {
		t.Skip("runs ffmpeg")
	}
	// The worker's scratch directory must be one the container can see.
	work, err := os.MkdirTemp("", "radio-media-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	if err := os.Chmod(work, 0o755); err != nil {
		t.Fatal(err)
	}
	ffmpeg := realFFmpeg(t, work)
	t.Setenv("TMPDIR", work)

	// A 40-second two-tone test signal as FLAC, carrying a title tag that
	// must not survive into the stream.
	tone := filepath.Join(work, "tone.flac")
	if out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=40",
		"-metadata", "title=SECRET-TITLE-TAG", "-c:a", "flac", tone).CombinedOutput(); err != nil {
		t.Fatalf("generate tone: %v: %s", err, out)
	}
	master, err := os.ReadFile(tone)
	if err != nil {
		t.Fatal(err)
	}

	e := newEnv(t, withTranscoder(ffmpegTranscoder{Path: ffmpeg}))
	track, etag := e.uploaded(master)
	w := &convertWorker{m: e.m}
	if err := w.Work(context.Background(), job(track, etag, 1)); err != nil {
		t.Fatal(err)
	}

	var status string
	var encKey []byte
	var durationMs int
	e.scan(`SELECT status, enc_key, duration_ms FROM tracks WHERE id = $1`, []any{track}, &status, &encKey, &durationMs)
	if status != "live" {
		t.Fatalf("status = %s", status)
	}
	if durationMs < 39_800 || durationMs > 40_300 {
		t.Errorf("duration_ms = %d, want about 40000", durationMs)
	}

	prefix := hlsPrefix(track)
	playlist, ok := e.storage.get(prefix + "index.m3u8")
	if !ok {
		t.Fatalf("no playlist; objects: %v", e.storage.keys())
	}
	t.Logf("playlist:\n%s", playlist)
	pl := string(playlist)
	if !strings.Contains(pl, `#EXT-X-KEY:METHOD=AES-128,URI="key"`) {
		t.Error("the playlist does not reference the relative key URI")
	}
	if strings.Contains(pl, work) || strings.Contains(pl, "enc.key") {
		t.Error("the playlist leaks a local path")
	}
	if !strings.Contains(pl, "#EXT-X-PLAYLIST-TYPE:VOD") || !strings.Contains(pl, "#EXT-X-ENDLIST") {
		t.Error("not a complete VOD playlist")
	}
	var segs []string
	for _, line := range strings.Split(pl, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			segs = append(segs, line)
		}
	}
	if len(segs) < 6 || len(segs) > 8 {
		t.Errorf("%d segments for 40s at 6s each: %v", len(segs), segs)
	}
	for i, s := range segs {
		if want := fmt.Sprintf("seg_%05d.ts", i); s != want {
			t.Errorf("segment %d is %q, want the relative name %q", i, s, want)
		}
		if _, ok := e.storage.get(prefix + s); !ok {
			t.Errorf("segment %s was not uploaded", s)
		}
	}
	if k, _ := e.storage.get(prefix + "key"); !bytes.Equal(k, encKey) || len(k) != 16 {
		t.Errorf("stored key %x, enc_key %x", k, encKey)
	}
	for _, k := range e.storage.keys() {
		if strings.Contains(k, "enc.key") {
			t.Errorf("a local key file was uploaded: %s", k)
		}
	}

	// Segments are really encrypted: not MPEG-TS as stored, MPEG-TS once
	// decrypted with the track key and the IV the playlist declares. A wrong
	// IV only garbles the first 16 bytes, so those are compared between
	// segments: every segment opens with the same service description packet
	// (apart from its continuity counter in byte 3).
	iv := make([]byte, 16)
	if m := regexp.MustCompile(`#EXT-X-KEY:[^\n]*IV=0x([0-9a-fA-F]{32})`).FindStringSubmatch(pl); m != nil {
		iv, _ = hex.DecodeString(m[1])
	} else {
		t.Error("the playlist declares no IV; players would fall back to the sequence number")
	}
	if strings.Count(pl, "#EXT-X-KEY") != 1 {
		t.Errorf("expected one key line covering every segment")
	}
	block, _ := aes.NewCipher(encKey)
	var first []byte
	for _, s := range segs {
		enc, _ := e.storage.get(prefix + s)
		if len(enc) == 0 || len(enc)%aes.BlockSize != 0 {
			t.Fatalf("%s: %d bytes is not AES-CBC output", s, len(enc))
		}
		if isMPEGTS(enc) {
			t.Fatalf("%s is stored unencrypted", s)
		}
		plain := make([]byte, len(enc))
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, enc)
		if !isMPEGTS(plain) {
			t.Fatalf("%s does not decrypt to MPEG-TS with the track key", s)
		}
		head := append([]byte(nil), plain[:16]...)
		head[3] = 0
		if first == nil {
			first = head
		} else if !bytes.Equal(head, first) {
			t.Errorf("%s: first block % x differs from segment 0's % x: wrong IV", s, head, first)
		}
		if pad := int(plain[len(plain)-1]); pad < 1 || pad > 16 {
			t.Errorf("%s: bad padding byte %d", s, pad)
		}
		if bytes.Contains(plain, []byte("SECRET-TITLE-TAG")) {
			t.Errorf("%s carries the master's metadata", s)
		}
	}
	if !bytes.HasPrefix(first, []byte{0x47, 0x40, 0x11}) {
		t.Errorf("segments do not open with a service description packet: % x", first)
	}

	// The preview is a plain MP3 of about 30 seconds at 128 kbps.
	preview, ok := e.storage.get(previewKey(track))
	if !ok {
		t.Fatal("no preview")
	}
	if bytes.Contains(preview, []byte("SECRET-TITLE-TAG")) {
		t.Error("the preview carries the master's metadata")
	}
	if !bytes.HasPrefix(preview, []byte("ID3")) && !(preview[0] == 0xff && preview[1]&0xe0 == 0xe0) {
		t.Errorf("the preview does not start like an MP3: % x", preview[:4])
	}
	if secs := float64(len(preview)) * 8 / 128_000; secs < 29 || secs > 31.5 {
		t.Errorf("preview is %d bytes, about %.1fs at 128 kbps; want about 30s", len(preview), secs)
	}

	// A file that is not audio fails the track.
	bad, badTag := e.uploaded([]byte("this is not audio at all"))
	err = w.Work(context.Background(), job(bad, badTag, 1))
	var cancel *rivertype.JobCancelError
	if !errors.As(err, &cancel) {
		t.Errorf("not-audio upload: err = %v, want the job cancelled", err)
	}
	if s := e.trackStatus(bad); s != "failed" {
		t.Errorf("not-audio upload: status = %s", s)
	}

	// Nothing is left behind in the scratch directory.
	left, _ := filepath.Glob(filepath.Join(work, "radio-convert-*"))
	if len(left) != 0 {
		t.Errorf("scratch directories left behind: %v", left)
	}
}

func isMPEGTS(b []byte) bool {
	if len(b) < 188*3 {
		return false
	}
	return b[0] == 0x47 && b[188] == 0x47 && b[376] == 0x47
}

func TestConvertRefusesTooLong(t *testing.T) {
	tr := &fakeTranscoder{segments: 11} // 66 seconds
	e := newEnv(t, withTranscoder(tr))
	track, etag := e.uploaded([]byte("master"))
	var artist uuid.UUID
	e.scan(`SELECT artist_id FROM tracks WHERE id = $1`, []any{track}, &artist)
	e.exec(`INSERT INTO artist_limits (artist_id, max_minutes) VALUES ($1, 1)`, artist)
	err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1))
	var cancel *rivertype.JobCancelError
	if !errors.As(err, &cancel) || !strings.Contains(err.Error(), "1-minute limit") {
		t.Fatalf("err = %v, want the job cancelled for length", err)
	}
	if s := e.trackStatus(track); s != "failed" {
		t.Fatalf("status = %s", s)
	}

	// Within the limit it goes live, with its converted size recorded.
	e.exec(`UPDATE artist_limits SET max_minutes = 2 WHERE artist_id = $1`, artist)
	track2, etag2 := e.uploaded([]byte("master"))
	if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track2, etag2, 1)); err != nil {
		t.Fatal(err)
	}
	var stream *int64
	e.scan(`SELECT stream_bytes FROM tracks WHERE id = $1`, []any{track2}, &stream)
	if stream == nil || *stream <= 0 {
		t.Fatalf("stream_bytes = %v", stream)
	}
}
