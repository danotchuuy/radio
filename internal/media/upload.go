package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/media/store"
	"github.com/danotchuuy/radio/internal/web"
)

const (
	maxAudioBytes = 2000 << 20 // the largest UPLOAD_MAX_MB allows; each artist's limit is lower
	maxImageBytes = 10 << 20   // 10 MB artwork or artist image
	uploadLinkTTL = 15 * time.Minute

	metaOwner  = "owner"  // artist id, signed into the upload link
	metaTarget = "target" // what the image is for: "release:<id>" or "artist"
)

// Accepted master formats: wav, flac, mp3, aac, ogg.
var audioTypes = map[string]bool{
	"audio/wav": true, "audio/x-wav": true, "audio/wave": true,
	"audio/flac": true, "audio/x-flac": true,
	"audio/mpeg": true, "audio/mp3": true,
	"audio/aac": true, "audio/x-aac": true,
	"audio/ogg": true,
}

// Accepted image formats and the extension each is stored under.
var imageTypes = map[string]string{
	"image/jpeg": "jpg",
	"image/png":  "png",
	"image/webp": "webp",
}

var artKeyRE = regexp.MustCompile(`^art/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.(jpg|png|webp)$`)

type uploadRequest struct {
	ContentType string `json:"contentType"`
	SizeBytes   int64  `json:"sizeBytes"`
}

type uploadLink struct {
	UploadURL string            `json:"uploadUrl"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expiresAt"`
	// Key is set for image uploads: the client passes it back to .../complete.
	Key string `json:"key,omitempty"`
}

// mediaType lower-cases a content type and drops its parameters.
func mediaType(s string) string {
	if mt, _, err := mime.ParseMediaType(s); err == nil {
		return mt
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func readUploadRequest(w http.ResponseWriter, r *http.Request, allowed func(string) bool, maxBytes int64, what string) (uploadRequest, error) {
	var req uploadRequest
	if err := web.DecodeJSON(w, r, &req); err != nil {
		return req, err
	}
	req.ContentType = mediaType(req.ContentType)
	if !allowed(req.ContentType) {
		return req, errInvalid("That file type is not accepted for " + what + ".")
	}
	if req.SizeBytes <= 0 {
		return req, errInvalid("sizeBytes must be the size of the file.")
	}
	if req.SizeBytes > maxBytes {
		return req, errInvalid("That file is too large.")
	}
	return req, nil
}

func (m *Module) link(ctx context.Context, key string, spec PutSpec) (uploadLink, error) {
	url, headers, err := m.storage.PresignPut(ctx, key, spec, uploadLinkTTL)
	if err != nil {
		return uploadLink{}, err
	}
	return uploadLink{
		UploadURL: url, Method: http.MethodPut, Headers: headers,
		ExpiresAt: m.now().Add(uploadLinkTTL).UTC().Truncate(time.Second),
	}, nil
}

// uploadableStatus: a master may be uploaded for a new track or to retry a
// failed conversion. Never for a live, processing or taken-down track.
func uploadableStatus(s string) bool { return s == "pending_upload" || s == "failed" }

// POST /api/artist/tracks/{id}/upload
func (m *Module) handleTrackUpload(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	trackID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	req, err := readUploadRequest(w, r, func(t string) bool { return audioTypes[t] }, maxAudioBytes, "audio")
	if err != nil {
		return err
	}
	q := store.New(m.d.Pool)
	track, err := q.GetTrackStatusForArtist(r.Context(), store.GetTrackStatusForArtistParams{ID: trackID, ArtistID: id.ArtistID})
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !uploadableStatus(track.Status) {
		return errConflict("This track already has audio.")
	}
	limits, _, err := m.limitsFor(r.Context(), q, id.ArtistID)
	if err != nil {
		return err
	}
	if req.SizeBytes > limits.MaxFileBytes {
		return errTooLarge(limits)
	}
	if err := m.checkStorage(r.Context(), q, id.ArtistID, &trackID, req.SizeBytes, limits); err != nil {
		return err
	}
	link, err := m.link(r.Context(), originalKey(trackID), PutSpec{
		ContentType: req.ContentType,
		Size:        req.SizeBytes,
		Metadata:    map[string]string{metaOwner: id.ArtistID.String()},
	})
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, link)
	return nil
}

// POST /api/artist/tracks/{id}/upload/complete
func (m *Module) handleTrackUploadComplete(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	trackID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)

	track, err := q.LockTrackForArtist(ctx, store.LockTrackForArtistParams{ID: trackID, ArtistID: id.ArtistID})
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	switch {
	case track.Status == "processing":
		// A repeated confirm: the job is already queued.
		_ = tx.Rollback(ctx)
		return m.writeTrack(ctx, w, trackID)
	case !uploadableStatus(track.Status):
		return errConflict("This track already has audio.")
	}

	key := originalKey(trackID)
	info, err := m.storage.Head(ctx, key)
	if errors.Is(err, ErrObjectNotFound) {
		return errConflict("The upload has not arrived yet.")
	}
	if err != nil {
		return err
	}
	// The link's signature already fixed type, size and owner; check again
	// rather than trust that nothing else can write to the bucket.
	if info.Size <= 0 || info.Size > maxAudioBytes || !audioTypes[mediaType(info.ContentType)] ||
		info.Metadata[metaOwner] != id.ArtistID.String() {
		return errInvalid("The uploaded file is not an accepted audio file.")
	}
	// Again, in case an admin lowered a limit or another upload used the
	// space since the link was issued.
	limits, _, err := m.limitsFor(ctx, q, id.ArtistID)
	if err != nil {
		return err
	}
	if info.Size > limits.MaxFileBytes {
		return errTooLarge(limits)
	}
	if err := m.checkStorage(ctx, q, id.ArtistID, &trackID, info.Size, limits); err != nil {
		return err
	}
	size := info.Size
	if err := q.SetOriginalBytes(ctx, store.SetOriginalBytesParams{ID: trackID, OriginalBytes: &size}); err != nil {
		return err
	}

	if err := q.MarkTrackProcessing(ctx, store.MarkTrackProcessingParams{ID: trackID, OriginalKey: &key}); err != nil {
		return err
	}
	if m.d.River == nil {
		return errors.New("media: job queue is not ready")
	}
	if _, err := m.d.River.InsertTx(ctx, tx, ConvertArgs{TrackID: trackID, ETag: info.ETag}, nil); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: id.UserID, Actor: "user", Action: "track.upload.complete",
		SubjectType: "track", SubjectID: trackID.String(),
		Details: map[string]any{"sizeBytes": info.Size, "contentType": info.ContentType},
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return m.writeTrack(ctx, w, trackID)
}

// trackJSON is the Track type of docs/api.md.
type trackJSON struct {
	ID         uuid.UUID       `json:"id"`
	Artist     artistCardJSON  `json:"artist"`
	ReleaseID  *uuid.UUID      `json:"releaseId"`
	Title      string          `json:"title"`
	Position   int32           `json:"position"`
	DurationMs int32           `json:"durationMs"`
	Credits    json.RawMessage `json:"credits"`
	Status     string          `json:"status"`
	PreviewURL *string         `json:"previewUrl"`
	ArtworkURL *string         `json:"artworkUrl"`
	// Mirrors ArtworkURL: the colour of whichever artwork that is.
	ArtworkColor *string `json:"artworkColor,omitempty"`
	OwnArtwork   bool    `json:"ownArtwork"`
	HasLyrics    bool    `json:"hasLyrics"`
}

type artistCardJSON struct {
	ID       uuid.UUID `json:"id"`
	Slug     string    `json:"slug"`
	Name     string    `json:"name"`
	ImageURL *string   `json:"imageUrl"`
}

func (m *Module) writeTrack(ctx context.Context, w http.ResponseWriter, trackID uuid.UUID) error {
	t, err := store.New(m.d.Pool).GetTrackView(ctx, trackID)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, m.trackView(t))
	return nil
}

// trackView is the Track of a GetTrackView row.
func (m *Module) trackView(t store.GetTrackViewRow) trackJSON {
	credits := json.RawMessage(t.Credits)
	if len(credits) == 0 {
		credits = json.RawMessage("[]")
	}
	artwork, color := t.ReleaseArtworkKey, t.ReleaseArtworkColor
	if t.TrackArtworkKey != nil {
		artwork, color = t.TrackArtworkKey, t.TrackArtworkColor
	}
	return trackJSON{
		ID: t.ID,
		Artist: artistCardJSON{
			ID: t.ArtistID, Slug: t.ArtistSlug, Name: t.ArtistName, ImageURL: m.mediaURLPtr(t.ArtistImageKey),
		},
		ReleaseID: t.ReleaseID, Title: t.Title, Position: t.Position, DurationMs: t.DurationMs,
		Credits: credits, Status: t.Status,
		PreviewURL: m.mediaURLPtr(t.PreviewKey), ArtworkURL: m.mediaURLPtr(artwork),
		ArtworkColor: artworkColorOrNil(artwork, color),
		OwnArtwork:   t.TrackArtworkKey != nil,
		HasLyrics:    t.HasLyrics,
	}
}

// --- Images: release artwork and the artist's picture -----------------------

func (m *Module) imageLink(w http.ResponseWriter, r *http.Request, artistID uuid.UUID, target string) error {
	req, err := readUploadRequest(w, r, func(t string) bool { return imageTypes[t] != "" }, maxImageBytes, "images")
	if err != nil {
		return err
	}
	key := "art/" + uuid.NewString() + "." + imageTypes[req.ContentType]
	link, err := m.link(r.Context(), key, PutSpec{
		ContentType: req.ContentType,
		Size:        req.SizeBytes,
		Metadata:    map[string]string{metaOwner: artistID.String(), metaTarget: target},
	})
	if err != nil {
		return err
	}
	link.Key = key
	web.WriteJSON(w, http.StatusOK, link)
	return nil
}

type imageCompleteRequest struct {
	Key string `json:"key"`
}

// confirmImage checks that key is an image this artist uploaded for target.
// The owner and target were signed into the upload link as object metadata,
// so one artist cannot adopt (and later cause the deletion of) another's
// image, and the bytes are sniffed so the public art/ prefix only ever holds
// real images of the declared type.
//
// With withColor it also works out the image's colour (see artworkColor)
// from the same read; the colour is nil when that fails, which never fails
// the upload.
func (m *Module) confirmImage(w http.ResponseWriter, r *http.Request, artistID uuid.UUID, target string, withColor bool) (string, *string, error) {
	var req imageCompleteRequest
	if err := web.DecodeJSON(w, r, &req); err != nil {
		return "", nil, err
	}
	if !artKeyRE.MatchString(req.Key) {
		return "", nil, errInvalid("key is not an image upload.")
	}
	ctx := r.Context()
	body, info, err := m.storage.Get(ctx, req.Key)
	if errors.Is(err, ErrObjectNotFound) {
		return "", nil, errConflict("The upload has not arrived yet.")
	}
	if err != nil {
		return "", nil, err
	}
	defer body.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(body, head)

	if info.Metadata[metaOwner] != artistID.String() || info.Metadata[metaTarget] != target {
		return "", nil, web.ErrNotFound
	}
	declared := mediaType(info.ContentType)
	ext := imageTypes[declared]
	if info.Size <= 0 || info.Size > maxImageBytes || ext == "" ||
		!strings.HasSuffix(req.Key, "."+ext) || http.DetectContentType(head[:n]) != declared {
		_ = m.storage.Delete(ctx, req.Key)
		return "", nil, errInvalid("The uploaded file is not an accepted image.")
	}
	var color *string
	if withColor {
		color = m.colorOf(req.Key, io.MultiReader(bytes.NewReader(head[:n]), body))
	}
	return req.Key, color, nil
}

// colorOf works out an artwork's colour, logging and returning nil when it
// cannot.
func (m *Module) colorOf(key string, r io.Reader) *string {
	c, err := artworkColor(r)
	if err != nil {
		m.d.Log.Warn("media: could not work out the artwork's colour", "key", key, "err", err)
		return nil
	}
	return &c
}

// replaceOld deletes the image a new one replaced. Best effort: a leftover
// object costs storage, not correctness.
func (m *Module) replaceOld(ctx context.Context, old *string, newKey string) {
	if old == nil || *old == newKey || !artKeyRE.MatchString(*old) {
		return
	}
	if err := m.storage.Delete(ctx, *old); err != nil {
		m.d.Log.Warn("media: could not delete replaced image", "key", *old, "err", err)
	}
}

// POST /api/artist/releases/{id}/artwork
func (m *Module) handleArtworkUpload(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	releaseID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	owned, err := store.New(m.d.Pool).ReleaseOwnedByArtist(r.Context(), store.ReleaseOwnedByArtistParams{ID: releaseID, ArtistID: id.ArtistID})
	if err != nil {
		return err
	}
	if !owned {
		return web.ErrNotFound
	}
	return m.imageLink(w, r, id.ArtistID, "release:"+releaseID.String())
}

// POST /api/artist/releases/{id}/artwork/complete
func (m *Module) handleArtworkComplete(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	releaseID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	key, color, err := m.confirmImage(w, r, id.ArtistID, "release:"+releaseID.String(), true)
	if err != nil {
		return err
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	rel, err := q.LockReleaseForArtist(ctx, store.LockReleaseForArtistParams{ID: releaseID, ArtistID: id.ArtistID})
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := q.SetReleaseArtwork(ctx, store.SetReleaseArtworkParams{ID: releaseID, ArtworkKey: &key, ArtworkColor: color}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	m.replaceOld(ctx, rel.ArtworkKey, key)
	resp := map[string]string{"artworkUrl": m.mediaURL(key)}
	if color != nil {
		resp["artworkColor"] = *color
	}
	web.WriteJSON(w, http.StatusOK, resp)
	return nil
}

// POST /api/artist/tracks/{id}/artwork
func (m *Module) handleTrackArtworkUpload(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	trackID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	owned, err := store.New(m.d.Pool).TrackOwnedByArtist(r.Context(), store.TrackOwnedByArtistParams{ID: trackID, ArtistID: id.ArtistID})
	if err != nil {
		return err
	}
	if !owned {
		return web.ErrNotFound
	}
	return m.imageLink(w, r, id.ArtistID, "track:"+trackID.String())
}

// POST /api/artist/tracks/{id}/artwork/complete -> Track
func (m *Module) handleTrackArtworkComplete(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	trackID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	key, color, err := m.confirmImage(w, r, id.ArtistID, "track:"+trackID.String(), true)
	if err != nil {
		return err
	}
	return m.setTrackArtwork(ctx, w, id.ArtistID, trackID, &key, color)
}

// DELETE /api/artist/tracks/{id}/artwork -> Track (showing its release's artwork again)
func (m *Module) handleTrackArtworkDelete(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	trackID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	return m.setTrackArtwork(r.Context(), w, id.ArtistID, trackID, nil, nil)
}

// setTrackArtwork sets (or with a nil key removes) a track's own artwork and
// its colour.
func (m *Module) setTrackArtwork(ctx context.Context, w http.ResponseWriter, artistID, trackID uuid.UUID, key, color *string) error {
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	t, err := q.LockTrackArtwork(ctx, store.LockTrackArtworkParams{ID: trackID, ArtistID: artistID})
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := q.SetTrackArtwork(ctx, store.SetTrackArtworkParams{ID: trackID, ArtworkKey: key, ArtworkColor: color}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	newKey := ""
	if key != nil {
		newKey = *key
	}
	m.replaceOld(ctx, t.ArtworkKey, newKey)
	return m.writeTrack(ctx, w, trackID)
}

// POST /api/artist/image
func (m *Module) handleArtistImageUpload(w http.ResponseWriter, r *http.Request) error {
	return m.imageLink(w, r, web.IdentityFrom(r.Context()).ArtistID, "artist")
}

// POST /api/artist/image/complete
func (m *Module) handleArtistImageComplete(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	key, color, err := m.confirmImage(w, r, id.ArtistID, "artist", true)
	if err != nil {
		return err
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	artist, err := q.LockArtist(ctx, id.ArtistID)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := q.SetArtistImage(ctx, store.SetArtistImageParams{ID: id.ArtistID, ImageKey: &key, ImageColor: color}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	m.replaceOld(ctx, artist.ImageKey, key)
	resp := map[string]string{"imageUrl": m.mediaURL(key)}
	if color != nil {
		resp["imageColor"] = *color
	}
	web.WriteJSON(w, http.StatusOK, resp)
	return nil
}

// artworkColorOrNil is the colour to show next to an artwork URL: none when
// there is no artwork.
func artworkColorOrNil(key, color *string) *string {
	if key == nil || *key == "" {
		return nil
	}
	return color
}
