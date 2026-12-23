package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/media/store"
)

// Artwork uploaded before colours were worked out gets one from a periodic
// job: every artColorInterval it colours up to artColorBatch releases,
// artColorBatch tracks and artColorBatch artist photos that have no colour yet.
//
// An object that is missing, or that cannot be decoded (corrupt, too large,
// fully transparent), would come back in every batch and, being first by id,
// could crowd out everything behind it. Its key is remembered in the module
// for the life of the process and left out of later batches. The key, not the
// row, is remembered: new artwork has a new key and is tried again. A restart
// tries each broken object once more, which is cheap. Any other storage error
// (an outage) ends the run without remembering anything, and the next run
// starts over.

const (
	artColorInterval = time.Hour
	artColorBatch    = 100
	// Bounds the in-process memory of failed keys.
	maxArtColorFailures = 10000
)

// ArtworkColorsArgs is the periodic artwork colour backfill.
type ArtworkColorsArgs struct{}

func (ArtworkColorsArgs) Kind() string { return "media_artwork_colors" }

func (ArtworkColorsArgs) InsertOpts() river.InsertOpts {
	// A missed run is made up by the next one.
	return river.InsertOpts{MaxAttempts: 1}
}

// artColorFailures holds the artwork keys whose colour could not be worked out.
type artColorFailures struct {
	mu   sync.Mutex
	keys map[string]struct{}
}

func (f *artColorFailures) add(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keys == nil {
		f.keys = map[string]struct{}{}
	}
	if len(f.keys) < maxArtColorFailures {
		f.keys[key] = struct{}{}
	}
}

func (f *artColorFailures) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.keys))
	for k := range f.keys {
		out = append(out, k)
	}
	return out
}

type artworkColorsWorker struct {
	river.WorkerDefaults[ArtworkColorsArgs]
	m *Module
}

func (w *artworkColorsWorker) Work(ctx context.Context, _ *river.Job[ArtworkColorsArgs]) error {
	if !w.m.d.Cfg.SiteActive {
		return nil // the active site fills them in
	}
	_, err := w.m.backfillArtworkColors(ctx)
	return err
}

type artColorTarget struct {
	id  uuid.UUID
	key string
}

// backfillArtworkColors runs one batch and reports how many colours it stored.
func (m *Module) backfillArtworkColors(ctx context.Context) (int, error) {
	q := store.New(m.d.Pool)
	skip := m.artColorFailures.list()

	rels, err := q.ListReleasesWithoutArtworkColor(ctx, store.ListReleasesWithoutArtworkColorParams{SkipKeys: skip, MaxRows: artColorBatch})
	if err != nil {
		return 0, err
	}
	tracks, err := q.ListTracksWithoutArtworkColor(ctx, store.ListTracksWithoutArtworkColorParams{SkipKeys: skip, MaxRows: artColorBatch})
	if err != nil {
		return 0, err
	}
	artists, err := q.ListArtistsWithoutImageColor(ctx, store.ListArtistsWithoutImageColorParams{SkipKeys: skip, MaxRows: artColorBatch})
	if err != nil {
		return 0, err
	}

	done := 0
	run := func(targets []artColorTarget, set func(id uuid.UUID, key, color string) error) error {
		for _, t := range targets {
			if err := ctx.Err(); err != nil {
				return err
			}
			color, err := m.colorOfStored(ctx, t.key)
			if err != nil {
				return err
			}
			if color == "" {
				continue
			}
			if err := set(t.id, t.key, color); err != nil {
				return err
			}
			done++
		}
		return nil
	}

	relTargets := make([]artColorTarget, len(rels))
	for i, r := range rels {
		relTargets[i] = artColorTarget{r.ID, r.ArtworkKey}
	}
	if err := run(relTargets, func(id uuid.UUID, key, color string) error {
		return q.SetReleaseArtworkColor(ctx, store.SetReleaseArtworkColorParams{ID: id, ArtworkKey: &key, ArtworkColor: &color})
	}); err != nil {
		return done, err
	}
	trackTargets := make([]artColorTarget, len(tracks))
	for i, t := range tracks {
		trackTargets[i] = artColorTarget{t.ID, t.ArtworkKey}
	}
	if err := run(trackTargets, func(id uuid.UUID, key, color string) error {
		return q.SetTrackArtworkColor(ctx, store.SetTrackArtworkColorParams{ID: id, ArtworkKey: &key, ArtworkColor: &color})
	}); err != nil {
		return done, err
	}
	artistTargets := make([]artColorTarget, len(artists))
	for i, a := range artists {
		artistTargets[i] = artColorTarget{a.ID, a.ImageKey}
	}
	err = run(artistTargets, func(id uuid.UUID, key, color string) error {
		return q.SetArtistImageColor(ctx, store.SetArtistImageColorParams{ID: id, ImageKey: &key, ImageColor: &color})
	})
	return done, err
}

// colorOfStored works out the colour of a stored artwork object. A missing or
// undecodable object gives "" and no error, and is remembered so later runs
// skip it; a storage error is returned.
func (m *Module) colorOfStored(ctx context.Context, key string) (string, error) {
	body, _, err := m.storage.Get(ctx, key)
	if errors.Is(err, ErrObjectNotFound) {
		m.d.Log.Warn("media: artwork colour: object is missing", "key", key)
		m.artColorFailures.add(key)
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// Read first, so a broken connection counts as a storage error and not
	// as a broken image.
	data, err := io.ReadAll(io.LimitReader(body, maxImageBytes+1))
	body.Close()
	if err != nil {
		return "", err
	}
	color, err := artworkColor(bytes.NewReader(data))
	if err != nil {
		m.d.Log.Warn("media: artwork colour: cannot work it out", "key", key, "err", err)
		m.artColorFailures.add(key)
		return "", nil
	}
	return color, nil
}
