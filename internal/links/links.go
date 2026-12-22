// Package links recognises artists' profile links to well-known platforms by
// their address, so pages can show each with its platform's icon. The platform
// is never stored: it is worked out from the URL whenever a link is shown.
package links

import (
	"net/url"
	"strings"
)

// Platform ids, as the API returns them. Website is any other address.
const (
	Twitch     = "twitch"
	YouTube    = "youtube"
	Instagram  = "instagram"
	TikTok     = "tiktok"
	Bandcamp   = "bandcamp"
	SoundCloud = "soundcloud"
	Spotify    = "spotify"
	Bluesky    = "bluesky"
	Website    = "website"
)

// Known lists the platforms in the order profile editors offer them.
var Known = []string{Twitch, YouTube, Instagram, TikTok, Bandcamp, SoundCloud, Spotify, Bluesky}

var names = map[string]string{
	Twitch: "Twitch", YouTube: "YouTube", Instagram: "Instagram", TikTok: "TikTok",
	Bandcamp: "Bandcamp", SoundCloud: "SoundCloud", Spotify: "Spotify", Bluesky: "Bluesky",
	Website: "Website",
}

// hosts maps an address's host, without "www." or "m.", to its platform.
var hosts = map[string]string{
	"twitch.tv":         Twitch,
	"youtube.com":       YouTube,
	"youtu.be":          YouTube,
	"music.youtube.com": YouTube,
	"instagram.com":     Instagram,
	"tiktok.com":        TikTok,
	"bandcamp.com":      Bandcamp,
	"soundcloud.com":    SoundCloud,
	"on.soundcloud.com": SoundCloud,
	"open.spotify.com":  Spotify,
	"spotify.link":      Spotify,
	"bsky.app":          Bluesky,
}

// Name is the platform's display name, used as a link's label when the artist
// gives none.
func Name(platform string) string { return names[platform] }

// Of returns the platform of an http(s) address, or Website.
func Of(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return Website
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	for _, p := range []string{"www.", "m."} {
		host = strings.TrimPrefix(host, p)
	}
	if p, ok := hosts[host]; ok {
		return p
	}
	// Artists' own Bandcamp pages are subdomains: name.bandcamp.com.
	if strings.HasSuffix(host, ".bandcamp.com") {
		return Bandcamp
	}
	return Website
}
