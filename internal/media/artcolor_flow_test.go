package media

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/danotchuuy/radio/internal/web"
)

var (
	redArt  = func() []byte { return encodePNGOrPanic(solidImage(16, 16, color.RGBA{220, 30, 40, 255})) }()
	blueArt = func() []byte { return encodePNGOrPanic(solidImage(16, 16, color.RGBA{30, 60, 200, 255})) }()
)

const (
	redHex  = "#dc1e28"
	blueHex = "#1e3cc8"
)

func encodePNGOrPanic(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func (e *env) uploadArt(who web.Identity, path string, data []byte) string {
	e.t.Helper()
	code, link := e.do(who, "POST", path, map[string]any{"contentType": "image/png", "sizeBytes": len(data)})
	if code != http.StatusOK {
		e.t.Fatalf("image link: %d %v", code, link)
	}
	key := link["key"].(string)
	e.storage.clientUpload(e.t, key, data)
	return key
}

func (e *env) artworkColumns(table string, id uuid.UUID) (key, color *string) {
	e.t.Helper()
	e.scan(`SELECT artwork_key, artwork_color FROM `+table+` WHERE id = $1`, []any{id}, &key, &color)
	return key, color
}

func TestReleaseArtworkColorStored(t *testing.T) {
	e := newEnv(t)
	artist := e.artist()
	release := e.release(artist)
	base := "/api/artist/releases/" + release.String() + "/artwork"

	key := e.uploadArt(artist, base, redArt)
	code, body := e.do(artist, "POST", base+"/complete", map[string]any{"key": key})
	if code != http.StatusOK || body["artworkColor"] != redHex {
		t.Fatalf("complete: %d %v", code, body)
	}
	if k, c := e.artworkColumns("releases", release); k == nil || *k != key || c == nil || *c != redHex {
		t.Fatalf("stored %v %v", k, c)
	}

	// An image whose colour cannot be worked out is still accepted, without one.
	key2 := e.uploadArt(artist, base, pngBytes)
	code, body = e.do(artist, "POST", base+"/complete", map[string]any{"key": key2})
	if code != http.StatusOK {
		t.Fatalf("undecodable image: %d %v", code, body)
	}
	if _, ok := body["artworkColor"]; ok {
		t.Errorf("artworkColor without a colour: %v", body)
	}
	if k, c := e.artworkColumns("releases", release); k == nil || *k != key2 || c != nil {
		t.Fatalf("stored %v %v; the old colour must not outlive its artwork", k, c)
	}
}

func TestTrackArtworkColor(t *testing.T) {
	e := newEnv(t)
	artist := e.artist()
	track := e.liveTrack(artist, time.Minute)
	release := e.release(artist)
	e.exec(`UPDATE releases SET artwork_key = 'art/release.png', artwork_color = $2 WHERE id = $1`, release, blueHex)
	e.exec(`UPDATE tracks SET release_id = $2 WHERE id = $1`, track, release)
	base := "/api/artist/tracks/" + track.String() + "/artwork"

	key := e.uploadArt(artist, base, redArt)
	code, body := e.do(artist, "POST", base+"/complete", map[string]any{"key": key})
	if code != http.StatusOK || body["artworkColor"] != redHex || body["ownArtwork"] != true {
		t.Fatalf("complete: %d %v", code, body)
	}
	if _, c := e.artworkColumns("tracks", track); c == nil || *c != redHex {
		t.Fatalf("track colour = %v", c)
	}

	// Removing it clears the track's colour and shows the release's again.
	code, body = e.do(artist, "DELETE", base, nil)
	if code != http.StatusOK || body["artworkColor"] != blueHex || body["ownArtwork"] != false {
		t.Fatalf("remove: %d %v", code, body)
	}
	if k, c := e.artworkColumns("tracks", track); k != nil || c != nil {
		t.Fatalf("after removal: %v %v", k, c)
	}
}

func (e *env) artistImageColumns(id uuid.UUID) (key, color *string) {
	e.t.Helper()
	e.scan(`SELECT image_key, image_color FROM artists WHERE id = $1`, []any{id}, &key, &color)
	return key, color
}

func TestArtistImageColor(t *testing.T) {
	e := newEnv(t)
	artist := e.artist()

	key := e.uploadArt(artist, "/api/artist/image", redArt)
	code, body := e.do(artist, "POST", "/api/artist/image/complete", map[string]any{"key": key})
	if code != http.StatusOK || body["imageColor"] != redHex {
		t.Fatalf("complete: %d %v", code, body)
	}
	if k, c := e.artistImageColumns(artist.ArtistID); k == nil || *k != key || c == nil || *c != redHex {
		t.Fatalf("stored %v %v", k, c)
	}

	// A photo whose colour cannot be worked out replaces the old colour with none.
	key2 := e.uploadArt(artist, "/api/artist/image", pngBytes)
	code, body = e.do(artist, "POST", "/api/artist/image/complete", map[string]any{"key": key2})
	if code != http.StatusOK {
		t.Fatalf("undecodable image: %d %v", code, body)
	}
	if _, ok := body["imageColor"]; ok {
		t.Errorf("imageColor without a colour: %v", body)
	}
	if k, c := e.artistImageColumns(artist.ArtistID); k == nil || *k != key2 || c != nil {
		t.Fatalf("stored %v %v; the old colour must not outlive its photo", k, c)
	}
}

func (e *env) backfill() int {
	e.t.Helper()
	n, err := e.m.backfillArtworkColors(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// countingStorage counts reads, to see which objects the backfill tries.
type countingStorage struct {
	*memStorage
	gets    map[string]int
	failGet error
}

func (s *countingStorage) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	s.gets[key]++
	if s.failGet != nil {
		return nil, ObjectInfo{}, s.failGet
	}
	return s.memStorage.Get(ctx, key)
}

func TestArtworkColorBackfill(t *testing.T) {
	e := newEnv(t)
	cs := &countingStorage{memStorage: e.storage, gets: map[string]int{}}
	e.m.storage = cs
	artist := e.artist()

	put := func(key string, data []byte) {
		e.storage.objects[key] = memObject{data: data, info: ObjectInfo{Size: int64(len(data)), ContentType: "image/png"}}
	}
	good, broken, missing := e.release(artist), e.release(artist), e.release(artist)
	put("art/good.png", redArt)
	put("art/broken.png", pngBytes)
	e.exec(`UPDATE releases SET artwork_key = 'art/good.png' WHERE id = $1`, good)
	e.exec(`UPDATE releases SET artwork_key = 'art/broken.png' WHERE id = $1`, broken)
	e.exec(`UPDATE releases SET artwork_key = 'art/missing.png' WHERE id = $1`, missing)
	track := e.liveTrack(artist, time.Minute)
	put("art/track.png", blueArt)
	e.exec(`UPDATE tracks SET artwork_key = 'art/track.png' WHERE id = $1`, track)
	put("art/artist.png", redArt)
	e.exec(`UPDATE artists SET image_key = 'art/artist.png' WHERE id = $1`, artist.ArtistID)
	// Already coloured: left alone.
	done := e.release(artist)
	e.exec(`UPDATE releases SET artwork_key = 'art/done.png', artwork_color = '#123456' WHERE id = $1`, done)

	// The passive site does nothing.
	e.cfg.SiteActive = false
	if err := (&artworkColorsWorker{m: e.m}).Work(context.Background(), &river.Job[ArtworkColorsArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 1}}); err != nil {
		t.Fatal(err)
	}
	if len(cs.gets) != 0 {
		t.Fatalf("the passive site read %v", cs.gets)
	}
	e.cfg.SiteActive = true

	// A storage outage ends the run and remembers nothing.
	cs.failGet = errors.New("outage")
	if _, err := e.m.backfillArtworkColors(context.Background()); err == nil {
		t.Fatal("an outage was not reported")
	}
	cs.failGet = nil
	if len(e.m.artColorFailures.list()) != 0 {
		t.Fatal("an outage marked artwork as broken")
	}
	clear(cs.gets)

	if err := (&artworkColorsWorker{m: e.m}).Work(context.Background(), &river.Job[ArtworkColorsArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, c := e.artworkColumns("releases", good); c == nil || *c != redHex {
		t.Errorf("good release colour = %v", c)
	}
	if _, c := e.artworkColumns("tracks", track); c == nil || *c != blueHex {
		t.Errorf("track colour = %v", c)
	}
	if _, c := e.artistImageColumns(artist.ArtistID); c == nil || *c != redHex {
		t.Errorf("artist photo colour = %v", c)
	}
	for _, id := range []uuid.UUID{broken, missing} {
		if _, c := e.artworkColumns("releases", id); c != nil {
			t.Errorf("broken artwork got colour %v", *c)
		}
	}
	if _, c := e.artworkColumns("releases", done); *c != "#123456" {
		t.Errorf("an existing colour changed to %v", *c)
	}
	if cs.gets["art/done.png"] != 0 {
		t.Error("coloured artwork was read again")
	}

	// Broken objects are not tried again in this process; new artwork is.
	clear(cs.gets)
	if n := e.backfill(); n != 0 {
		t.Errorf("second run stored %d colours", n)
	}
	if len(cs.gets) != 0 {
		t.Errorf("second run read %v", cs.gets)
	}
	put("art/fixed.png", blueArt)
	e.exec(`UPDATE releases SET artwork_key = 'art/fixed.png' WHERE id = $1`, broken)
	if n := e.backfill(); n != 1 {
		t.Errorf("replaced artwork: stored %d colours", n)
	}
	if _, c := e.artworkColumns("releases", broken); c == nil || *c != blueHex {
		t.Errorf("replaced artwork colour = %v", c)
	}
}

func TestArtworkColorsKind(t *testing.T) {
	if (ArtworkColorsArgs{}).Kind() != "media_artwork_colors" {
		t.Error("the job kind changed; queued jobs would be orphaned")
	}
}
