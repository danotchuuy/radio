package media

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/danotchuuy/radio/internal/web"
)

var (
	// The smallest things http.DetectContentType recognises as each type.
	pngBytes  = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	jpegBytes = append([]byte("\xff\xd8\xff\xe0"), bytes.Repeat([]byte{0}, 64)...)
)

func (e *env) convertJobs(track uuid.UUID) []ConvertArgs {
	e.t.Helper()
	rows, err := e.pool.Query(e.t.Context(), `SELECT args FROM river_job WHERE kind = 'media_convert' ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []ConvertArgs
	for rows.Next() {
		var raw []byte
		var a ConvertArgs
		if err := rows.Scan(&raw); err != nil {
			e.t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			e.t.Fatal(err)
		}
		if a.TrackID == track {
			out = append(out, a)
		}
	}
	return out
}

func TestTrackUploadFlow(t *testing.T) {
	e := newEnv(t)
	artist := e.artist()
	track := e.track(artist, "pending_upload")
	audio := bytes.Repeat([]byte("a"), 2048)
	base := "/api/artist/tracks/" + track.String()

	code, link := e.do(artist, "POST", base+"/upload", map[string]any{"contentType": "audio/flac", "sizeBytes": len(audio)})
	if code != http.StatusOK {
		t.Fatalf("upload link: %d %v", code, link)
	}
	if link["method"] != "PUT" || !strings.Contains(link["uploadUrl"].(string), "originals/"+track.String()+"/source") {
		t.Errorf("link = %v", link)
	}
	if h := link["headers"].(map[string]any); h["Content-Type"] != "audio/flac" {
		t.Errorf("headers = %v", h)
	}
	if want := e.clock.Now().Add(uploadLinkTTL).Format("2006-01-02T15:04:05Z07:00"); link["expiresAt"] != want {
		t.Errorf("expiresAt = %v, want %v", link["expiresAt"], want)
	}
	// The link is signed for exactly this type, size and owner.
	spec := e.storage.presigns[originalKey(track)]
	if spec.ContentType != "audio/flac" || spec.Size != int64(len(audio)) || spec.Metadata[metaOwner] != artist.ArtistID.String() {
		t.Errorf("signed spec = %+v", spec)
	}

	// Confirming before the file has arrived changes nothing.
	if code, body := e.do(artist, "POST", base+"/upload/complete", nil); code != http.StatusConflict {
		t.Fatalf("complete without an object: %d %v", code, body)
	}
	if s := e.trackStatus(track); s != "pending_upload" {
		t.Fatalf("status = %s", s)
	}
	if jobs := e.convertJobs(track); len(jobs) != 0 {
		t.Fatalf("job enqueued without an upload: %v", jobs)
	}

	e.storage.clientUpload(t, originalKey(track), audio)
	code, body := e.do(artist, "POST", base+"/upload/complete", nil)
	if code != http.StatusOK {
		t.Fatalf("complete: %d %v", code, body)
	}
	if body["status"] != "processing" || body["id"] != track.String() || body["title"] != "Test Track" {
		t.Errorf("Track = %v", body)
	}
	if a := body["artist"].(map[string]any); a["id"] != artist.ArtistID.String() || a["name"] != "Test Artist" {
		t.Errorf("Track.artist = %v", a)
	}
	for _, k := range []string{"releaseId", "position", "durationMs", "credits", "previewUrl", "artworkUrl"} {
		if _, ok := body[k]; !ok {
			t.Errorf("Track is missing %s", k)
		}
	}
	if s := e.trackStatus(track); s != "processing" {
		t.Fatalf("status = %s", s)
	}
	var key string
	e.scan(`SELECT original_key FROM tracks WHERE id = $1`, []any{track}, &key)
	if key != originalKey(track) {
		t.Errorf("original_key = %q", key)
	}
	jobs := e.convertJobs(track)
	if len(jobs) != 1 || jobs[0].ETag == "" {
		t.Fatalf("conversion jobs = %+v, want exactly one carrying the ETag", jobs)
	}

	// Confirming again is harmless and does not enqueue a second job.
	if code, body := e.do(artist, "POST", base+"/upload/complete", nil); code != http.StatusOK || body["status"] != "processing" {
		t.Fatalf("second complete: %d %v", code, body)
	}
	if jobs := e.convertJobs(track); len(jobs) != 1 {
		t.Fatalf("%d jobs after a repeated confirm", len(jobs))
	}
	// No new link while it converts.
	if code, _ := e.do(artist, "POST", base+"/upload", map[string]any{"contentType": "audio/flac", "sizeBytes": 10}); code != http.StatusConflict {
		t.Errorf("upload link while processing: %d", code)
	}

	var audits int
	e.scan(`SELECT count(*) FROM audit_entries WHERE action = 'track.upload.complete' AND subject_id = $1`, []any{track.String()}, &audits)
	if audits != 1 {
		t.Errorf("audit entries = %d", audits)
	}
}

func TestTrackUploadRules(t *testing.T) {
	e := newEnv(t)
	artist, other := e.artist(), e.artist()
	track := e.track(artist, "pending_upload")
	path := "/api/artist/tracks/" + track.String() + "/upload"
	ok := map[string]any{"contentType": "audio/wav", "sizeBytes": 1000}

	if code, _ := e.do(web.Identity{}, "POST", path, ok); code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", code)
	}
	if code, _ := e.do(e.member(), "POST", path, ok); code != http.StatusForbidden {
		t.Errorf("not an artist: %d", code)
	}
	if code, _ := e.do(other, "POST", path, ok); code != http.StatusNotFound {
		t.Errorf("another artist's track: %d", code)
	}
	if code, _ := e.do(other, "POST", path+"/complete", nil); code != http.StatusNotFound {
		t.Errorf("another artist's complete: %d", code)
	}

	for name, body := range map[string]map[string]any{
		"video":     {"contentType": "video/mp4", "sizeBytes": 1000},
		"image":     {"contentType": "image/png", "sizeBytes": 1000},
		"no type":   {"sizeBytes": 1000},
		"zero size": {"contentType": "audio/wav", "sizeBytes": 0},
		"too large": {"contentType": "audio/wav", "sizeBytes": maxAudioBytes + 1},
		"negative":  {"contentType": "audio/wav", "sizeBytes": -5},
	} {
		if code, b := e.do(artist, "POST", path, body); code != http.StatusUnprocessableEntity || errCode(b) != "invalid" {
			t.Errorf("%s: %d %v", name, code, b)
		}
	}
	for _, ct := range []string{"audio/wav", "audio/flac", "audio/mpeg", "audio/aac", "audio/ogg", "Audio/FLAC; charset=binary"} {
		if code, b := e.do(artist, "POST", path, map[string]any{"contentType": ct, "sizeBytes": maxAudioBytes}); code != http.StatusOK {
			t.Errorf("%s: %d %v", ct, code, b)
		}
	}

	for status, want := range map[string]int{
		"pending_upload": http.StatusOK, "failed": http.StatusOK,
		"processing": http.StatusConflict, "live": http.StatusConflict, "taken_down": http.StatusConflict,
	} {
		id := e.track(artist, status)
		if code, _ := e.do(artist, "POST", "/api/artist/tracks/"+id.String()+"/upload", ok); code != want {
			t.Errorf("upload link for a %s track: %d, want %d", status, code, want)
		}
	}

	// A file sitting at the right key does not let a live or taken-down
	// track be re-converted.
	for _, status := range []string{"live", "taken_down"} {
		id := e.track(artist, status)
		e.storage.presigns[originalKey(id)] = PutSpec{ContentType: "audio/wav", Size: 4, Metadata: map[string]string{metaOwner: artist.ArtistID.String()}}
		e.storage.clientUpload(t, originalKey(id), []byte("RIFF"))
		if code, _ := e.do(artist, "POST", "/api/artist/tracks/"+id.String()+"/upload/complete", nil); code != http.StatusConflict {
			t.Errorf("complete for a %s track: %d", status, code)
		}
		if s := e.trackStatus(id); s != status {
			t.Errorf("%s track became %s", status, s)
		}
		if n := len(e.convertJobs(id)); n != 0 {
			t.Errorf("%d jobs for a %s track", n, status)
		}
	}

	// An object that did not come through this artist's link is refused.
	failed := e.track(artist, "failed")
	e.storage.presigns[originalKey(failed)] = PutSpec{ContentType: "audio/wav", Size: 4, Metadata: map[string]string{metaOwner: other.ArtistID.String()}}
	e.storage.clientUpload(t, originalKey(failed), []byte("RIFF"))
	if code, _ := e.do(artist, "POST", "/api/artist/tracks/"+failed.String()+"/upload/complete", nil); code != http.StatusUnprocessableEntity {
		t.Errorf("object with another owner: %d", code)
	}
	if s := e.trackStatus(failed); s != "failed" {
		t.Errorf("status = %s", s)
	}
}

func TestReleaseArtworkFlow(t *testing.T) {
	e := newEnv(t)
	artist, other := e.artist(), e.artist()
	release := e.release(artist)
	base := "/api/artist/releases/" + release.String() + "/artwork"

	upload := func(who web.Identity, path string, ct string, data []byte) string {
		t.Helper()
		code, link := e.do(who, "POST", path, map[string]any{"contentType": ct, "sizeBytes": len(data)})
		if code != http.StatusOK {
			t.Fatalf("image link: %d %v", code, link)
		}
		key := link["key"].(string)
		if !artKeyRE.MatchString(key) || !strings.Contains(link["uploadUrl"].(string), key) {
			t.Fatalf("link = %v", link)
		}
		e.storage.clientUpload(t, key, data)
		return key
	}
	artwork := func() *string {
		var k *string
		e.scan(`SELECT artwork_key FROM releases WHERE id = $1`, []any{release}, &k)
		return k
	}

	if code, _ := e.do(other, "POST", base, map[string]any{"contentType": "image/png", "sizeBytes": 10}); code != http.StatusNotFound {
		t.Errorf("another artist's release: %d", code)
	}
	for name, body := range map[string]map[string]any{
		"gif":       {"contentType": "image/gif", "sizeBytes": 10},
		"audio":     {"contentType": "audio/mpeg", "sizeBytes": 10},
		"too large": {"contentType": "image/png", "sizeBytes": maxImageBytes + 1},
	} {
		if code, _ := e.do(artist, "POST", base, body); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, code)
		}
	}

	first := upload(artist, base, "image/png", pngBytes)
	if !strings.HasSuffix(first, ".png") {
		t.Errorf("key = %s", first)
	}
	if artwork() != nil {
		t.Fatal("artwork was set before the artist confirmed")
	}
	code, body := e.do(artist, "POST", base+"/complete", map[string]any{"key": first})
	if code != http.StatusOK || body["artworkUrl"] != testMediaURL+"/"+first {
		t.Fatalf("complete: %d %v", code, body)
	}
	if k := artwork(); k == nil || *k != first {
		t.Fatalf("artwork_key = %v", k)
	}

	// Replacing the artwork removes the old object.
	second := upload(artist, base, "image/jpeg", jpegBytes)
	if code, _ := e.do(artist, "POST", base+"/complete", map[string]any{"key": second}); code != http.StatusOK {
		t.Fatal(code)
	}
	if _, ok := e.storage.get(first); ok {
		t.Error("the replaced artwork is still stored")
	}
	if k := artwork(); *k != second {
		t.Fatalf("artwork_key = %v", *k)
	}

	// Another artist cannot adopt this artwork for their own release...
	otherRelease := e.release(other)
	if code, _ := e.do(other, "POST", "/api/artist/releases/"+otherRelease.String()+"/artwork/complete", map[string]any{"key": second}); code != http.StatusNotFound {
		t.Errorf("adopting another artist's image: %d", code)
	}
	// ...nor can the owner move an image signed for one release to another,
	// or use it as the artist image.
	release2 := e.release(artist)
	if code, _ := e.do(artist, "POST", "/api/artist/releases/"+release2.String()+"/artwork/complete", map[string]any{"key": second}); code != http.StatusNotFound {
		t.Errorf("image signed for another release: %d", code)
	}
	if code, _ := e.do(artist, "POST", "/api/artist/image/complete", map[string]any{"key": second}); code != http.StatusNotFound {
		t.Errorf("release artwork as artist image: %d", code)
	}
	if _, ok := e.storage.get(second); !ok {
		t.Error("a refused confirm deleted someone's artwork")
	}

	// Keys outside art/ are never accepted, whatever they hold.
	for _, key := range []string{"", "originals/" + uuid.NewString() + "/source", "art/../hls/x.png", "hls/" + uuid.NewString() + "/key"} {
		if code, _ := e.do(artist, "POST", base+"/complete", map[string]any{"key": key}); code != http.StatusUnprocessableEntity {
			t.Errorf("key %q: %d", key, code)
		}
	}
	// Not uploaded yet.
	if code, _ := e.do(artist, "POST", base+"/complete", map[string]any{"key": "art/" + uuid.NewString() + ".png"}); code != http.StatusConflict {
		t.Errorf("missing object: %d", code)
	}

	// Something that is not the image it claims to be is refused and removed.
	fake := upload(artist, base, "image/png", []byte("<html><script>alert(1)</script></html>"))
	if code, _ := e.do(artist, "POST", base+"/complete", map[string]any{"key": fake}); code != http.StatusUnprocessableEntity {
		t.Errorf("html as png: %d", code)
	}
	if _, ok := e.storage.get(fake); ok {
		t.Error("the fake image is still stored")
	}
	if k := artwork(); *k != second {
		t.Fatalf("artwork_key changed to %v", *k)
	}
}

func TestArtistImageFlow(t *testing.T) {
	e := newEnv(t)
	artist := e.artist()

	code, link := e.do(artist, "POST", "/api/artist/image", map[string]any{"contentType": "image/jpeg", "sizeBytes": len(jpegBytes)})
	if code != http.StatusOK {
		t.Fatalf("link: %d %v", code, link)
	}
	key := link["key"].(string)
	e.storage.clientUpload(t, key, jpegBytes)
	code, body := e.do(artist, "POST", "/api/artist/image/complete", map[string]any{"key": key})
	if code != http.StatusOK || body["imageUrl"] != testMediaURL+"/"+key {
		t.Fatalf("complete: %d %v", code, body)
	}
	var stored *string
	e.scan(`SELECT image_key FROM artists WHERE id = $1`, []any{artist.ArtistID}, &stored)
	if stored == nil || *stored != key {
		t.Fatalf("image_key = %v", stored)
	}
	if code, _ := e.do(e.member(), "POST", "/api/artist/image", map[string]any{"contentType": "image/jpeg", "sizeBytes": 10}); code != http.StatusForbidden {
		t.Errorf("not an artist: %d", code)
	}
}

func TestStorageUnconfigured(t *testing.T) {
	e := newEnv(t)
	e.m.storage = unconfiguredStorage{}
	artist := e.artist()
	track := e.track(artist, "pending_upload")
	code, body := e.do(artist, "POST", "/api/artist/tracks/"+track.String()+"/upload", map[string]any{"contentType": "audio/wav", "sizeBytes": 10})
	if code != http.StatusServiceUnavailable {
		t.Errorf("unconfigured storage: %d %v", code, body)
	}
}

func TestR2PresignSignsTypeLengthAndOwner(t *testing.T) {
	s := NewR2Storage("https://account.r2.example.test", "test-access-key", "test-secret-key", "bucket")
	url, headers, err := s.PresignPut(t.Context(), "originals/abc/source",
		PutSpec{ContentType: "audio/flac", Size: 1234, Metadata: map[string]string{"owner": "artist-1"}}, uploadLinkTTL)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"https://account.r2.example.test/bucket/originals/abc/source?",
		"X-Amz-Expires=900",
		"X-Amz-SignedHeaders=content-length%3Bcontent-type%3Bhost%3Bx-amz-meta-owner",
	} {
		if !strings.Contains(url, want) {
			t.Errorf("presigned URL lacks %q:\n%s", want, url)
		}
	}
	if strings.Contains(strings.ToLower(url), "checksum") {
		t.Errorf("presigned URL carries a checksum parameter R2 would reject:\n%s", url)
	}
	if headers["Content-Type"] != "audio/flac" || headers["X-Amz-Meta-Owner"] != "artist-1" || len(headers) != 2 {
		t.Errorf("headers = %v", headers)
	}
}

func TestTrackArtworkFlow(t *testing.T) {
	e := newEnv(t)
	artist, other := e.artist(), e.artist()
	track := e.liveTrack(artist, time.Minute)
	release := e.release(artist)
	e.exec(`UPDATE releases SET artwork_key = 'art/release.png' WHERE id = $1`, release)
	e.exec(`UPDATE tracks SET release_id = $2 WHERE id = $1`, track, release)
	base := "/api/artist/tracks/" + track.String() + "/artwork"

	if code, _ := e.do(other, "POST", base, map[string]any{"contentType": "image/png", "sizeBytes": len(pngBytes)}); code != http.StatusNotFound {
		t.Errorf("another artist's track: %d", code)
	}
	code, link := e.do(artist, "POST", base, map[string]any{"contentType": "image/png", "sizeBytes": len(pngBytes)})
	if code != http.StatusOK {
		t.Fatalf("link: %d %v", code, link)
	}
	key := link["key"].(string)
	e.storage.clientUpload(t, key, pngBytes)

	// A key uploaded for this track cannot be used by another artist, or for a release.
	if code, _ := e.do(other, "POST", base+"/complete", map[string]any{"key": key}); code != http.StatusNotFound {
		t.Errorf("another artist completing: %d", code)
	}
	if code, _ := e.do(artist, "POST", "/api/artist/releases/"+release.String()+"/artwork/complete", map[string]any{"key": key}); code != http.StatusNotFound {
		t.Errorf("track upload used for a release: %d", code)
	}

	code, body := e.do(artist, "POST", base+"/complete", map[string]any{"key": key})
	if code != http.StatusOK || body["artworkUrl"] != testMediaURL+"/"+key || body["ownArtwork"] != true {
		t.Fatalf("complete: %d %v", code, body)
	}

	// Removing it falls back to the release's artwork and deletes the object.
	code, body = e.do(artist, "DELETE", base, nil)
	if code != http.StatusOK || body["artworkUrl"] != testMediaURL+"/art/release.png" || body["ownArtwork"] != false {
		t.Fatalf("remove: %d %v", code, body)
	}
	if _, ok := e.storage.get(key); ok {
		t.Error("the removed artwork is still stored")
	}
	if code, _ := e.do(other, "DELETE", base, nil); code != http.StatusNotFound {
		t.Errorf("another artist removing: %d", code)
	}
}
