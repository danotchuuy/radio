package whisper

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestParseWhisperJSON(t *testing.T) {
	b, err := os.ReadFile("testdata/whisper-small-dtw.json")
	if err != nil {
		t.Fatal(err)
	}
	heard, err := ParseJSON(b)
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
	if _, err := ParseJSON([]byte("not json")); err == nil {
		t.Error("garbage accepted")
	}
}

func TestSplitUnits(t *testing.T) {
	var got []string
	SplitUnits("Don't stop — Rock'n'Roll, ÉTÉ 2024!", func(u string, _ int) { got = append(got, u) })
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
		if got := DTWPreset(model); got != want {
			t.Errorf("DTWPreset(%q) = %q, want %q", model, got, want)
		}
	}
}

func TestWhisperArgs(t *testing.T) {
	w := Runner{Model: "/m/ggml-small.bin", DTW: "small", Threads: 6}
	args := strings.Join(w.args("in.wav", "out", "some words"), " ")
	for _, want := range []string{"-m /m/ggml-small.bin", "-l auto", "-t 6", "-nfa", "-ojf", "-of out", "--dtw small", "--prompt some words"} {
		if !strings.Contains(args, want) {
			t.Errorf("args %q lack %q", args, want)
		}
	}
	if args := strings.Join((Runner{Model: "m"}).args("a", "b", ""), " "); strings.Contains(args, "--dtw") || strings.Contains(args, "--prompt") {
		t.Errorf("empty DTW or prompt still passed: %q", args)
	}
}

func TestLyricsPrompt(t *testing.T) {
	if got := Prompt([]string{" one ", "", "two"}); got != "one two" {
		t.Errorf("prompt %q", got)
	}
	long := make([]string, 100)
	for i := range long {
		long[i] = strings.Repeat("x", 50)
	}
	if got := Prompt(long); len(got) > 600 {
		t.Errorf("prompt is %d bytes", len(got))
	}
}
