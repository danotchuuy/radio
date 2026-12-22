package media

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/web"
)

// fixtureFingerprinter reads the uploaded file's bytes as the name of a
// fingerprint fixture ("a_wav", "a_mp3", "b_wav"...).
type fixtureFingerprinter struct{ t *testing.T }

func (f fixtureFingerprinter) Fingerprint(_ context.Context, path string) ([]uint32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return loadFingerprint(f.t, string(b)), nil
}

type fakeRejecter struct{ rejected []uuid.UUID }

func (f *fakeRejecter) RejectDuplicate(ctx context.Context, tx pgx.Tx, trackID, _ uuid.UUID) error {
	f.rejected = append(f.rejected, trackID)
	_, err := tx.Exec(ctx, `UPDATE tracks SET status = 'taken_down' WHERE id = $1`, trackID)
	return err
}

func withFingerprints(t *testing.T) envOpt {
	return func(_ *config.Config, o *Options) { o.Fingerprinter = fixtureFingerprinter{t} }
}

// uploadedBy is uploaded for a given artist.
func (e *env) uploadedBy(artist web.Identity, fixture string) (uuid.UUID, string) {
	e.t.Helper()
	data := []byte(fixture)
	track := e.track(artist, "processing")
	key := originalKey(track)
	e.exec(`UPDATE tracks SET original_key = $2 WHERE id = $1`, track, key)
	e.storage.presigns[key] = PutSpec{ContentType: "audio/flac", Size: int64(len(data)), Metadata: map[string]string{metaOwner: artist.ArtistID.String()}}
	e.storage.clientUpload(e.t, key, data)
	info, _ := e.storage.Head(context.Background(), key)
	return track, info.ETag
}

func (e *env) convertFixture(artist web.Identity, fixture string) uuid.UUID {
	e.t.Helper()
	track, etag := e.uploadedBy(artist, fixture)
	if err := (&convertWorker{m: e.m}).Work(context.Background(), job(track, etag, 1)); err != nil {
		e.t.Fatalf("convert %s: %v", fixture, err)
	}
	return track
}

func TestDuplicateCheck(t *testing.T) {
	e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 10}), withFingerprints(t))
	rej := &fakeRejecter{}
	e.m.SetDuplicateRejecter(rej)
	alice, bob := e.artist(), e.artist()
	admin := web.Identity{UserID: e.user(), IsAdmin: true}

	original := e.convertFixture(alice, "a_wav")
	if s := e.trackStatus(original); s != "live" {
		t.Fatalf("first upload: %s", s)
	}
	// Alice's own re-encode passes: a remaster or another version.
	if s := e.trackStatus(e.convertFixture(alice, "a_mp3")); s != "live" {
		t.Fatalf("own version: %s", s)
	}
	// Unrelated music from Bob passes.
	if s := e.trackStatus(e.convertFixture(bob, "b_wav")); s != "live" {
		t.Fatalf("unrelated: %s", s)
	}
	// Bob uploading Alice's song, cut and quieter, is held.
	copied := e.convertFixture(bob, "a_trim_wav")
	if s := e.trackStatus(copied); s != "held" {
		t.Fatalf("copy: %s", s)
	}
	if code, _ := e.do(bob, "POST", "/api/play/"+copied.String(), nil); code != http.StatusNotFound {
		t.Fatalf("a held track played: %d", code)
	}

	// The admin sees it with what it matched.
	code, body := e.do(admin, "GET", "/api/admin/duplicates", nil)
	items := body["items"].([]any)
	if code != 200 || len(items) != 1 {
		t.Fatalf("list: %d %v", code, body)
	}
	m := items[0].(map[string]any)
	if m["reason"] != "other_artist" || m["track"].(map[string]any)["id"] != copied.String() || m["matched"].(map[string]any)["artistId"] == bob.ArtistID.String() || m["score"].(float64) < 0.9 {
		t.Fatalf("match: %v", m)
	}
	if code, _ := e.do(bob, "GET", "/api/admin/duplicates", nil); code != http.StatusForbidden {
		t.Fatalf("artist listed duplicates: %d", code)
	}
	matchID := m["id"].(string)
	if code, _ := e.do(admin, "POST", "/api/admin/duplicates/"+matchID+"/resolve", map[string]any{"action": "maybe"}); code != 422 {
		t.Fatalf("bad action: %d", code)
	}
	if code, b := e.do(admin, "POST", "/api/admin/duplicates/"+matchID+"/resolve", map[string]any{"action": "reject", "note": "copy of Alice's track"}); code != 204 {
		t.Fatalf("reject: %d %v", code, b)
	}
	if s := e.trackStatus(copied); s != "taken_down" || len(rej.rejected) != 1 {
		t.Fatalf("after reject: %s %v", s, rej.rejected)
	}
	if code, _ := e.do(admin, "POST", "/api/admin/duplicates/"+matchID+"/resolve", map[string]any{"action": "release"}); code != 409 {
		t.Fatalf("decided twice: %d", code)
	}

	// Uploading a taken-down track again is held, even by its own artist.
	again := e.convertFixture(bob, "a_trim_wav")
	if s := e.trackStatus(again); s != "held" {
		t.Fatalf("re-upload of a taken-down track: %s", s)
	}
	_, body = e.do(admin, "GET", "/api/admin/duplicates", nil)
	m = body["items"].([]any)[0].(map[string]any)
	if m["reason"] != "taken_down" && m["reason"] != "other_artist" {
		t.Fatalf("reason %v", m["reason"])
	}
	// Releasing publishes it.
	if code, b := e.do(admin, "POST", "/api/admin/duplicates/"+m["id"].(string)+"/resolve", map[string]any{"action": "release"}); code != 204 {
		t.Fatalf("release: %d %v", code, b)
	}
	if s := e.trackStatus(again); s != "live" {
		t.Fatalf("after release: %s", s)
	}
}

func TestDuplicateCheckSkippedWithoutFingerprints(t *testing.T) {
	e := newEnv(t, withTranscoder(&fakeTranscoder{segments: 10}))
	a := e.artist()
	if s := e.trackStatus(e.convertFixture(a, "a_wav")); s != "live" {
		t.Fatalf("no fingerprinter: %s", s)
	}
	var n int
	e.scan(`SELECT count(*) FROM track_fingerprints`, nil, &n)
	if n != 0 {
		t.Fatalf("fingerprints stored: %d", n)
	}
}
