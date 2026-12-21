package media

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// testdata/whisper-small-dtw.json is real whisper-cli v1.9.6 output (small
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

func TestParseWhisperJSON(t *testing.T) {
	b, err := os.ReadFile("testdata/whisper-small-dtw.json")
	if err != nil {
		t.Fatal(err)
	}
	heard, err := parseWhisperJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	var words []string
	for _, h := range heard {
		words = append(words, h.Text)
	}
	got := strings.Join(words, " ")
	want := "rain on the window counting the drops fine rain falling over the rooftops rain on the river the lamps are all low rain on the window counting the drops until the morning i will not go"
	if got != want {
		t.Fatalf("heard %q", got)
	}
	// DTW times, not the tokens' own: the first word was sung at 2.0 s, which
	// the plain token time puts at 0.
	if heard[0].Ms < 1800 || heard[0].Ms > 2600 {
		t.Errorf("first word at %d ms; the DTW time was not used", heard[0].Ms)
	}
	for i := 1; i < len(heard); i++ {
		if heard[i].Ms < heard[i-1].Ms {
			t.Errorf("times go backwards at %q", heard[i].Text)
		}
	}
	if _, err := parseWhisperJSON([]byte("not json")); err == nil {
		t.Error("garbage accepted")
	}
}

func TestAlignFixture(t *testing.T) {
	b, _ := os.ReadFile("testdata/whisper-small-dtw.json")
	heard, err := parseWhisperJSON(b)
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

func heardOf(s string, startMs, stepMs int) []heardUnit {
	var out []heardUnit
	for i, w := range strings.Fields(s) {
		out = append(out, heardUnit{Text: w, Ms: startMs + i*stepMs})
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
		heard := []heardUnit{{"雨", 1000}, {"の", 1200}, {"窓", 1400}, {"朝", 5000}, {"まで", 5200}}
		var hu []heardUnit
		for _, h := range heard {
			splitUnits(h.Text, func(u string, _ int) { hu = append(hu, heardUnit{u, h.Ms}) })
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
		heard := []heardUnit{{"bravo", 500}, {"alpha", 2000}, {"charlie", 4000}}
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

func TestSplitUnits(t *testing.T) {
	var got []string
	splitUnits("Don't stop — Rock'n'Roll, ÉTÉ 2024!", func(u string, _ int) { got = append(got, u) })
	if want := []string{"dont", "stop", "rocknroll", "été", "2024"}; !slices.Equal(got, want) {
		t.Errorf("units %q, want %q", got, want)
	}
}

func TestDTWPreset(t *testing.T) {
	for model, want := range map[string]string{
		"/models/ggml-small.bin":           "small",
		"ggml-base.en.bin":                 "base.en",
		"ggml-base.en-q5_1.bin":            "base.en",
		"ggml-large-v3-turbo.bin":          "large.v3.turbo",
		"ggml-large-v3-turbo-q8_0.bin":     "large.v3.turbo",
		"/srv/models/ggml-medium-q5_0.bin": "medium",
		"my-finetune.bin":                  "",
	} {
		if got := dtwPreset(model); got != want {
			t.Errorf("dtwPreset(%q) = %q, want %q", model, got, want)
		}
	}
}

func TestWhisperArgs(t *testing.T) {
	w := whisperTranscriber{Model: "/m/ggml-small.bin", DTW: "small", Threads: 6}
	args := strings.Join(w.whisperArgs("in.wav", "out", "some words"), " ")
	for _, want := range []string{"-m /m/ggml-small.bin", "-l auto", "-t 6", "-nfa", "-ojf", "-of out", "--dtw small", "--prompt some words"} {
		if !strings.Contains(args, want) {
			t.Errorf("args %q lack %q", args, want)
		}
	}
	if args := strings.Join((whisperTranscriber{Model: "m"}).whisperArgs("a", "b", ""), " "); strings.Contains(args, "--dtw") || strings.Contains(args, "--prompt") {
		t.Errorf("empty DTW or prompt still passed: %q", args)
	}
}

func TestLyricsPrompt(t *testing.T) {
	if got := lyricsPrompt([]string{" one ", "", "two"}); got != "one two" {
		t.Errorf("prompt %q", got)
	}
	long := make([]string, 100)
	for i := range long {
		long[i] = strings.Repeat("x", 50)
	}
	if got := lyricsPrompt(long); len(got) > 600 {
		t.Errorf("prompt is %d bytes", len(got))
	}
}

// TestWhisperReal runs the real ffmpeg and whisper-cli on the test track the
// fixture came from, and checks the suggested line times. It needs
// RADIO_WHISPER_MODEL (a ggml model file) and RADIO_WHISPER_AUDIO (the test
// track); run it inside the image, which has both programs.
func TestWhisperReal(t *testing.T) {
	model, audio := os.Getenv("RADIO_WHISPER_MODEL"), os.Getenv("RADIO_WHISPER_AUDIO")
	if model == "" || audio == "" {
		t.Skip("RADIO_WHISPER_MODEL and RADIO_WHISPER_AUDIO are not set")
	}
	w := whisperTranscriber{FFmpeg: "ffmpeg", Whisper: "whisper-cli", Model: model, DTW: dtwPreset(model), Threads: 4}
	heard, err := w.Transcribe(t.Context(), audio, t.TempDir(), lyricsPrompt(fixtureLines))
	if err != nil {
		t.Fatal(err)
	}
	got, err := alignLyrics(fixtureLines, heard)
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
