package media

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/media/store"
	"github.com/danotchuuy/radio/internal/web"
)

// DuplicateRejecter takes down a held upload and counts a strike, in the
// given transaction. The moderation package implements it.
type DuplicateRejecter interface {
	RejectDuplicate(ctx context.Context, tx pgx.Tx, trackID, adminID uuid.UUID) error
}

// SetDuplicateRejecter lets admins reject held uploads. Call before serving.
func (m *Module) SetDuplicateRejecter(r DuplicateRejecter) { m.rejecter = r }

type matchTrackJSON struct {
	ID         uuid.UUID `json:"id"`
	Title      string    `json:"title"`
	Status     string    `json:"status"`
	PreviewURL *string   `json:"previewUrl"`
	ArtistID   uuid.UUID `json:"artistId"`
	ArtistSlug string    `json:"artistSlug"`
	ArtistName string    `json:"artistName"`
}

type uploadMatchJSON struct {
	ID        uuid.UUID      `json:"id"`
	Track     matchTrackJSON `json:"track"`   // the held upload
	Matched   matchTrackJSON `json:"matched"` // what it sounds like
	Score     float32        `json:"score"`   // 0.6–1; 1 is identical
	Reason    string         `json:"reason"`  // "other_artist" or "taken_down"
	CreatedAt time.Time      `json:"createdAt"`
}

func (m *Module) previewURL(key *string) *string {
	if key == nil || *key == "" {
		return nil
	}
	s := m.mediaURL(*key)
	return &s
}

// GET /api/admin/duplicates: held uploads, oldest first.
func (m *Module) handleListDuplicates(w http.ResponseWriter, r *http.Request) error {
	rows, err := store.New(m.d.Pool).ListOpenMatches(r.Context())
	if err != nil {
		return err
	}
	out := make([]uploadMatchJSON, 0, len(rows))
	for _, x := range rows {
		out = append(out, uploadMatchJSON{
			ID: x.ID, Score: x.Score, Reason: x.Reason, CreatedAt: x.CreatedAt.UTC(),
			Track: matchTrackJSON{ID: x.TrackID, Title: x.TrackTitle, Status: "held", PreviewURL: m.previewURL(x.TrackPreview),
				ArtistID: x.ArtistID, ArtistSlug: x.ArtistSlug, ArtistName: x.ArtistName},
			Matched: matchTrackJSON{ID: x.MatchedTrackID, Title: x.MatchedTitle, Status: x.MatchedStatus, PreviewURL: m.previewURL(x.MatchedPreview),
				ArtistID: x.MatchedArtistID, ArtistSlug: x.MatchedArtistSlug, ArtistName: x.MatchedArtistName},
		})
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// POST /api/admin/duplicates/{id}/resolve {action: "release"|"reject", note}
//
// release publishes the held upload. reject takes it down and counts a strike
// against its artist, like an upheld copyright notice.
func (m *Module) handleResolveDuplicate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	admin := web.IdentityFrom(ctx)
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var in struct {
		Action string `json:"action"`
		Note   string `json:"note"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	in.Note = strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(in.Note) > 500 {
		return errInvalid("Keep the note to 500 characters.")
	}
	if in.Action != "release" && in.Action != "reject" {
		return errInvalid("action must be release or reject.")
	}
	if in.Action == "reject" && m.rejecter == nil {
		return errors.New("media: no duplicate rejecter is set")
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	match, err := q.LockMatch(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if match.ResolvedAt != nil || match.TrackStatus != "held" {
		return errConflict("This upload has already been decided.")
	}
	resolution := "released"
	if in.Action == "release" {
		if _, err := q.ReleaseHeldTrack(ctx, match.TrackID); err != nil {
			return err
		}
		// Now live: sync any lyrics found in its tags.
		if err := m.queueTagAutosync(ctx, tx, match.TrackID); err != nil {
			return err
		}
	} else {
		resolution = "rejected"
		if err := m.rejecter.RejectDuplicate(ctx, tx, match.TrackID, admin.UserID); err != nil {
			return err
		}
		if err := m.EnqueuePurgeTx(ctx, tx, match.TrackID); err != nil {
			return err
		}
	}
	if err := q.ResolveMatches(ctx, store.ResolveMatchesParams{Resolution: &resolution, ResolvedBy: &admin.UserID, Note: in.Note, TrackID: match.TrackID}); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: admin.UserID, Actor: "admin", Action: "track.duplicate." + resolution,
		SubjectType: "track", SubjectID: match.TrackID.String(),
		Details: map[string]any{"matchId": id, "note": in.Note},
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// HeldUploads counts uploads waiting for an admin, for the review page.
func (m *Module) HeldUploads(ctx context.Context) (int64, error) {
	return store.New(m.d.Pool).CountHeldUploads(ctx)
}
