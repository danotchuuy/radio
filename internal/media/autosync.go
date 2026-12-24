package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/lyricmarks"
	"github.com/danotchuuy/radio/internal/media/store"
	"github.com/danotchuuy/radio/internal/web"
	"github.com/danotchuuy/radio/internal/whisper"
)

// AutosyncArgs is the River job that listens to a track and suggests when
// each line of its lyrics starts. It runs on its own queue, one at a time,
// so a long recognition never holds up conversions.
type AutosyncArgs struct {
	RequestID uuid.UUID `json:"requestId"`
}

func (AutosyncArgs) Kind() string { return "media_lyrics_autosync" }

const AutosyncQueue = "lyrics"

func (AutosyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: AutosyncQueue, MaxAttempts: 2}
}

const (
	autosyncTimeout = time.Hour
	autosyncPerDay  = 20
	// Longer tracks (DJ mixes, live sets) would tie up the worker for too long.
	autosyncMaxTrack = 30 * time.Minute
	// The same limits as saved lyrics (catalog).
	autosyncMaxLines   = 500
	autosyncMaxLineLen = 300

	// Who asked for a sync (lyrics_autosyncs.source).
	autosyncFromArtist = "artist"
	autosyncFromTags   = "tags"
)

// AutosyncJSON is a request and, once done, its suggestions. Lines are the
// lines that were sent; Suggestions, one per line, are present when Status
// is "done".
type AutosyncJSON struct {
	Status string `json:"status"` // queued, running, done, failed
	// "artist", or "tags" when the site asked, for lyrics found in the upload.
	Source      string           `json:"source"`
	Lines       []string         `json:"lines"`
	Suggestions []LineSuggestion `json:"suggestions,omitempty"`
	Error       string           `json:"error,omitempty"`
	RequestedAt time.Time        `json:"requestedAt"`
	FinishedAt  *time.Time       `json:"finishedAt,omitempty"`
}

func autosyncJSON(a store.LyricsAutosync) AutosyncJSON {
	out := AutosyncJSON{Status: a.Status, Source: a.Source, RequestedAt: a.RequestedAt, FinishedAt: a.FinishedAt}
	_ = json.Unmarshal(a.Lines, &out.Lines)
	if a.Status == "done" {
		_ = json.Unmarshal(a.Result, &out.Suggestions)
	}
	if a.Error != nil {
		out.Error = *a.Error
	}
	return out
}

var errAutosyncOff = web.Err(http.StatusServiceUnavailable, "unavailable", "Automatic syncing is not available on this site.")

// POST /api/artist/tracks/{id}/lyrics/autosync {lines: [string]} -> 202 AutosyncJSON
//
// The lines are sent rather than read from the saved lyrics, so the artist
// can sync words they have not saved yet.
func (m *Module) handleAutosyncStart(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	if !m.d.Cfg.LyricsAutoSyncEnabled() {
		return errAutosyncOff
	}
	trackID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var in struct {
		Lines []string `json:"lines"`
	}
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	words := 0
	for i, l := range in.Lines {
		in.Lines[i] = strings.TrimSpace(l)
		if utf8.RuneCountInString(in.Lines[i]) > autosyncMaxLineLen {
			return errInvalid(fmt.Sprintf("Line %d is longer than %d characters.", i+1, autosyncMaxLineLen))
		}
		whisper.SplitUnits(lyricmarks.Sung(in.Lines[i]), func(string, int) { words++ })
	}
	if len(in.Lines) > autosyncMaxLines*2 {
		return errInvalid(fmt.Sprintf("Lyrics can have at most %d lines.", autosyncMaxLines))
	}
	if words == 0 {
		return errInvalid("Write the words first.")
	}
	if words > maxAlignUnits {
		return errInvalid("These lyrics are too long to sync automatically.")
	}

	q := store.New(m.d.Pool)
	t, err := q.GetTrackForAutosync(ctx, trackID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (t.ArtistID != id.ArtistID || t.DeletedAt != nil)) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if t.Status != "live" || t.OriginalKey == nil {
		return errConflict("Syncing opens once the track is live.")
	}
	if time.Duration(t.DurationMs)*time.Millisecond > autosyncMaxTrack {
		return errInvalid("This track is too long to sync automatically.")
	}

	now := m.now()
	n, err := q.CountAutosyncsSince(ctx, store.CountAutosyncsSinceParams{ArtistID: id.ArtistID, Since: now.Add(-24 * time.Hour)})
	if err != nil {
		return err
	}
	if n >= autosyncPerDay {
		return errRateLimited(fmt.Sprintf("You can sync automatically %d times a day. Try again tomorrow, or sync by tapping along.", autosyncPerDay))
	}

	lines, err := json.Marshal(in.Lines)
	if err != nil {
		return err
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	qt := store.New(tx)
	// A newer request replaces any still waiting or running for this track.
	if err := qt.SupersedeAutosyncs(ctx, store.SupersedeAutosyncsParams{TrackID: trackID, Now: now}); err != nil {
		return err
	}
	reqID := uuid.New()
	if err := qt.InsertAutosync(ctx, store.InsertAutosyncParams{ID: reqID, TrackID: trackID, ArtistID: id.ArtistID, Lines: lines, RequestedAt: now, Source: autosyncFromArtist}); err != nil {
		return err
	}
	if m.d.River == nil {
		return errors.New("media: job queue is not ready")
	}
	if _, err := m.d.River.InsertTx(ctx, tx, AutosyncArgs{RequestID: reqID}, nil); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: id.UserID, Actor: "user", Action: "lyrics.autosync.request",
		SubjectType: "track", SubjectID: trackID.String(), Details: map[string]any{"lines": len(in.Lines)},
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusAccepted, AutosyncJSON{Status: "queued", Source: autosyncFromArtist, Lines: in.Lines, RequestedAt: now})
	return nil
}

// GET /api/artist/tracks/{id}/lyrics/autosync -> AutosyncJSON (the newest request), 404 when none.
func (m *Module) handleAutosyncGet(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	trackID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	a, err := store.New(m.d.Pool).LatestAutosync(ctx, trackID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && a.ArtistID != web.IdentityFrom(ctx).ArtistID) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, autosyncJSON(a))
	return nil
}

type autosyncWorker struct {
	river.WorkerDefaults[AutosyncArgs]
	m *Module
}

func (w *autosyncWorker) Timeout(*river.Job[AutosyncArgs]) time.Duration { return autosyncTimeout }

func (w *autosyncWorker) Work(ctx context.Context, job *river.Job[AutosyncArgs]) error {
	m := w.m
	if !m.d.Cfg.SiteActive {
		return river.JobSnooze(inactiveSnooze)
	}
	q := store.New(m.d.Pool)
	a, err := q.GetAutosync(ctx, job.Args.RequestID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the track was deleted
	}
	if err != nil {
		return err
	}
	if n, err := q.StartAutosync(ctx, store.StartAutosyncParams{ID: a.ID, Now: m.now()}); err != nil || n == 0 {
		return err // superseded or already finished
	}

	suggestions, how, err := m.autosync(ctx, a)
	sep, sepErr := separationOf(how)
	if how.Separation == whisper.FullMix {
		m.d.Log.Warn("media: lyric sync heard the full mix: vocal separation failed", "track", a.TrackID, "request", a.ID, "err", how.SeparationError)
	}
	if err == nil {
		res, merr := json.Marshal(suggestions)
		if merr != nil {
			return merr
		}
		_, err = q.FinishAutosync(ctx, store.FinishAutosyncParams{ID: a.ID, Status: "done", Result: res, Separation: sep, SeparationError: sepErr, Now: m.now()})
		return err
	}
	lastAttempt := job.JobRow == nil || job.Attempt >= job.MaxAttempts
	var final *autosyncFailure
	if !errors.As(err, &final) && !lastAttempt {
		return err // storage trouble or a crash: let River try again
	}
	m.d.Log.Error("media: lyric sync failed", "track", a.TrackID, "request", a.ID, "err", err)
	msg := "Automatic syncing failed. Try again later, or sync by tapping along."
	if final != nil {
		msg = final.message
	}
	if _, ferr := q.FinishAutosync(ctx, store.FinishAutosyncParams{ID: a.ID, Status: "failed", Error: &msg, Separation: sep, SeparationError: sepErr, Now: m.now()}); ferr != nil {
		return ferr
	}
	if final != nil {
		return river.JobCancel(err)
	}
	return err
}

// autosyncFailure is a failure that trying again will not fix, with what to
// tell the artist.
type autosyncFailure struct {
	message string
	err     error
}

func (f *autosyncFailure) Error() string { return f.message + ": " + f.err.Error() }
func (f *autosyncFailure) Unwrap() error { return f.err }

// autosync listens to the track and suggests line times. It also returns
// how the track was heard (with or without separation), when it got that far.
func (m *Module) autosync(ctx context.Context, a store.LyricsAutosync) ([]LineSuggestion, whisper.Heard, error) {
	var none whisper.Heard
	var lines []string
	if err := json.Unmarshal(a.Lines, &lines); err != nil {
		return nil, none, &autosyncFailure{"The lyrics could not be read.", err}
	}
	t, err := store.New(m.d.Pool).GetTrackForAutosync(ctx, a.TrackID)
	if err != nil {
		return nil, none, err
	}
	if t.Status != "live" || t.DeletedAt != nil || t.OriginalKey == nil {
		return nil, none, &autosyncFailure{"The track is no longer live.", errors.New(t.Status)}
	}

	dir, err := os.MkdirTemp("", "radio-lyrics-")
	if err != nil {
		return nil, none, err
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "source")
	if err := m.download(ctx, *t.OriginalKey, src, ""); err != nil {
		if errors.Is(err, errUnusableSource) {
			return nil, none, &autosyncFailure{"The track's audio could not be read.", err}
		}
		return nil, none, err
	}
	sung := make([]string, len(lines))
	for i, l := range lines {
		sung[i] = lyricmarks.Sung(l)
	}
	heard, err := m.transcriber.Transcribe(ctx, src, dir, whisper.Prompt(sung))
	switch {
	case errors.Is(err, whisper.ErrUnavailable):
		return nil, none, &autosyncFailure{"Automatic syncing is not available right now. Sync by tapping along instead.", err}
	case errors.Is(err, whisper.ErrBadAudio):
		return nil, none, &autosyncFailure{"The track's audio could not be read for syncing.", err}
	case err != nil:
		return nil, none, err
	}
	how := whisper.Heard{Separation: heard.Separation, SeparationError: heard.SeparationError, Gated: heard.Gated}
	suggestions, err := alignLyrics(lines, heard.Units)
	switch {
	case errors.Is(err, errNothingHeard):
		return nil, how, &autosyncFailure{"No singing could be made out in this track. Sync by tapping along instead.", err}
	case errors.Is(err, errNoMatch):
		return nil, how, &autosyncFailure{"The singing could not be matched to these lyrics. Check the words, or sync by tapping along.", err}
	case errors.Is(err, errTooManyWords):
		return nil, how, &autosyncFailure{"These lyrics are too long to sync automatically.", err}
	case err != nil:
		return nil, how, err
	}
	return suggestions, how, nil
}

// separationOf is how a request is recorded: NULL when separation was off.
func separationOf(h whisper.Heard) (sep, sepErr *string) {
	if h.Separation == "" {
		return nil, nil
	}
	sep = &h.Separation
	if h.SeparationError != "" {
		e := h.SeparationError
		if len(e) > 1000 {
			e = e[:1000]
		}
		sepErr = &e
	}
	return sep, sepErr
}
