package media

import (
	"context"
	"errors"
	"fmt"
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

// Upload limits keep one artist from filling the bucket: the size of one file,
// the length of one track, new tracks per day (checked by the catalog when a
// track is created) and the total an artist stores. Each is a site setting an
// admin can override per artist in artist_limits.
//
// Storage counts each track's original file and, while it can be streamed,
// its converted copies. It starts at STORAGE_BASE_MB and grows with the
// artist's counted plays by paying members, up to STORAGE_MAX_MB. Nothing
// already published is removed when an artist is over: they just can't
// upload more until they free space or their allowance grows.

const mb = 1 << 20

// Limits are the limits that apply to one artist.
type Limits struct {
	MaxFileBytes int64 `json:"maxFileBytes"`
	MaxMinutes   int   `json:"maxMinutes"`
	TracksPerDay int   `json:"tracksPerDay"`
	// StorageBytes is the allowance; StorageSet says an admin fixed it.
	StorageBytes int64 `json:"storageBytes"`
	StorageSet   bool  `json:"storageSet"`
}

// limitsFor reads an artist's limits: the site settings with any override.
func (m *Module) limitsFor(ctx context.Context, q *store.Queries, artistID uuid.UUID) (Limits, *store.ArtistLimit, error) {
	c := m.d.Cfg
	l := Limits{MaxFileBytes: c.UploadMaxMB * mb, MaxMinutes: c.UploadMaxMinutes, TracksPerDay: c.UploadsPerDay}
	o, err := q.GetArtistLimits(ctx, artistID)
	var override *store.ArtistLimit
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return l, nil, err
	default:
		override = &o
		if o.MaxFileMb != nil {
			l.MaxFileBytes = int64(*o.MaxFileMb) * mb
		}
		if o.MaxMinutes != nil {
			l.MaxMinutes = int(*o.MaxMinutes)
		}
		if o.TracksPerDay != nil {
			l.TracksPerDay = int(*o.TracksPerDay)
		}
		if o.StorageMb != nil {
			l.StorageBytes, l.StorageSet = *o.StorageMb*mb, true
		}
	}
	if !l.StorageSet {
		plays, err := q.ArtistCountedPlays(ctx, artistID)
		if err != nil {
			return l, nil, err
		}
		l.StorageBytes = earnedStorageMB(c.StorageBaseMB, c.StorageMBPer1000Plays, c.StorageMaxMB, plays) * mb
	}
	return l, override, nil
}

// earnedStorageMB is the allowance for a number of counted plays: the base,
// plus a step for every full 1,000 plays, up to the maximum.
func earnedStorageMB(base, perThousand, max, plays int64) int64 {
	if perThousand <= 0 || plays < 1000 {
		return base
	}
	steps := plays / 1000
	if steps > (max-base)/perThousand+1 { // avoid overflow on huge numbers
		return max
	}
	return min(base+steps*perThousand, max)
}

// checkStorage refuses a file that would take the artist past their
// allowance. except is a track being uploaded again: its old file is replaced.
func (m *Module) checkStorage(ctx context.Context, q *store.Queries, artistID uuid.UUID, except *uuid.UUID, size int64, l Limits) error {
	used, err := q.ArtistStorageUsed(ctx, store.ArtistStorageUsedParams{ArtistID: artistID, ExceptID: except})
	if err != nil {
		return err
	}
	if used.Used+size > l.StorageBytes {
		return web.Err(http.StatusConflict, "storage_full", fmt.Sprintf(
			"This file needs %s, but only %s of your %s of storage is free. Delete tracks you no longer need to make room; your storage also grows as members listen to your music.",
			humanBytes(size), humanBytes(max(l.StorageBytes-used.Used, 0)), humanBytes(l.StorageBytes)))
	}
	return nil
}

func errTooLarge(l Limits) *web.Error {
	return errInvalid("That file is too large: the limit is " + humanBytes(l.MaxFileBytes) + ".")
}

// humanBytes writes a size the way people read storage: 1.5 GB, 420 MB.
func humanBytes(n int64) string {
	switch {
	case n >= 1000*mb:
		s := fmt.Sprintf("%.1f", float64(n)/(1024*mb))
		return strings.TrimSuffix(s, ".0") + " GB"
	case n >= mb:
		return fmt.Sprintf("%d MB", (n+mb/2)/mb)
	case n >= 1024:
		return fmt.Sprintf("%d KB", (n+512)/1024)
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

// --- GET /api/artist/limits ----------------------------------------------------

type usageJSON struct {
	Limits
	TracksToday int64 `json:"tracksToday"`
	UsedBytes   int64 `json:"usedBytes"`
	// Unmeasured counts older originals whose size is not known yet; they are
	// measured in the background and counted then.
	Unmeasured int64 `json:"unmeasured"`
	// The next step of the allowance: how many counted plays it takes, and
	// what the allowance is then. Null when the allowance is fixed or at most.
	CountedPlays  int64  `json:"countedPlays"`
	NextStepPlays *int64 `json:"nextStepPlays"`
	NextStepBytes *int64 `json:"nextStepBytes"`
}

func (m *Module) handleArtistLimits(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	me := web.IdentityFrom(ctx).ArtistID
	q := store.New(m.d.Pool)
	l, _, err := m.limitsFor(ctx, q, me)
	if err != nil {
		return err
	}
	used, err := q.ArtistStorageUsed(ctx, store.ArtistStorageUsedParams{ArtistID: me})
	if err != nil {
		return err
	}
	today, err := q.CountTracksCreatedSince(ctx, store.CountTracksCreatedSinceParams{ArtistID: me, Since: m.now().UTC().Truncate(24 * time.Hour)})
	if err != nil {
		return err
	}
	plays, err := q.ArtistCountedPlays(ctx, me)
	if err != nil {
		return err
	}
	out := usageJSON{Limits: l, TracksToday: today, UsedBytes: used.Used, Unmeasured: used.Unmeasured, CountedPlays: plays}
	c := m.d.Cfg
	if !l.StorageSet && c.StorageMBPer1000Plays > 0 && l.StorageBytes < c.StorageMaxMB*mb {
		next := (plays/1000 + 1) * 1000
		bytes := earnedStorageMB(c.StorageBaseMB, c.StorageMBPer1000Plays, c.StorageMaxMB, next) * mb
		out.NextStepPlays, out.NextStepBytes = &next, &bytes
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// --- admin: GET/PUT /api/admin/artists/{slug}/limits ---------------------------

type adminLimitsJSON struct {
	Artist    string   `json:"artist"`
	Effective Limits   `json:"effective"`
	Override  limitsIn `json:"override"`
	UsedBytes int64    `json:"usedBytes"`
}

// limitsIn is an override: null keeps the site setting.
type limitsIn struct {
	MaxFileMB    *int32 `json:"maxFileMb"`
	MaxMinutes   *int32 `json:"maxMinutes"`
	TracksPerDay *int32 `json:"tracksPerDay"`
	StorageMB    *int64 `json:"storageMb"`
	Note         string `json:"note"`
}

func (m *Module) handleAdminLimitsGet(w http.ResponseWriter, r *http.Request) error {
	q := store.New(m.d.Pool)
	a, err := q.GetArtistIDBySlug(r.Context(), r.PathValue("slug"))
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	return m.writeAdminLimits(w, r.Context(), q, a.ID, a.Name)
}

func (m *Module) writeAdminLimits(w http.ResponseWriter, ctx context.Context, q *store.Queries, artistID uuid.UUID, name string) error {
	l, o, err := m.limitsFor(ctx, q, artistID)
	if err != nil {
		return err
	}
	used, err := q.ArtistStorageUsed(ctx, store.ArtistStorageUsedParams{ArtistID: artistID})
	if err != nil {
		return err
	}
	out := adminLimitsJSON{Artist: name, Effective: l, UsedBytes: used.Used}
	if o != nil {
		out.Override = limitsIn{MaxFileMB: o.MaxFileMb, MaxMinutes: o.MaxMinutes, TracksPerDay: o.TracksPerDay, StorageMB: o.StorageMb, Note: o.Note}
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (m *Module) handleAdminLimitsPut(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	admin := web.IdentityFrom(ctx)
	var in limitsIn
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	switch {
	case in.MaxFileMB != nil && (*in.MaxFileMB < 1 || *in.MaxFileMB > 2000):
		return errInvalid("The file size limit must be between 1 and 2,000 MB.")
	case in.MaxMinutes != nil && (*in.MaxMinutes < 1 || *in.MaxMinutes > 600):
		return errInvalid("The length limit must be between 1 and 600 minutes.")
	case in.TracksPerDay != nil && (*in.TracksPerDay < 0 || *in.TracksPerDay > 1000):
		return errInvalid("Tracks per day must be between 0 and 1,000.")
	case in.StorageMB != nil && (*in.StorageMB < 0 || *in.StorageMB > 10_000_000):
		return errInvalid("Storage must be between 0 and 10,000,000 MB.")
	}
	in.Note = strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(in.Note) > 200 {
		return errInvalid("Keep the note to 200 characters.")
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	a, err := q.GetArtistIDBySlug(ctx, r.PathValue("slug"))
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := q.UpsertArtistLimits(ctx, store.UpsertArtistLimitsParams{ArtistID: a.ID, MaxFileMb: in.MaxFileMB, MaxMinutes: in.MaxMinutes,
		TracksPerDay: in.TracksPerDay, StorageMb: in.StorageMB, Note: in.Note, UpdatedBy: &admin.UserID}); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: admin.UserID, Actor: "admin", Action: "artist.limits.set", SubjectType: "artist", SubjectID: a.ID.String(),
		Details: map[string]any{"maxFileMb": in.MaxFileMB, "maxMinutes": in.MaxMinutes, "tracksPerDay": in.TracksPerDay, "storageMb": in.StorageMB, "note": in.Note},
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return m.writeAdminLimits(w, ctx, store.New(m.d.Pool), a.ID, a.Name)
}

// measureOriginals fills in the size of originals uploaded before sizes were
// recorded, a few per sweep.
func (m *Module) measureOriginals(ctx context.Context) error {
	q := store.New(m.d.Pool)
	rows, err := q.ListUnmeasuredOriginals(ctx)
	if err != nil {
		return err
	}
	for _, t := range rows {
		info, err := m.storage.Head(ctx, *t.OriginalKey)
		if errors.Is(err, ErrObjectNotFound) {
			info.Size = 0 // gone: it takes up nothing
		} else if err != nil {
			return err
		}
		size := info.Size
		if err := q.SetOriginalBytes(ctx, store.SetOriginalBytesParams{ID: t.ID, OriginalBytes: &size}); err != nil {
			return err
		}
	}
	return nil
}
