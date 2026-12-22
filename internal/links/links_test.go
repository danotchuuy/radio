package links

import "testing"

func TestOf(t *testing.T) {
	for raw, want := range map[string]string{
		"https://www.twitch.tv/someone":             Twitch,
		"https://m.twitch.tv/someone":               Twitch,
		"https://twitch.tv/someone":                 Twitch,
		"https://youtu.be/abc":                      YouTube,
		"https://music.youtube.com/channel/x":       YouTube,
		"https://www.YouTube.com/@band":             YouTube,
		"https://www.instagram.com/band/":           Instagram,
		"https://www.tiktok.com/@band":              TikTok,
		"https://theband.bandcamp.com/":             Bandcamp,
		"https://bandcamp.com/theband":              Bandcamp,
		"https://soundcloud.com/band":               SoundCloud,
		"https://open.spotify.com/artist/1":         Spotify,
		"https://bsky.app/profile/band.example":     Bluesky,
		"https://twitch.tv.evil.example/someone":    Website,
		"https://nottwitch.tv/someone":              Website,
		"https://evilbandcamp.com/x":                Website,
		"https://example.com/twitch.tv":             Website,
		"ftp://twitch.tv/x":                         Website,
		"not a url":                                 Website,
		"https://www.twitch.tv./trailing-dot-is-ok": Twitch,
	} {
		if got := Of(raw); got != want {
			t.Errorf("Of(%q) = %q, want %q", raw, got, want)
		}
	}
	for _, p := range append(Known, Website) {
		if Name(p) == "" {
			t.Errorf("no name for %s", p)
		}
	}
}
