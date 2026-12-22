package main

import (
	"strings"
	"testing"

	"github.com/danotchuuy/radio/internal/catalog"
)

func TestWithShareTags(t *testing.T) {
	page := []byte("<head>\n    <title>Loading…</title>\n  </head>")
	img, audio := "https://media.test/art/a.jpg", "https://media.test/previews/x.mp3"
	s := &catalog.Share{Kind: "music.song", Title: `"Quotes" & <tags> — A`, Description: "A track · 3:05", ImageURL: &img, AudioURL: &audio, Path: "/tracks/x"}
	out := string(withShareTags(page, s, "Site", "https://site.test"))
	for _, want := range []string{
		`<title>&#34;Quotes&#34; &amp; &lt;tags&gt; — A · Site</title>`,
		`<meta property="og:title" content="&#34;Quotes&#34; &amp; &lt;tags&gt; — A" />`,
		`<meta property="og:type" content="music.song" />`,
		`<meta property="og:url" content="https://site.test/tracks/x" />`,
		`<link rel="canonical" href="https://site.test/tracks/x" />`,
		`<meta property="og:image" content="https://media.test/art/a.jpg" />`,
		`<meta property="og:audio" content="https://media.test/previews/x.mp3" />`,
		`<meta name="twitter:card" content="summary_large_image" />`,
		`<meta property="og:site_name" content="Site" />`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in\n%s", want, out)
		}
	}
	if strings.Contains(out, "Loading…") || strings.Count(out, "<title>") != 1 {
		t.Fatalf("title not replaced once:\n%s", out)
	}
	// No artwork: a small card. No placeholder: the page is left alone.
	s.ImageURL = nil
	if out := string(withShareTags(page, s, "", "https://site.test")); !strings.Contains(out, `content="summary"`) || strings.Contains(out, "og:site_name") {
		t.Fatalf("no image:\n%s", out)
	}
	if out := withShareTags([]byte("<title>Other</title>"), s, "Site", ""); string(out) != "<title>Other</title>" {
		t.Fatalf("changed a page without the placeholder: %s", out)
	}
}
