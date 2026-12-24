package media

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/danotchuuy/radio/internal/whisper"
)

// ../whisper/testdata/whisper-small-dtw.json is real whisper-cli v1.9.6 output (small
// model, --dtw small -nfa -ojf) for a test track: five spoken lines over a
// backing chord and pink noise, starting at 2.0, 7.0, 12.0, 17.5 and 22.5 s.
var fixtureLines = []string{
	"Rain on the window, counting the drops",
	"Fine rain falling over the rooftops",
	"",
	"Grey on the river, the lamps are all low",
	"Rain on the window, counting the drops",
	"Until the morning I will not go",
}
var fixtureStarts = []int{2000, 7000, -1, 12000, 17500, 22500}

func TestAlignFixture(t *testing.T) {
	b, _ := os.ReadFile("../whisper/testdata/whisper-small-dtw.json")
	heard, err := whisper.ParseJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := alignLyrics(fixtureLines, heard)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range fixtureStarts {
		s := got[i]
		if want < 0 {
			if s.TimeMs != nil || !s.Sure {
				t.Errorf("blank line %d: %+v", i, s)
			}
			continue
		}
		// Line 3 starts with "Grey", heard as "Rain": placed, but marked to check.
		if s.TimeMs == nil || s.Sure == (i == 3) {
			t.Fatalf("line %d: %+v", i, s)
		}
		if d := int(*s.TimeMs) - want; d < -300 || d > 300 {
			t.Errorf("line %d starts at %d ms, sung at %d ms", i, *s.TimeMs, want)
		}
	}
}

func heardOf(s string, startMs, stepMs int) []whisper.Unit {
	var out []whisper.Unit
	for i, w := range strings.Fields(s) {
		out = append(out, whisper.Unit{Text: w, Ms: startMs + i*stepMs})
	}
	return out
}

func times(s []LineSuggestion) (ts []int, sure []bool) {
	for _, x := range s {
		if x.TimeMs == nil {
			ts = append(ts, -1)
		} else {
			ts = append(ts, int(*x.TimeMs))
		}
		sure = append(sure, x.Sure)
	}
	return ts, sure
}

func TestAlignLyrics(t *testing.T) {
	t.Run("section labels and cues are not sung", func(t *testing.T) {
		// Whisper hears none of the tags; "chorus" in the lyrics must not
		// pull the match away from the heard words.
		heard := heardOf("one two three four", 0, 1000)
		got, err := alignLyrics([]string{"[Verse 1]", "one two", "", "[Chorus] [loud]", "[whispered] three four"}, heard)
		if err != nil {
			t.Fatal(err)
		}
		ts, sure := times(got)
		want := []int{-1, 0, -1, -1, 2000 - alignLeadMs}
		if !slices.Equal(ts, want) || !sure[0] || !sure[3] || !sure[4] {
			t.Errorf("times %v sure %v, want %v and labels sure", ts, sure, want)
		}
	})

	t.Run("misheard words still place the line", func(t *testing.T) {
		// "colour" heard as "color" (near match), "lamplight" as "lamp light".
		heard := heardOf("the colour of the sea lamp light on the water", 1000, 500)
		got, err := alignLyrics([]string{"The color of the sea", "Lamplight on the water"}, heard)
		if err != nil {
			t.Fatal(err)
		}
		ts, sure := times(got)
		if !slices.Equal(ts, []int{1000 - alignLeadMs, 3500 - alignLeadMs}) || !sure[0] || sure[1] {
			t.Errorf("times %v sure %v", ts, sure)
		}
	})

	t.Run("a first word heard as something else takes that word's time", func(t *testing.T) {
		heard := heardOf("one two three blah four five", 0, 1000)
		got, _ := alignLyrics([]string{"one two three", "hush four five"}, heard)
		ts, sure := times(got)
		if ts[1] != 3000-alignLeadMs || sure[1] {
			t.Errorf("times %v sure %v: want the second line at blah's time, marked to check", ts, sure)
		}
	})

	t.Run("a line not heard at all is left for the artist", func(t *testing.T) {
		heard := heardOf("first line here third line here", 0, 1000)
		got, _ := alignLyrics([]string{"first line here", "never sung at all", "third line here"}, heard)
		ts, sure := times(got)
		if ts[1] != -1 || sure[1] || ts[2] != 3000-alignLeadMs {
			t.Errorf("times %v sure %v", ts, sure)
		}
	})

	t.Run("a repeated chorus gets each repeat's own time", func(t *testing.T) {
		heard := heardOf("la la land verse words here la la land", 0, 1000)
		got, _ := alignLyrics([]string{"la la land", "verse words here", "la la land"}, heard)
		ts, _ := times(got)
		if !slices.Equal(ts, []int{0, 3000 - alignLeadMs, 6000 - alignLeadMs}) {
			t.Errorf("times %v", ts)
		}
	})

	t.Run("scripts without spaces match character by character", func(t *testing.T) {
		heard := []whisper.Unit{{Text: "雨", Ms: 1000}, {Text: "の", Ms: 1200}, {Text: "窓", Ms: 1400}, {Text: "朝", Ms: 5000}, {Text: "まで", Ms: 5200}}
		var hu []whisper.Unit
		for _, h := range heard {
			whisper.SplitUnits(h.Text, func(u string, _ int) { hu = append(hu, whisper.Unit{Text: u, Ms: h.Ms}) })
		}
		got, err := alignLyrics([]string{"雨の窓", "朝まで"}, hu)
		if err != nil {
			t.Fatal(err)
		}
		ts, _ := times(got)
		if !slices.Equal(ts, []int{1000 - alignLeadMs, 5000 - alignLeadMs}) {
			t.Errorf("times %v", ts)
		}
	})

	t.Run("lines that cannot be placed in order are marked to check", func(t *testing.T) {
		// Three lines; the middle one's only match comes before the first line's.
		heard := []whisper.Unit{{Text: "bravo", Ms: 500}, {Text: "alpha", Ms: 2000}, {Text: "charlie", Ms: 4000}}
		got, _ := alignLyrics([]string{"alpha", "bravo", "charlie"}, heard)
		ts, _ := times(got)
		for i := 1; i < len(ts); i++ {
			if ts[i] >= 0 && ts[i-1] >= 0 && ts[i] < ts[i-1] {
				t.Errorf("times go backwards: %v", ts)
			}
		}
	})

	t.Run("nothing heard, or nothing that matches", func(t *testing.T) {
		if _, err := alignLyrics([]string{"words"}, nil); !errors.Is(err, errNothingHeard) {
			t.Errorf("nothing heard: %v", err)
		}
		if _, err := alignLyrics([]string{"completely different"}, heardOf("thank you for watching", 0, 100)); !errors.Is(err, errNoMatch) {
			t.Errorf("no match: %v", err)
		}
	})
}

// TestWhisperReal runs the real ffmpeg and whisper-cli on the test track the
// fixture came from, and checks the suggested line times. It needs
// RADIO_WHISPER_AUDIO (the test track) and either RADIO_WHISPER_MODEL (a ggml
// model file, run here) or RADIO_LYRICS_URL and RADIO_LYRICS_TOKEN (a lyrics
// service). Run it inside the image, which has ffmpeg and whisper-cli.
func TestWhisperReal(t *testing.T) {
	model, audio, service := os.Getenv("RADIO_WHISPER_MODEL"), os.Getenv("RADIO_WHISPER_AUDIO"), os.Getenv("RADIO_LYRICS_URL")
	if (model == "" && service == "") || audio == "" {
		t.Skip("RADIO_WHISPER_AUDIO and RADIO_WHISPER_MODEL or RADIO_LYRICS_URL are not set")
	}
	var r whisper.Recognizer = whisper.Local{FFmpeg: "ffmpeg", Hearer: whisper.Runner{Path: "whisper-cli", Model: model, DTW: whisper.DTWPreset(model), Threads: 4}}
	if service != "" {
		// Through the lyrics service, as a worker with LYRICS_SYNC_URL does.
		r = whisper.Client{URL: service, Token: os.Getenv("RADIO_LYRICS_TOKEN"), FFmpeg: "ffmpeg"}
	}
	heard, err := recognizerTranscriber{r}.Transcribe(t.Context(), audio, t.TempDir(), whisper.Prompt(fixtureLines))
	if err != nil {
		t.Fatal(err)
	}
	got, err := alignLyrics(fixtureLines, heard.Units)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range fixtureStarts {
		if want < 0 {
			continue
		}
		if got[i].TimeMs == nil {
			t.Errorf("line %d not placed", i)
			continue
		}
		d := int(*got[i].TimeMs) - want
		t.Logf("line %d: %d ms (sung at %d, off by %+d), sure %v", i, *got[i].TimeMs, want, d, got[i].Sure)
		if d < -400 || d > 400 {
			t.Errorf("line %d is %+d ms off", i, d)
		}
	}
}
