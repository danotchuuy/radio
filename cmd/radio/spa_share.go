package main

import (
	"bytes"
	"context"
	"html"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/danotchuuy/radio/internal/catalog"
)

// sharer looks up the link preview of a public page path; nil, nil when the
// path has none.
type sharer func(ctx context.Context, path string) (*catalog.Share, error)

// shareTitle is the placeholder in index.html that link-preview tags replace.
const shareTitle = "<title>Loading…</title>"

// withShareTags returns index.html with Open Graph and Twitter card tags for s.
// Crawlers that build link previews read these without running scripts; the
// app replaces the title as usual once it loads.
func withShareTags(page []byte, s *catalog.Share, siteName, baseURL string) []byte {
	if s == nil || !bytes.Contains(page, []byte(shareTitle)) {
		return page
	}
	var b strings.Builder
	esc := html.EscapeString
	meta := func(attr, key, value string) {
		b.WriteString(`<meta ` + attr + `="` + key + `" content="` + esc(value) + `" />` + "\n    ")
	}
	title := s.Title
	if siteName != "" {
		title += " · " + siteName
	}
	b.WriteString("<title>" + esc(title) + "</title>\n    ")
	url := baseURL + s.Path
	b.WriteString(`<link rel="canonical" href="` + esc(url) + `" />` + "\n    ")
	meta("name", "description", s.Description)
	meta("property", "og:type", s.Kind)
	meta("property", "og:title", s.Title)
	meta("property", "og:description", s.Description)
	meta("property", "og:url", url)
	if siteName != "" {
		meta("property", "og:site_name", siteName)
	}
	card := "summary"
	if s.ImageURL != nil {
		meta("property", "og:image", *s.ImageURL)
		meta("property", "og:image:alt", "Artwork for "+s.Title)
		meta("name", "twitter:image", *s.ImageURL)
		card = "summary_large_image"
	}
	if s.AudioURL != nil {
		meta("property", "og:audio", *s.AudioURL)
		meta("property", "og:audio:type", "audio/mpeg")
	}
	meta("name", "twitter:card", card)
	meta("name", "twitter:title", s.Title)
	meta("name", "twitter:description", s.Description)
	return bytes.Replace(page, []byte(shareTitle), []byte(strings.TrimSpace(b.String())), 1)
}

// serveShared serves index.html with the link-preview tags of the page at p,
// or reports false when p has none, so the caller serves the plain shell.
func serveShared(w http.ResponseWriter, r *http.Request, dist fs.FS, share sharer, siteName, baseURL string) bool {
	if share == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	s, err := share(ctx, r.URL.Path)
	if err != nil {
		// A preview is a nicety: on a database hiccup serve the plain page.
		slog.WarnContext(r.Context(), "share preview", "path", r.URL.Path, "err", err)
		return false
	}
	if s == nil {
		return false
	}
	page, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		return false
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(withShareTags(page, s, siteName, baseURL))
	}
	return true
}
