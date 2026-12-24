package media

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/media/store"
)

// ConvertArgs is the River job that turns an uploaded master into the
// streaming files. It is enqueued by upload/complete in the same transaction
// that sets the track to 'processing'.
type ConvertArgs struct {
	TrackID uuid.UUID `json:"trackId"`
	// ETag of the master when the artist confirmed the upload. A master
	// replaced after that (the upload link stays valid for a few minutes) is
	// not converted.
	ETag string `json:"etag,omitempty"`
}

func (ConvertArgs) Kind() string { return "media_convert" }

func (ConvertArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: convertMaxAttempts}
}

const (
	convertMaxAttempts = 4
	convertTimeout     = 45 * time.Minute
	// How long a job waits before looking again while this site is the standby.
	inactiveSnooze = 5 * time.Minute
)

// Bucket layout.
func originalKey(trackID uuid.UUID) string { return "originals/" + trackID.String() + "/source" }
func hlsPrefix(trackID uuid.UUID) string   { return "hls/" + trackID.String() + "/" }
func previewKey(trackID uuid.UUID) string  { return "previews/" + trackID.String() + ".mp3" }

type convertWorker struct {
	river.WorkerDefaults[ConvertArgs]
	m *Module
}

func (w *convertWorker) Timeout(*river.Job[ConvertArgs]) time.Duration { return convertTimeout }

func (w *convertWorker) Work(ctx context.Context, job *river.Job[ConvertArgs]) error {
	m := w.m
	// Only the active site converts uploads; the standby leaves the job queued.
	if !m.d.Cfg.SiteActive {
		return river.JobSnooze(inactiveSnooze)
	}
	trackID := job.Args.TrackID
	q := store.New(m.d.Pool)

	track, err := q.GetTrackForConversion(ctx, trackID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the track was deleted
	}
	if err != nil {
		return err
	}
	if track.Status != "processing" || track.DeletedAt != nil {
		return nil // taken down, withdrawn, already converted, or failed and awaiting a new upload
	}

	err = m.convert(ctx, trackID, job.Args.ETag)
	if err == nil {
		return nil
	}
	lastAttempt := job.JobRow == nil || job.Attempt >= job.MaxAttempts
	if !errors.Is(err, errUnusableSource) && !lastAttempt {
		return err // storage or deployment trouble: let River retry
	}
	m.d.Log.Error("media: conversion failed", "track", trackID, "err", err)
	if ferr := m.failTrack(ctx, trackID, err); ferr != nil {
		return ferr
	}
	if errors.Is(err, errUnusableSource) {
		return river.JobCancel(err)
	}
	return err
}

// convert does the work for a track that is in 'processing'.
func (m *Module) convert(ctx context.Context, trackID uuid.UUID, wantETag string) error {
	dir, err := os.MkdirTemp("", "radio-convert-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	src := filepath.Join(dir, "source")
	if err := m.download(ctx, originalKey(trackID), src, wantETag); err != nil {
		return err
	}
	// Lyrics in the file's tags wait for the artist to confirm them.
	tagLines := m.readTagLyrics(ctx, trackID, src)

	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	outDir := filepath.Join(dir, "out")
	if err := os.Mkdir(outDir, 0o700); err != nil {
		return err
	}
	duration, err := m.transcoder.Transcode(ctx, src, outDir, key)
	if err != nil {
		return err
	}
	if duration < time.Second {
		return fmt.Errorf("%w: the audio is shorter than one second", errUnusableSource)
	}
	q := store.New(m.d.Pool)
	artistID, err := q.GetTrackArtistID(ctx, trackID)
	if err != nil {
		return err
	}
	limits, _, err := m.limitsFor(ctx, q, artistID)
	if err != nil {
		return err
	}
	if duration > time.Duration(limits.MaxMinutes)*time.Minute {
		return fmt.Errorf("%w: the track is longer than the %d-minute limit", errUnusableSource, limits.MaxMinutes)
	}
	streamBytes, err := dirSize(outDir)
	if err != nil {
		return err
	}

	// Replace whatever an earlier attempt or an earlier upload left behind.
	prefix := hlsPrefix(trackID)
	if err := m.storage.DeletePrefix(ctx, prefix); err != nil {
		return err
	}
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return err
	}
	var segments int
	for _, e := range entries {
		name := e.Name()
		var contentType string
		switch {
		case name == playlistName:
			contentType = "application/vnd.apple.mpegurl"
		case strings.HasPrefix(name, "seg_") && strings.HasSuffix(name, ".ts"):
			contentType = "video/mp2t"
			segments++
		default:
			continue // the preview goes elsewhere; key files are never uploaded from disk
		}
		if err := m.putFile(ctx, prefix+name, filepath.Join(outDir, name), contentType); err != nil {
			return err
		}
	}
	if segments == 0 {
		return fmt.Errorf("%w: no segments were written", errUnusableSource)
	}
	if err := m.storage.Put(ctx, prefix+keyName, strings.NewReader(string(key)), int64(len(key)), "application/octet-stream"); err != nil {
		return err
	}
	if err := m.putFile(ctx, previewKey(trackID), filepath.Join(outDir, previewName), "audio/mpeg"); err != nil {
		return err
	}

	fp := m.fingerprint(ctx, trackID, src)
	match, err := m.findMatch(ctx, trackID, artistID, fp)
	if err != nil {
		return err
	}

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	pk := previewKey(trackID)
	var rows int64
	if match == nil {
		rows, err = store.New(tx).MarkTrackLive(ctx, store.MarkTrackLiveParams{
			ID:         trackID,
			HlsPrefix:  &prefix,
			PreviewKey: &pk,
			EncKey:     key,
			DurationMs: int32(duration / time.Millisecond),
			Now:        m.now(),
		})
	} else {
		rows, err = store.New(tx).MarkTrackHeld(ctx, store.MarkTrackHeldParams{
			ID:         trackID,
			HlsPrefix:  &prefix,
			PreviewKey: &pk,
			EncKey:     key,
			DurationMs: int32(duration / time.Millisecond),
		})
	}
	if err != nil {
		return err
	}
	if rows == 0 {
		// The track left 'processing' or was withdrawn while it was converting
		// (most likely a takedown). It must not be playable: remove what was
		// just uploaded.
		_ = tx.Rollback(ctx)
		m.d.Log.Warn("media: track left processing during conversion; discarding output", "track", trackID)
		if err := m.storage.DeletePrefix(ctx, prefix); err != nil {
			return err
		}
		return m.storage.Delete(ctx, pk)
	}
	if err := store.New(tx).SetStreamBytes(ctx, store.SetStreamBytesParams{ID: trackID, StreamBytes: &streamBytes}); err != nil {
		return err
	}
	if fp != nil {
		if err := store.New(tx).UpsertFingerprint(ctx, store.UpsertFingerprintParams{TrackID: trackID, ArtistID: artistID, Fp: toInt32s(fp), Keys: fingerprintKeys(fp)}); err != nil {
			return err
		}
	}
	if _, err := m.storeTagLyrics(ctx, store.New(tx), trackID, tagLines); err != nil {
		return err
	}
	if match != nil {
		if err := store.New(tx).InsertUploadMatch(ctx, store.InsertUploadMatchParams{TrackID: trackID, MatchedTrackID: match.TrackID, Score: float32(match.Score), Reason: match.Reason}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			Actor: "system", Action: "track.held", SubjectType: "track", SubjectID: trackID.String(),
			Details: map[string]any{"matchedTrackId": match.TrackID, "score": match.Score, "reason": match.Reason},
		}); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		Actor: "system", Action: "track.live", SubjectType: "track", SubjectID: trackID.String(),
		Details: map[string]any{"durationMs": duration.Milliseconds(), "segments": segments},
	}); err != nil {
		return err
	}
	// A held upload is synced when an admin releases it.
	if err := m.queueTagAutosync(ctx, tx, trackID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (m *Module) failTrack(ctx context.Context, trackID uuid.UUID, cause error) error {
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := store.New(tx).MarkTrackFailed(ctx, trackID)
	if err != nil {
		return err
	}
	if rows > 0 {
		if err := audit.Write(ctx, tx, audit.Entry{
			Actor: "system", Action: "track.convert.failed", SubjectType: "track", SubjectID: trackID.String(),
			Details: map[string]any{"error": cause.Error()},
		}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (m *Module) download(ctx context.Context, key, dst, wantETag string) error {
	body, info, err := m.storage.Get(ctx, key)
	if errors.Is(err, ErrObjectNotFound) {
		return fmt.Errorf("%w: the uploaded file is missing", errUnusableSource)
	}
	if err != nil {
		return err
	}
	defer body.Close()
	if wantETag != "" && info.ETag != "" && info.ETag != wantETag {
		return fmt.Errorf("%w: the file changed after the upload was confirmed", errUnusableSource)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	// The limit is enforced when the link is signed and again on confirm;
	// this stops a runaway download whatever the bucket says.
	n, err := io.Copy(f, io.LimitReader(body, maxAudioBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n > maxAudioBytes {
		return fmt.Errorf("%w: the uploaded file is too large", errUnusableSource)
	}
	return nil
}

// dirSize adds up the files conversion wrote: the stream and the preview.
func dirSize(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var n int64
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return 0, err
		}
		if info.Mode().IsRegular() {
			n += info.Size()
		}
	}
	return n, nil
}

func (m *Module) putFile(ctx context.Context, key, path, contentType string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	return m.storage.Put(ctx, key, f, st.Size(), contentType)
}
