package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/catalog/store"
	"github.com/danotchuuy/radio/internal/lyricmarks"
	"github.com/danotchuuy/radio/internal/web"
)

const (
	maxLyricLines   = 500
	maxLyricLineLen = 300   // runes
	maxLyricsLen    = 20000 // runes, all lines together
	// A time may pass the end of the track by this much (a last line sung
	// into the fade).
	lyricTimeSlackMs = 5000
)

// LyricLine is one line of a track's lyrics. An empty Text is a gap between
// verses, and a Text of only [tags], such as "[Chorus]", labels a section
// (lyricmarks). TimeMs is when the line starts, from the start of the track;
// gaps and section labels have none.
type LyricLine struct {
	Text   string `json:"text"`
	TimeMs *int32 `json:"timeMs"`
}

// Lyrics are a track's lyrics. Synced: every sung line (not a gap or a
// section label) has a time, so a player can highlight along.
type Lyrics struct {
	Lines  []LyricLine `json:"lines"`
	Synced bool        `json:"synced"`
}

type storedLyrics struct {
	Lines []LyricLine `json:"lines"`
}

func lyricsFrom(raw []byte) (Lyrics, bool) {
	var s storedLyrics
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil || len(s.Lines) == 0 {
		return Lyrics{}, false
	}
	return Lyrics{Lines: s.Lines, Synced: synced(s.Lines)}, true
}

func synced(lines []LyricLine) bool {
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

// cleanLyrics checks lines from an artist. Times are optional, but those
// given must not go backwards or past the end of the track (when its length
// is known). A section label's time is dropped: it is not sung.
func cleanLyrics(in []LyricLine, durationMs int32) ([]LyricLine, error) {
	out := make([]LyricLine, 0, len(in))
	total := 0
	var last int32 = -1
	for i, l := range in {
		text := strings.TrimSpace(strings.Map(func(r rune) rune {
			if r == '\t' {
				return ' '
			}
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, l.Text))
		n := utf8.RuneCountInString(text)
		if n > maxLyricLineLen {
			return nil, invalid(fmt.Sprintf("Line %d is longer than %d characters.", i+1, maxLyricLineLen))
		}
		total += n
		line := LyricLine{Text: text}
		if text != "" && l.TimeMs != nil && !lyricmarks.IsSection(text) {
			t := *l.TimeMs
			if t < 0 || (durationMs > 0 && t > durationMs+lyricTimeSlackMs) {
				return nil, invalid(fmt.Sprintf("The time on line %d is outside the track.", i+1))
			}
			if t < last {
				return nil, invalid(fmt.Sprintf("The time on line %d is earlier than the line before it.", i+1))
			}
			last, line.TimeMs = t, &t
		}
		out = append(out, line)
	}
	// Blank lines at either end carry nothing.
	for len(out) > 0 && out[0].Text == "" {
		out = out[1:]
	}
	for len(out) > 0 && out[len(out)-1].Text == "" {
		out = out[:len(out)-1]
	}
	switch {
	case len(out) == 0:
		return nil, invalid("Enter the lyrics, or remove them instead.")
	case len(out) > maxLyricLines:
		return nil, invalid(fmt.Sprintf("Lyrics can have at most %d lines.", maxLyricLines))
	case total > maxLyricsLen:
		return nil, invalid(fmt.Sprintf("Lyrics can have at most %d characters.", maxLyricsLen))
	}
	return out, nil
}

var errNoLyrics = &web.Error{Status: http.StatusNotFound, Code: "not_found", Message: "This track has no lyrics."}

// GET /api/tracks/{id}/lyrics: anyone, for a track the public can see.
func (m *Module) getLyrics(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	row, err := m.q.GetTrackLyrics(r.Context(), id)
	// An artist may read their own scheduled track's lyrics while playing it.
	own := err == nil && web.IdentityFrom(r.Context()).ArtistID == row.ArtistID
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (row.Status != StatusLive || row.ArtistSuspendedAt != nil || (!row.Released && !own))) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	l, ok := lyricsFrom(row.Lyrics)
	if !ok {
		return errNoLyrics
	}
	web.WriteJSON(w, http.StatusOK, l)
	return nil
}

// GET /api/artist/tracks/{id}/lyrics: the owner, whatever the track's status.
func (m *Module) getOwnLyrics(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	row, err := m.q.GetTrackLyrics(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.ArtistID != web.IdentityFrom(r.Context()).ArtistID) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	l, ok := lyricsFrom(row.Lyrics)
	if !ok {
		return errNoLyrics
	}
	web.WriteJSON(w, http.StatusOK, l)
	return nil
}

// PUT /api/artist/tracks/{id}/lyrics {lines} -> Lyrics
func (m *Module) putLyrics(w http.ResponseWriter, r *http.Request) error {
	me := web.IdentityFrom(r.Context()).ArtistID
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in struct {
		Lines []LyricLine `json:"lines"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Lines) > maxLyricLines*2 { // before trimming blank lines
		return invalid(fmt.Sprintf("Lyrics can have at most %d lines.", maxLyricLines))
	}
	t, err := m.ownTrack(r, id, me)
	if err != nil {
		return err
	}
	lines, err := cleanLyrics(in.Lines, t.DurationMs)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(storedLyrics{Lines: lines})
	if err != nil {
		return err
	}
	n, err := m.q.SetTrackLyrics(r.Context(), store.SetTrackLyricsParams{ID: id, ArtistID: me, Lyrics: raw})
	if err != nil {
		return err
	}
	if n == 0 {
		return web.ErrNotFound
	}
	if m.lyricsSaved != nil {
		// The lyrics are saved either way.
		if err := m.lyricsSaved(r.Context(), id); err != nil {
			m.d.Log.Error("catalog: lyrics-saved hook failed", "track", id, "err", err)
		}
	}
	web.WriteJSON(w, http.StatusOK, Lyrics{Lines: lines, Synced: synced(lines)})
	return nil
}

// DELETE /api/artist/tracks/{id}/lyrics
func (m *Module) deleteLyrics(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	n, err := m.q.SetTrackLyrics(r.Context(), store.SetTrackLyricsParams{ID: id, ArtistID: web.IdentityFrom(r.Context()).ArtistID})
	if err != nil {
		return err
	}
	if n == 0 {
		return web.ErrNotFound
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
