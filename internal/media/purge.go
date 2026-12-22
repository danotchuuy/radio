package media

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/media/store"
)

// A track that is taken down or withdrawn must stop being playable at the
// edge, which checks tokens but not the database: its playlist, key, segments
// and preview are deleted from the bucket. The private master under
// originals/ stays, because a takedown can be reversed.
//
// Two paths lead here. The package that takes a track down or withdraws it
// can call EnqueuePurgeTx in its own transaction, which removes the files
// within moments. Independently, a periodic sweep finds every such track that
// still has stream files, so nothing is left playable if nobody calls.
//
// tracks.hls_prefix doubles as the marker "stream files exist": the purge
// sets it (and preview_key, enc_key) to NULL once the files are gone.
//
// Restoring a taken-down track: once purged, the track has no stream files,
// so setting status back to 'live' alone does not make it playable (play
// answers 404 while hls_prefix is NULL). The restoring code should call
// EnqueueReconvertTx in the same transaction; if it does not, the sweep
// notices a 'live' track without stream files and converts it again from the
// master within sweepInterval.

const (
	sweepInterval = 10 * time.Minute
	sweepBatch    = 200
	// A track still 'processing' this long after its last conversion job
	// finished (or with no job left at all) has lost its job. Longer than a
	// job's retry backoff could leave it without an active job.
	stuckAfter = 30 * time.Minute
)

// River's own table is not part of the sqlc schema (it is created by River's
// migrations, not ours), so these two statements are written here.
//
// A conversion job is active unless it reached a final state. A track is
// stranded when it is 'processing', has a master, is not withdrawn, has no
// active conversion job, and its most recent job (if any survives River's
// cleanup) finished before the cutoff.
const (
	activeConvertJobSQL = `
SELECT EXISTS (
  SELECT 1 FROM river_job j
  WHERE j.kind = 'media_convert' AND j.args->>'trackId' = $1::uuid::text
    AND j.state NOT IN ('completed', 'cancelled', 'discarded'))`

	stuckTracksSQL = `
SELECT t.id FROM tracks t
WHERE t.status = 'processing' AND t.deleted_at IS NULL AND t.original_key IS NOT NULL
  AND NOT EXISTS (
    SELECT 1 FROM river_job j
    WHERE j.kind = 'media_convert' AND j.args->>'trackId' = t.id::text
      AND (j.state NOT IN ('completed', 'cancelled', 'discarded') OR j.finalized_at > $1))
ORDER BY t.id LIMIT $2`
)

// PurgeArgs removes one track's stream files if the track is taken down,
// withdrawn or gone.
type PurgeArgs struct {
	TrackID uuid.UUID `json:"trackId"`
}

func (PurgeArgs) Kind() string { return "media_purge" }

// SweepArgs is the periodic job: purge what should not be playable, and
// reconvert what was restored.
type SweepArgs struct{}

func (SweepArgs) Kind() string { return "media_sweep" }

func (SweepArgs) InsertOpts() river.InsertOpts {
	// A missed sweep is made up by the next one.
	return river.InsertOpts{MaxAttempts: 1}
}

// EnqueuePurgeTx queues the removal of a track's stream files. Call it in the
// transaction that takes the track down or withdraws it; the job runs after
// that transaction commits and does nothing if the track is playable then.
func (m *Module) EnqueuePurgeTx(ctx context.Context, tx pgx.Tx, trackID uuid.UUID) error {
	if m.d.River == nil {
		return errors.New("media: job queue is not ready")
	}
	_, err := m.d.River.InsertTx(ctx, tx, PurgeArgs{TrackID: trackID}, nil)
	return err
}

// EnqueueReconvertTx sends a restored track back through conversion: when the
// track is 'live' or 'failed', not withdrawn, has a master and no stream
// files, it becomes 'processing' and a conversion job is queued. Call it in
// the transaction that restores the track, after setting its status. It
// reports whether a conversion was queued; false means the track still has
// its stream files (nothing to do) or cannot be converted.
func (m *Module) EnqueueReconvertTx(ctx context.Context, tx pgx.Tx, trackID uuid.UUID) (bool, error) {
	if m.d.River == nil {
		return false, errors.New("media: job queue is not ready")
	}
	rows, err := store.New(tx).MarkTrackForReconversion(ctx, trackID)
	if err != nil || rows == 0 {
		return false, err
	}
	if _, err := m.d.River.InsertTx(ctx, tx, ConvertArgs{TrackID: trackID}, nil); err != nil {
		return false, err
	}
	return true, nil
}

// RemoveStreams deletes a track's playlist, key, segments and preview from the
// bucket, leaving the private master.
func (m *Module) RemoveStreams(ctx context.Context, trackID uuid.UUID) error {
	if err := m.storage.DeletePrefix(ctx, hlsPrefix(trackID)); err != nil {
		return err
	}
	return m.storage.Delete(ctx, previewKey(trackID))
}

// purgeTrack removes the stream files of a track that is taken down or
// withdrawn, and reports whether it did. The row stays locked while the files
// are deleted, so a restore that arrives meanwhile waits and then sees a track
// without streams (and reconverts it), never a 'live' track whose files are
// half gone.
func (m *Module) purgeTrack(ctx context.Context, trackID uuid.UUID) (bool, error) {
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)

	track, err := q.LockTrackForPurge(ctx, trackID)
	if errors.Is(err, pgx.ErrNoRows) {
		// The row was deleted outright: nothing refers to any of its files,
		// the master included.
		if err := m.RemoveStreams(ctx, trackID); err != nil {
			return false, err
		}
		return true, m.storage.Delete(ctx, originalKey(trackID))
	}
	if err != nil {
		return false, err
	}
	if !track.Unplayable {
		return false, nil // restored before the job ran
	}
	if err := m.RemoveStreams(ctx, trackID); err != nil {
		return false, err
	}
	if err := q.ClearTrackStreams(ctx, trackID); err != nil {
		return false, err
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		Actor: "system", Action: "track.streams.removed", SubjectType: "track", SubjectID: trackID.String(),
	}); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

type purgeWorker struct {
	river.WorkerDefaults[PurgeArgs]
	m *Module
}

func (w *purgeWorker) Work(ctx context.Context, job *river.Job[PurgeArgs]) error {
	if !w.m.d.Cfg.SiteActive {
		return river.JobSnooze(inactiveSnooze)
	}
	_, err := w.m.purgeTrack(ctx, job.Args.TrackID)
	return err
}

type sweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	m *Module
}

func (w *sweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	m := w.m
	if !m.d.Cfg.SiteActive {
		return nil // the active site sweeps
	}
	q := store.New(m.d.Pool)
	var firstErr error
	note := func(err error, what string, id uuid.UUID) {
		if err == nil {
			return
		}
		m.d.Log.Error("media: sweep: "+what, "track", id, "err", err)
		if firstErr == nil {
			firstErr = err
		}
	}

	purge, err := q.ListTracksToPurge(ctx, sweepBatch)
	if err != nil {
		return err
	}
	for _, id := range purge {
		_, err := m.purgeTrack(ctx, id)
		note(err, "purge", id)
	}

	restored, err := q.ListTracksToReconvert(ctx, sweepBatch)
	if err != nil {
		return err
	}
	for _, id := range restored {
		note(m.reconvert(ctx, id), "reconvert", id)
	}

	stuck, err := m.stuckTracks(ctx)
	if err != nil {
		return err
	}
	for _, id := range stuck {
		note(m.requeueStuck(ctx, id), "requeue conversion", id)
	}

	if _, err := q.CloseAbandonedSessions(ctx, m.now().UTC().Add(-abandonedAfter)); err != nil {
		note(err, "close abandoned sessions", uuid.Nil)
	}
	note(m.measureOriginals(ctx), "measure originals", uuid.Nil)
	return firstErr
}

func (m *Module) stuckTracks(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := m.d.Pool.Query(ctx, stuckTracksSQL, m.now().UTC().Add(-stuckAfter), sweepBatch)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// requeueStuck gives a stranded track a new conversion job. The track row is
// locked and the absence of an active job checked again inside the
// transaction, so two sweeps (or a sweep and an upload confirm) cannot both
// queue one.
func (m *Module) requeueStuck(ctx context.Context, trackID uuid.UUID) error {
	if m.d.River == nil {
		return errors.New("media: job queue is not ready")
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := store.New(tx).LockProcessingTrack(ctx, trackID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // no longer processing
		}
		return err
	}
	var active bool
	if err := tx.QueryRow(ctx, activeConvertJobSQL, trackID).Scan(&active); err != nil {
		return err
	}
	if active {
		return nil
	}
	if _, err := m.d.River.InsertTx(ctx, tx, ConvertArgs{TrackID: trackID}, nil); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		Actor: "system", Action: "track.convert.requeued", SubjectType: "track", SubjectID: trackID.String(),
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (m *Module) reconvert(ctx context.Context, trackID uuid.UUID) error {
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := m.EnqueueReconvertTx(ctx, tx, trackID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
