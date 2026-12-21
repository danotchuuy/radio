package config

import "testing"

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
