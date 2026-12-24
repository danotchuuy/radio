package config

import (
	"strings"
	"testing"

	"github.com/danotchuuy/radio/internal/whisper"
)

func TestLoadLyrics(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_NAME", "")
	t.Setenv("LYRICS_SYNC_MODEL", "/models/ggml-large-v3-turbo-q8_0.bin")
	t.Setenv("LYRICS_SYNC_TOKEN", "short")
	if _, err := LoadLyrics(); err == nil {
		t.Error("a short token was accepted")
	}
	t.Setenv("LYRICS_SYNC_TOKEN", "0123456789abcdef")
	c, err := LoadLyrics()
	if err != nil {
		t.Fatalf("lyrics mode needs no database or site: %v", err)
	}
	if c.ListenAddr != ":8090" || c.WhisperRunner().DTW != "large.v3.turbo" || c.WhisperRunner().Threads != 4 {
		t.Errorf("config %+v, runner %+v", c, c.WhisperRunner())
	}
	t.Setenv("LYRICS_SYNC_MODEL", "")
	if _, err := LoadLyrics(); err == nil {
		t.Error("no model was accepted")
	}
}

func TestLyricsAutoSyncEnabled(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		want bool
	}{
		{Config{}, false},
		{Config{LyricsSyncModel: "/m/ggml-small.bin"}, true},
		{Config{LyricsSyncURL: "http://lyrics-node:8090"}, true},
	} {
		if got := c.cfg.LyricsAutoSyncEnabled(); got != c.want {
			t.Errorf("%+v: %v", c.cfg, got)
		}
	}
}

// Separation is off without a model; with one it is demucs.cpp, or the
// program LYRICS_SYNC_SEPARATOR names (the Mac's bin/separate).
func TestLyricsSeparator(t *testing.T) {
	t.Setenv("LYRICS_SYNC_MODEL", "/m/ggml-large-v3-turbo.bin")
	t.Setenv("LYRICS_SYNC_TOKEN", "0123456789abcdef")
	t.Setenv("LYRICS_SYNC_THREADS", "8")
	t.Setenv("LYRICS_SYNC_SEPARATION_MODEL", "")
	t.Setenv("LYRICS_SYNC_SEPARATOR", "")
	c, err := LoadLyrics()
	if err != nil {
		t.Fatal(err)
	}
	if c.Separator() != nil {
		t.Errorf("separation on without a model: %#v", c.Separator())
	}

	t.Setenv("LYRICS_SYNC_SEPARATION_MODEL", "/m/htdemucs.bin")
	c, _ = LoadLyrics()
	if d, ok := c.Separator().(whisper.Demucs); !ok || d.Model != "/m/htdemucs.bin" || d.Threads != 8 || d.Path != "demucs_mt.cpp.main" {
		t.Errorf("demucs.cpp: %#v", c.Separator())
	}

	t.Setenv("LYRICS_SYNC_SEPARATION_MODEL", "/Users/me/radio-lyrics/models/spleeter-2stems")
	t.Setenv("LYRICS_SYNC_SEPARATOR", "/Users/me/radio-lyrics/bin/separate")
	t.Setenv("LYRICS_SYNC_SEPARATION_THREADS", "6")
	c, _ = LoadLyrics()
	want := whisper.Command{Path: "/Users/me/radio-lyrics/bin/separate", Model: "/Users/me/radio-lyrics/models/spleeter-2stems", Threads: 6}
	if got, ok := c.Separator().(whisper.Command); !ok || got != want {
		t.Errorf("separator program: %#v", c.Separator())
	}
}

func TestLyricsAllowFrom(t *testing.T) {
	t.Setenv("LYRICS_SYNC_MODEL", "/m/ggml-small.bin")
	t.Setenv("LYRICS_SYNC_TOKEN", "0123456789abcdef")
	t.Setenv("LYRICS_SYNC_ALLOW_FROM", "10.20.0.0/16, 192.168.1.7")
	if c, err := LoadLyrics(); err != nil || c.LyricsSyncAllowFrom != "10.20.0.0/16, 192.168.1.7" {
		t.Errorf("%v %+v", err, c)
	}
	t.Setenv("LYRICS_SYNC_ALLOW_FROM", "the LAN")
	if _, err := LoadLyrics(); err == nil || !strings.Contains(err.Error(), "LYRICS_SYNC_ALLOW_FROM") {
		t.Errorf("a bad list was accepted: %v", err)
	}
}
