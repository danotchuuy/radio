package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/lyricmarks"
	"github.com/danotchuuy/radio/internal/media/store"
	"github.com/danotchuuy/radio/internal/web"
	"github.com/danotchuuy/radio/internal/whisper"
)

// Lyrics found in an upload's tags. Suno, and many taggers, put the words of
// a song in its file (ID3 USLT, Vorbis LYRICS, MP4 ©lyr). Conversion reads
// them and keeps them aside, unpublished, until the artist confirms them by
// saving them as the track's lyrics; when the track goes live the site also
// asks for an automatic sync, so suggested times are ready when the artist
// looks.

// TagReader reads the global metadata of an audio file: tag names, lower
// case, to their values.
type TagReader interface {
	ReadTags(ctx context.Context, path string) (map[string]string, error)
}

const (
	tagReadTimeout = 30 * time.Second
	// ffmetadata output larger than this is cut off; lyrics are far smaller.
	tagReadMaxBytes = 4 << 20
	// The same limit as saved lyrics (catalog), all lines together, in runes.
	tagLyricsMaxChars = 20000
)

// ffmpegTagReader asks ffmpeg for the file's metadata in its ffmetadata format.
type ffmpegTagReader struct{ Path string }

func (r ffmpegTagReader) ReadTags(ctx context.Context, path string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, tagReadTimeout)
	defer cancel()
	bin := r.Path
	if bin == "" {
		bin = "ffmpeg"
	}
	cmd := exec.CommandContext(ctx, bin, "-hide_banner", "-nostdin", "-loglevel", "error", "-i", path, "-f", "ffmetadata", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &limitedBuffer{b: &stderr, max: 4096}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, rerr := io.ReadAll(io.LimitReader(out, tagReadMaxBytes))
	_, _ = io.Copy(io.Discard, out) // let ffmpeg finish if it wrote more
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if rerr != nil {
		return nil, rerr
	}
	return parseFFMetadata(string(data)), nil
}

type limitedBuffer struct {
	b   *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.b.Len(); room > 0 {
		if len(p) > room {
			l.b.Write(p[:room])
		} else {
			l.b.Write(p)
		}
	}
	return len(p), nil
}

// parseFFMetadata reads ffmpeg's ffmetadata format: key=value lines, where a
// backslash escapes '=', ';', '#', '\' and a newline (a value that goes on to
// the next line). Lines starting with ';' or '#' are comments. Only the global
// section is read: keys after a [STREAM] or [CHAPTER] header belong to those.
// Keys are returned in lower case; the first of a repeated key wins.
func parseFFMetadata(s string) map[string]string {
	out := map[string]string{}
	global := true
	for len(s) > 0 {
		// One entry: up to an unescaped newline.
		var key, val strings.Builder
		inValue := false
		escaped := false
		first := true
		comment := false
		header := false
		i := 0
		for ; i < len(s); i++ {
			c := s[i]
			if escaped {
				escaped = false
				if inValue {
					val.WriteByte(c)
				} else {
					key.WriteByte(c)
				}
				first = false
				continue
			}
			if c == '\n' {
				break
			}
			if first && (c == ';' || c == '#') {
				comment = true
			}
			if first && c == '[' {
				header = true
			}
			first = false
			switch {
			case comment || header:
				key.WriteByte(c)
			case c == '\\':
				escaped = true
			case c == '=' && !inValue:
				inValue = true
			case inValue:
				val.WriteByte(c)
			default:
				key.WriteByte(c)
			}
		}
		if i < len(s) {
			s = s[i+1:]
		} else {
			s = ""
		}
		switch {
		case comment:
			continue
		case header:
			// [STREAM] and [CHAPTER] start sections that are not the file's own tags.
			global = false
			continue
		case !global || !inValue:
			continue
		}
		k := strings.ToLower(strings.TrimSpace(strings.TrimRight(key.String(), "\r")))
		if k == "" {
			continue
		}
		if _, seen := out[k]; !seen {
			out[k] = val.String()
		}
	}
	return out
}

// lyricsFromMetadata picks the lyrics among a file's tags: lyrics, then
// lyrics-eng (ffmpeg names ID3 USLT frames by language), then any other
// lyrics-XXX, then unsyncedlyrics (some taggers' Vorbis name). Blank values
// are passed over.
func lyricsFromMetadata(tags map[string]string) string {
	pick := func(k string) (string, bool) {
		v := tags[k]
		return v, strings.TrimSpace(v) != ""
	}
	if v, ok := pick("lyrics"); ok {
		return v
	}
	if v, ok := pick("lyrics-eng"); ok {
		return v
	}
	var others []string
	for k := range tags {
		if strings.HasPrefix(k, "lyrics-") && k != "lyrics-eng" {
			others = append(others, k)
		}
	}
	sort.Strings(others)
	for _, k := range others {
		if v, ok := pick(k); ok {
			return v
		}
	}
	if v, ok := pick("unsyncedlyrics"); ok {
		return v
	}
	return ""
}

// tagLine is a line of lyrics as the editor and catalog keep them.
type tagLine struct {
	Text   string `json:"text"`
	TimeMs *int32 `json:"timeMs"`
}

var (
	lrcTime = regexp.MustCompile(`^\[(\d{1,3}):(\d{1,2})(?:[.:](\d{1,3}))?\]`)
	// LRC header tags, such as [ar:Artist] or [offset:+100]: not lyrics.
	lrcHeader = regexp.MustCompile(`(?i)^\[(ar|al|ti|au|by|offset|re|ve|length|tool|la|id|#)\s*:[^\]]*\]$`)
	// A section label glued to the end of a line, the way Suno writes USLT:
	// "no more waiting time[Verse 1]". The label may carry more tags after it.
	gluedSection = regexp.MustCompile(`(?i)^(.*[^\s\[\]])\s*(\[\s*(?:intro|verse|pre-chorus|prechorus|chorus|post-chorus|bridge|hook|outro|interlude|break|breakdown|build|build-up|drop|instrumental|solo|guitar solo|refrain|end|outro chorus|final chorus)\b[^\[\]]*\](?:\s*\[[^\[\]]*\])*)$`)
)

// tagLyricLines turns the text of a lyrics tag into editor lines. It keeps LRC
// times (all of them are dropped when they go backwards), skips LRC headers,
// moves Suno's glued section labels onto their own line after a gap, and
// collapses blank lines into single gaps. ok is false when no line is sung or
// the lyrics are over the limits of saved lyrics.
func tagLyricLines(text string) (lines []tagLine, ok bool) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var raw []tagLine
	gap := func() {
		if len(raw) > 0 && raw[len(raw)-1].Text != "" {
			raw = append(raw, tagLine{})
		}
	}
	for _, l := range strings.Split(text, "\n") {
		l = cleanTagText(l)
		if lrcHeader.MatchString(l) {
			continue
		}
		var at *int32
		if m := lrcTime.FindStringSubmatch(l); m != nil {
			at = lrcMillis(m)
			l = lrcTime.ReplaceAllString(l, "")
			// Further times on the line repeat it elsewhere; the first is kept.
			for lrcTime.MatchString(l) {
				l = lrcTime.ReplaceAllString(l, "")
			}
			l = strings.TrimSpace(l)
		}
		if l == "" {
			gap()
			continue
		}
		if m := gluedSection.FindStringSubmatch(l); m != nil && !lyricmarks.IsSection(m[1]) {
			raw = append(raw, tagLine{Text: strings.TrimSpace(m[1]), TimeMs: at})
			gap()
			raw = append(raw, tagLine{Text: strings.TrimSpace(m[2])})
			continue
		}
		if lyricmarks.IsSection(l) {
			at = nil // a label is not sung
		}
		raw = append(raw, tagLine{Text: l, TimeMs: at})
	}
	for len(raw) > 0 && raw[len(raw)-1].Text == "" {
		raw = raw[:len(raw)-1]
	}
	// Times that go backwards are not worth keeping: drop them all.
	var last int32 = -1
	for _, l := range raw {
		if l.TimeMs == nil {
			continue
		}
		if *l.TimeMs < last {
			for i := range raw {
				raw[i].TimeMs = nil
			}
			break
		}
		last = *l.TimeMs
	}
	total, words := 0, 0
	for _, l := range raw {
		n := utf8.RuneCountInString(l.Text)
		if n > autosyncMaxLineLen {
			return nil, false
		}
		total += n
		whisper.SplitUnits(lyricmarks.Sung(l.Text), func(string, int) { words++ })
	}
	if len(raw) > autosyncMaxLines || total > tagLyricsMaxChars || words == 0 {
		return nil, false
	}
	return raw, true
}

// cleanTagText trims a line, with tabs as spaces and other control
// characters removed, as the catalog does when lyrics are saved.
func cleanTagText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) || r == '\uFEFF' {
			return -1
		}
		return r
	}, s))
}

func lrcMillis(m []string) *int32 {
	mins, _ := strconv.Atoi(m[1])
	secs, _ := strconv.Atoi(m[2])
	if secs > 59 {
		return nil
	}
	ms := 0
	switch f := m[3]; len(f) {
	case 1:
		ms, _ = strconv.Atoi(f)
		ms *= 100
	case 2:
		ms, _ = strconv.Atoi(f)
		ms *= 10
	case 3:
		ms, _ = strconv.Atoi(f)
	}
	t := int32((mins*60+secs)*1000 + ms)
	return &t
}

// tagLinesSynced reports whether every sung line has a time, the way the
// catalog decides whether saved lyrics are synced.
func tagLinesSynced(lines []tagLine) bool {
	some := false
	for _, l := range lines {
		if l.Text == "" || lyricmarks.IsSection(l.Text) {
			continue
		}
		if l.TimeMs == nil {
			return false
		}
		some = true
	}
	return some
}

// readTagLyrics reads the lyrics in a downloaded upload. A file whose tags
// cannot be read, or whose lyrics are unusable, has none: conversion never
// fails over them.
func (m *Module) readTagLyrics(ctx context.Context, trackID uuid.UUID, src string) []tagLine {
	if m.tags == nil {
		return nil
	}
	tags, err := m.tags.ReadTags(ctx, src)
	if err != nil {
		if ctx.Err() == nil {
			m.d.Log.Warn("media: could not read the upload's tags", "track", trackID, "err", err)
		}
		return nil
	}
	text := lyricsFromMetadata(tags)
	if strings.TrimSpace(text) == "" {
		return nil
	}
	lines, ok := tagLyricLines(text)
	if !ok {
		m.d.Log.Info("media: the lyrics in the upload's tags were not kept (no sung lines, or over the limits)", "track", trackID)
		return nil
	}
	return lines
}

// storeTagLyrics keeps lyrics found in a new upload, when the track has no
// lyrics of its own, or forgets what an earlier upload of the track found.
// It reports whether they were stored.
func (m *Module) storeTagLyrics(ctx context.Context, q *store.Queries, trackID uuid.UUID, lines []tagLine) (bool, error) {
	if len(lines) == 0 {
		return false, q.DeleteTagLyrics(ctx, trackID)
	}
	raw, err := json.Marshal(lines)
	if err != nil {
		return false, err
	}
	n, err := q.UpsertTagLyrics(ctx, store.UpsertTagLyricsParams{TrackID: trackID, Lines: raw, Now: m.now()})
	return n > 0, err
}

// queueTagAutosync asks for an automatic sync of a live track's tag lyrics,
// in tx, when they are still waiting for the artist and syncing would help:
// the site syncs, the lyrics lack times, and the track and the words are
// within the limits. Such requests do not count towards the artist's limit.
func (m *Module) queueTagAutosync(ctx context.Context, tx pgx.Tx, trackID uuid.UUID) error {
	if !m.d.Cfg.LyricsAutoSyncEnabled() {
		return nil
	}
	q := store.New(tx)
	g, err := q.GetPendingTagLyrics(ctx, trackID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var lines []tagLine
	if err := json.Unmarshal(g.Lines, &lines); err != nil {
		return err
	}
	if tagLinesSynced(lines) || time.Duration(g.DurationMs)*time.Millisecond > autosyncMaxTrack {
		return nil
	}
	texts := make([]string, len(lines))
	words := 0
	for i, l := range lines {
		texts[i] = l.Text
		whisper.SplitUnits(lyricmarks.Sung(l.Text), func(string, int) { words++ })
	}
	if words == 0 || words > maxAlignUnits {
		return nil
	}
	if m.d.River == nil {
		return errors.New("media: job queue is not ready")
	}
	raw, err := json.Marshal(texts)
	if err != nil {
		return err
	}
	now := m.now()
	if err := q.SupersedeAutosyncs(ctx, store.SupersedeAutosyncsParams{TrackID: trackID, Now: now}); err != nil {
		return err
	}
	reqID := uuid.New()
	if err := q.InsertAutosync(ctx, store.InsertAutosyncParams{ID: reqID, TrackID: trackID, ArtistID: g.ArtistID, Lines: raw, RequestedAt: now, Source: autosyncFromTags}); err != nil {
		return err
	}
	if _, err := m.d.River.InsertTx(ctx, tx, AutosyncArgs{RequestID: reqID}, nil); err != nil {
		return err
	}
	return audit.Write(ctx, tx, audit.Entry{
		Actor: "system", Action: "lyrics.autosync.request", SubjectType: "track", SubjectID: trackID.String(),
		Details: map[string]any{"lines": len(lines), "source": autosyncFromTags},
	})
}

// ConfirmTagLyrics forgets the lyrics found in a track's tags once the artist
// has saved lyrics for it (internal/catalog calls it), so removing those
// lyrics later does not bring the suggestion back.
func (m *Module) ConfirmTagLyrics(ctx context.Context, trackID uuid.UUID) error {
	return store.New(m.d.Pool).DeleteTagLyrics(ctx, trackID)
}

// TagLyricsJSON is the TagLyrics type of docs/api.md.
type TagLyricsJSON struct {
	Lines  []tagLine `json:"lines"`
	Synced bool      `json:"synced"`
}

// GET /api/artist/tracks/{id}/lyrics/from-tags -> TagLyrics; 404 when there
// are none waiting (none found, dismissed, or the track has lyrics).
func (m *Module) handleTagLyricsGet(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	trackID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	g, err := store.New(m.d.Pool).GetPendingTagLyrics(ctx, trackID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && g.ArtistID != web.IdentityFrom(ctx).ArtistID) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	var lines []tagLine
	if err := json.Unmarshal(g.Lines, &lines); err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, TagLyricsJSON{Lines: lines, Synced: tagLinesSynced(lines)})
	return nil
}

// DELETE /api/artist/tracks/{id}/lyrics/from-tags -> 204: the artist does not
// want them. A new upload of the track offers its lyrics again.
func (m *Module) handleTagLyricsDismiss(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	trackID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	n, err := store.New(m.d.Pool).DismissTagLyrics(ctx, store.DismissTagLyricsParams{TrackID: trackID, ArtistID: web.IdentityFrom(ctx).ArtistID, Now: m.now()})
	if err != nil {
		return err
	}
	if n == 0 {
		return web.ErrNotFound
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type lyricsToConfirmJSON struct {
	Track    trackJSON     `json:"track"`
	Lines    []tagLine     `json:"lines"`
	Synced   bool          `json:"synced"`
	FoundAt  time.Time     `json:"foundAt"`
	Autosync *AutosyncJSON `json:"autosync"`
}

// GET /api/artist/lyrics/to-confirm -> {items: [LyricsToConfirm]}: lyrics
// found in the artist's uploads that wait for them, newest first.
func (m *Module) handleLyricsToConfirm(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := store.New(m.d.Pool)
	rows, err := q.ListLyricsToConfirm(ctx, web.IdentityFrom(ctx).ArtistID)
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, x := range rows {
		ids[i] = x.TrackID
	}
	views := map[uuid.UUID]trackJSON{}
	syncs := map[uuid.UUID]AutosyncJSON{}
	if len(ids) > 0 {
		vs, err := q.GetTrackViews(ctx, ids)
		if err != nil {
			return err
		}
		for _, v := range vs {
			views[v.ID] = m.trackView(store.GetTrackViewRow(v))
		}
		as, err := q.LatestAutosyncs(ctx, ids)
		if err != nil {
			return err
		}
		for _, a := range as {
			syncs[a.TrackID] = autosyncJSON(a)
		}
	}
	out := make([]lyricsToConfirmJSON, 0, len(rows))
	for _, x := range rows {
		t, ok := views[x.TrackID]
		if !ok {
			continue
		}
		item := lyricsToConfirmJSON{Track: t, FoundAt: x.FoundAt.UTC()}
		if err := json.Unmarshal(x.Lines, &item.Lines); err != nil {
			return err
		}
		item.Synced = tagLinesSynced(item.Lines)
		if a, ok := syncs[x.TrackID]; ok {
			item.Autosync = &a
		}
		out = append(out, item)
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}
