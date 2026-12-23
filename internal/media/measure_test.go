package media

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danotchuuy/radio/internal/lyricmarks"
	"github.com/danotchuuy/radio/internal/whisper"
)

// TestLyricSyncMeasure measures automatic sync on real songs, as the worker
// runs it, and counts lines the way the features doc does: lines placed with
// confidence, marked Check, and not placed. Blank lines and section labels
// are not lyric lines. Run it inside the lyrics image (ffmpeg, whisper-cli,
// demucs.cpp):
//
//	RADIO_MEASURE_DIR      songs as <name>.<flac|wav|mp3|m4a> with lyrics in <name>.txt
//	RADIO_WHISPER_MODEL    a ggml whisper model
//	RADIO_SEPARATION_MODEL a demucs.cpp model; empty: no separation
//	RADIO_SEPARATOR        optional: a separation program (whisper.Command) instead of demucs.cpp
//	RADIO_THREADS          threads for both (default 6)
//	RADIO_MEASURE_OUT      optional: write the results there as JSON
//
// Or through a running lyrics service, as the worker calls it (the service's
// own settings then decide the model and separation):
//
//	RADIO_LYRICS_URL, RADIO_LYRICS_TOKEN  the service's address and token
func TestLyricSyncMeasure(t *testing.T) {
	dir, model := os.Getenv("RADIO_MEASURE_DIR"), os.Getenv("RADIO_WHISPER_MODEL")
	service := os.Getenv("RADIO_LYRICS_URL")
	if dir == "" || (model == "" && service == "") {
		t.Skip("RADIO_MEASURE_DIR and RADIO_WHISPER_MODEL (or RADIO_LYRICS_URL) are not set")
	}
	threads := 6
	if n, err := strconv.Atoi(os.Getenv("RADIO_THREADS")); err == nil && n > 0 {
		threads = n
	}
	local := whisper.Local{
		FFmpeg: "ffmpeg",
		Hearer: whisper.Runner{Path: envOr("WHISPER_PATH", "whisper-cli"), Model: model, DTW: whisper.DTWPreset(model), Language: "auto", Threads: threads},
	}
	timed := &timedSeparator{}
	if sm := os.Getenv("RADIO_SEPARATION_MODEL"); sm != "" {
		timed.Separator = whisper.Demucs{Path: envOr("DEMUCS_PATH", "demucs_mt.cpp.main"), Model: sm, Threads: threads}
		if prog := os.Getenv("RADIO_SEPARATOR"); prog != "" {
			timed.Separator = whisper.Command{Path: prog, Model: sm, Threads: threads}
		}
		local.Separator = timed
	}
	var recognizer whisper.Recognizer = local
	if service != "" {
		recognizer = whisper.Client{URL: service, Token: os.Getenv("RADIO_LYRICS_TOKEN"), FFmpeg: envOr("FFMPEG_PATH", "ffmpeg")}
		model = "service at " + service
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		Song, Model, Separation, SeparationError         string
		Seconds, SeparationSeconds                       float64
		Lines, Confident, Check, NotPlaced, Heard, Gated int
		Error                                            string `json:",omitempty"`
	}
	var results []result
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if ext == ".txt" || e.IsDir() {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ext)
		text, err := os.ReadFile(filepath.Join(dir, name+".txt"))
		if err != nil {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n")
		sung := make([]string, len(lines))
		for i, l := range lines {
			sung[i] = lyricmarks.Sung(l)
		}
		timed.seconds = 0
		work := t.TempDir()
		start := time.Now()
		heard, err := recognizer.Recognize(context.Background(), filepath.Join(dir, e.Name()), work, whisper.Prompt(sung))
		r := result{Song: name, Model: filepath.Base(model), Seconds: time.Since(start).Seconds(), SeparationSeconds: timed.seconds,
			Separation: heard.Separation, SeparationError: heard.SeparationError, Heard: len(heard.Units), Gated: heard.Gated}
		var got []LineSuggestion
		if err == nil {
			got, err = alignLyrics(lines, heard.Units)
		}
		for i := range lines {
			if sung[i] == "" {
				continue
			}
			r.Lines++
			switch {
			case err != nil || got[i].TimeMs == nil:
				r.NotPlaced++
			case got[i].Sure:
				r.Confident++
			default:
				r.Check++
			}
		}
		if err != nil {
			r.Error = err.Error()
		}
		t.Logf("%-36s %-26s sep=%-8s %6.1f s (separation %5.1f s)  %d lines: %d confident, %d Check, %d not placed  [heard %d, gated %d] %s %s",
			name, r.Model, orDash(r.Separation), r.Seconds, r.SeparationSeconds, r.Lines, r.Confident, r.Check, r.NotPlaced, r.Heard, r.Gated, r.SeparationError, r.Error)
		results = append(results, r)
	}
	if out := os.Getenv("RADIO_MEASURE_OUT"); out != "" {
		b, _ := json.MarshalIndent(results, "", "  ")
		if err := os.WriteFile(out, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// timedSeparator times the separation it wraps.
type timedSeparator struct {
	whisper.Separator
	seconds float64
}

func (s *timedSeparator) Separate(ctx context.Context, music, vocals, workDir string) error {
	start := time.Now()
	defer func() { s.seconds = time.Since(start).Seconds() }()
	return s.Separator.Separate(ctx, music, vocals, workDir)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
