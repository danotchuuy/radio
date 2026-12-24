package catalog

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func ms(v int32) *int32 { return &v }

func TestCleanLyrics(t *testing.T) {
	lines, err := cleanLyrics([]LyricLine{
		{Text: ""}, {Text: "  First\tline  ", TimeMs: ms(1000)}, {Text: "", TimeMs: ms(1500)},
		{Text: "Second\x07", TimeMs: ms(2000)}, {Text: ""}, {Text: ""},
	}, 180_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || lines[0].Text != "First line" || lines[1].Text != "" || lines[1].TimeMs != nil || lines[2].Text != "Second" {
		t.Fatalf("lines = %+v", lines)
	}
	if !synced(lines) {
		t.Error("every non-empty line has a time, so they are synced")
	}
	if synced([]LyricLine{{Text: "a", TimeMs: ms(1)}, {Text: "b"}}) || synced([]LyricLine{{Text: ""}}) {
		t.Error("partly timed or empty lyrics are not synced")
	}

	for name, in := range map[string][]LyricLine{
		"empty":      {{Text: "  "}},
		"backwards":  {{Text: "a", TimeMs: ms(5000)}, {Text: "b", TimeMs: ms(4000)}},
		"negative":   {{Text: "a", TimeMs: ms(-1)}},
		"past end":   {{Text: "a", TimeMs: ms(180_000 + lyricTimeSlackMs + 1)}},
		"long line":  {{Text: strings.Repeat("x", maxLyricLineLen+1)}},
		"many lines": make([]LyricLine, 0),
	} {
		if name == "many lines" {
			for i := 0; i <= maxLyricLines; i++ {
				in = append(in, LyricLine{Text: "la"})
			}
		}
		if _, err := cleanLyrics(in, 180_000); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A section label is not sung: its time is dropped, and it does not stop
	// the lyrics counting as synced.
	tagged, err := cleanLyrics([]LyricLine{{Text: "[Chorus]", TimeMs: ms(500)}, {Text: "a", TimeMs: ms(1000)}, {Text: "[whispered] b", TimeMs: ms(2000)}}, 180_000)
	if err != nil || tagged[0].TimeMs != nil || tagged[2].TimeMs == nil || !synced(tagged) {
		t.Errorf("tagged lyrics: %+v %v", tagged, err)
	}
	if synced([]LyricLine{{Text: "[Intro]"}}) {
		t.Error("only a section label counts as synced")
	}
	// With the length unknown (not converted yet), any later time is accepted.
	if _, err := cleanLyrics([]LyricLine{{Text: "a", TimeMs: ms(999_999)}}, 0); err != nil {
		t.Errorf("unknown length: %v", err)
	}
}

func TestLyricsRoutes(t *testing.T) {
	e := newEnv(t, 10)
	a := e.artist("alpha", "Alpha")
	other := e.artist("beta", "Beta")
	live := e.track(a, nil, "Live", "live", 1)
	draft := e.track(a, nil, "Draft", "pending_upload", 1)
	base := "/api/artist/tracks/" + live.String() + "/lyrics"

	e.want(404, e.do(anon, "GET", "/api/tracks/"+live.String()+"/lyrics", nil, nil), "no lyrics yet")
	var tr Track
	e.want(200, e.do(anon, "GET", "/api/tracks/"+live.String(), nil, &tr), "track")
	if tr.HasLyrics {
		t.Fatal("hasLyrics before any were added")
	}

	// Saving confirms lyrics found in the upload's tags (internal/media).
	var confirmed []uuid.UUID
	e.m.SetLyricsSavedHook(func(_ context.Context, id uuid.UUID) error {
		confirmed = append(confirmed, id)
		return nil
	})
	body := map[string]any{"lines": []LyricLine{{Text: "Hello", TimeMs: ms(500)}, {Text: ""}, {Text: "World", TimeMs: ms(1500)}}}
	e.want(404, e.do(other, "PUT", base, body, nil), "another artist's track")
	e.want(422, e.do(a, "PUT", base, map[string]any{"lines": []LyricLine{{Text: "b", TimeMs: ms(9)}, {Text: "a", TimeMs: ms(1)}}}, nil), "times going backwards")
	var got Lyrics
	e.want(200, e.do(a, "PUT", base, body, &got), "save")
	if !got.Synced || len(got.Lines) != 3 {
		t.Fatalf("saved = %+v", got)
	}
	if len(confirmed) != 1 || confirmed[0] != live {
		t.Fatalf("lyrics-saved hook calls: %v", confirmed)
	}

	var pub Lyrics
	e.want(200, e.do(anon, "GET", "/api/tracks/"+live.String()+"/lyrics", nil, &pub), "public lyrics")
	if !pub.Synced || pub.Lines[2].Text != "World" || *pub.Lines[2].TimeMs != 1500 {
		t.Fatalf("public = %+v", pub)
	}
	e.want(200, e.do(anon, "GET", "/api/tracks/"+live.String(), nil, &tr), "track")
	if !tr.HasLyrics {
		t.Fatal("hasLyrics not set")
	}
	var page ArtistPage
	e.want(200, e.do(anon, "GET", "/api/artists/alpha", nil, &page), "artist page")
	if len(page.Tracks) != 1 || !page.Tracks[0].HasLyrics {
		t.Fatalf("artist page tracks = %+v", page.Tracks)
	}

	// A track the public cannot see keeps its lyrics private, but its artist can edit them.
	dbase := "/api/artist/tracks/" + draft.String() + "/lyrics"
	e.want(200, e.do(a, "PUT", dbase, map[string]any{"lines": []LyricLine{{Text: "Unreleased words"}}}, &got), "save on a draft")
	if got.Synced {
		t.Fatal("untimed lyrics reported as synced")
	}
	e.want(404, e.do(anon, "GET", "/api/tracks/"+draft.String()+"/lyrics", nil, nil), "draft lyrics in public")
	e.want(200, e.do(a, "GET", dbase, nil, &got), "owner reads draft lyrics")
	e.want(404, e.do(other, "GET", dbase, nil, nil), "another artist reads draft lyrics")

	// Removing them.
	e.want(404, e.do(other, "DELETE", base, nil, nil), "another artist removes")
	e.want(204, e.do(a, "DELETE", base, nil, nil), "remove")
	e.want(404, e.do(anon, "GET", "/api/tracks/"+live.String()+"/lyrics", nil, nil), "removed")
}
