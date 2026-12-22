package moderation

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/moderation/store"
)

// RejectDuplicate takes down an upload that an admin found to copy another
// track, and counts a strike against its artist like an upheld notice,
// suspending them at StrikeThreshold. It runs in the caller's transaction
// (the media package's, which owns the duplicate check).
func (m *Module) RejectDuplicate(ctx context.Context, tx pgx.Tx, trackID, adminID uuid.UUID) error {
	q := m.q.WithTx(tx)
	track, err := q.LockTrack(ctx, trackID)
	if err != nil {
		return err
	}
	if track.Status == trackTakenDown {
		return nil
	}
	if err := q.SetTrackStatus(ctx, store.SetTrackStatusParams{ID: track.ID, Status: trackTakenDown}); err != nil {
		return err
	}
	before, err := q.LockArtist(ctx, track.ArtistID)
	if err != nil {
		return err
	}
	after, err := q.AddStrike(ctx, store.AddStrikeParams{ID: track.ArtistID, Threshold: StrikeThreshold})
	if err != nil {
		return err
	}
	// The strike is recorded on its own, so admins can see an artist's count.
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: adminID, Actor: "admin", Action: "artist.strike",
		SubjectType: "artist", SubjectID: track.ArtistID.String(),
		Details: map[string]any{"reason": "duplicate", "strikes": after.Strikes, "track": trackID},
	}); err != nil {
		return err
	}
	if before.SuspendedAt == nil && after.SuspendedAt != nil {
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: adminID, Actor: "admin", Action: "artist.suspend",
			SubjectType: "artist", SubjectID: track.ArtistID.String(),
			Details: map[string]any{"reason": "repeat_infringer", "strikes": after.Strikes, "duplicateOf": trackID},
		})
	}
	return nil
}
