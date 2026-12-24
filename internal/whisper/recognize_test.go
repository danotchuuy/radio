package whisper

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// speechOf writes a 16 kHz mono 16-bit WAV of stretches, each a duration and
// an amplitude (a fraction of full scale) of a 440 Hz tone; 0 is silence. A
// LIST chunk before the samples checks that other chunks are skipped.
func speechOf(t *testing.T, stretches ...struct {
	ms  int
	amp float64
}) string {
	t.Helper()
	var pcm []byte
	n := 0
	for _, s := range stretches {
		for range s.ms * 16 {
			v := int16(s.amp * 32767 * math.Sin(2*math.Pi*440*float64(n)/16000))
			pcm = binary.LittleEndian.AppendUint16(pcm, uint16(v))
			n++
		}
	}
	var b []byte
	b = append(b, "RIFF"...)
	b = binary.LittleEndian.AppendUint32(b, uint32(4+24+12+8+len(pcm)))
	b = append(b, "WAVEfmt "...)
	b = binary.LittleEndian.AppendUint32(b, 16)
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = binary.LittleEndian.AppendUint32(b, 16000)
	b = binary.LittleEndian.AppendUint32(b, 32000)
	b = binary.LittleEndian.AppendUint16(b, 2)
	b = binary.LittleEndian.AppendUint16(b, 16)
	b = append(b, "LIST"...)
	b = binary.LittleEndian.AppendUint32(b, 4)
	b = append(b, "INFO"...)
	b = append(b, "data"...)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(pcm)))
	b = append(b, pcm...)
	p := filepath.Join(t.TempDir(), "speech.wav")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type stretch = struct {
	ms  int
	amp float64
}

// 0-10 s an instrumental intro (the vocals stem silent), 10-20 s singing,
// 20-30 s silent again, with a little bleed.
func introSongSpeech(t *testing.T) string {
	return speechOf(t, stretch{10_000, 0.0005}, stretch{10_000, 0.3}, stretch{10_000, 0.0005})
}

func TestGateSilence(t *testing.T) {
	speech := introSongSpeech(t)
	units := []Unit{
		{Text: "thank", Ms: 2_000}, {Text: "you", Ms: 2_400}, // invented over the intro
		{Text: "rain", Ms: 9_500},                           // sung just as the vocals start: DTW runs late, so kept
		{Text: "on", Ms: 12_000}, {Text: "the", Ms: 19_800}, // sung
		{Text: "window", Ms: 25_000}, // invented over the outro
	}
	kept, gated, err := gateSilence(speech, units)
	if err != nil {
		t.Fatal(err)
	}
	var words []string
	for _, u := range kept {
		words = append(words, u.Text)
	}
	if got := strings.Join(words, " "); got != "rain on the" || gated != 3 {
		t.Errorf("kept %q, gated %d", got, gated)
	}

	// A whole track of near-silence is not singing, however quiet the
	// loudest part is.
	quiet := speechOf(t, stretch{5_000, 0.0005})
	if kept, gated, _ := gateSilence(quiet, []Unit{{Text: "hello", Ms: 1000}}); len(kept) != 0 || gated != 1 {
		t.Errorf("near-silence kept %v", kept)
	}

	if _, _, err := gateSilence(testWAV(t, 0)[:0]+"missing.wav", units); err == nil {
		t.Error("a missing file was read")
	}
	stereo := filepath.Join(t.TempDir(), "stereo.wav")
	b, _ := os.ReadFile(testWAV(t, 100))
	binary.LittleEndian.PutUint16(b[22:], 2)
	_ = os.WriteFile(stereo, b, 0o600)
	if _, _, err := gateSilence(stereo, units); err == nil {
		t.Error("a stereo file was read as speech")
	}
}

// fakeSeparator writes a fixed speech file as the vocals, or fails.
type fakeSeparator struct {
	vocals string // copied to the output
	err    error
	block  bool // wait until the context ends
	calls  int
	music  string
}

func (f *fakeSeparator) Separate(ctx context.Context, music, vocals, _ string) error {
	f.calls++
	b, _ := os.ReadFile(music)
	f.music = string(b)
	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}
	if f.err != nil {
		return f.err
	}
	data, err := os.ReadFile(f.vocals)
	if err != nil {
		return err
	}
	return os.WriteFile(vocals, data, 0o600)
}

func (f *fakeSeparator) Check() error { return f.err }

// recordingHearer remembers which speech file it heard.
type recordingHearer struct {
	units []Unit
	heard string
}

func (h *recordingHearer) Hear(_ context.Context, wav, _ string, _ string) ([]Unit, error) {
	b, _ := os.ReadFile(wav)
	h.heard = string(b)
	return h.units, nil
}

func TestLocalRecognizeSeparated(t *testing.T) {
	mix := testWAV(t, 1000) // the track; the fake ffmpeg passes it through
	vocals := introSongSpeech(t)
	h := &recordingHearer{units: []Unit{{Text: "thank", Ms: 2_000}, {Text: "rain", Ms: 12_000}}}
	sep := &fakeSeparator{vocals: vocals}
	l := Local{FFmpeg: fakeFFmpeg(t), Hearer: h, Separator: sep}

	got, err := l.Recognize(context.Background(), mix, t.TempDir(), "rain")
	if err != nil {
		t.Fatal(err)
	}
	mixData, _ := os.ReadFile(mix)
	vocalsData, _ := os.ReadFile(vocals)
	if sep.calls != 1 || sep.music != string(mixData) {
		t.Errorf("separator got the wrong music")
	}
	if h.heard != string(vocalsData) {
		t.Error("whisper did not hear the separated vocals")
	}
	if got.Separation != SeparatedVocals || got.SeparationError != "" || got.Gated != 1 || len(got.Units) != 1 || got.Units[0].Text != "rain" {
		t.Errorf("heard %+v", got)
	}
}

func TestLocalRecognizeFallback(t *testing.T) {
	mix := testWAV(t, 1000)
	mixData, _ := os.ReadFile(mix)
	units := []Unit{{Text: "rain", Ms: 12_000}}

	t.Run("separation fails", func(t *testing.T) {
		h := &recordingHearer{units: units}
		l := Local{FFmpeg: fakeFFmpeg(t), Hearer: h, Separator: &fakeSeparator{err: errors.New("demucs: out of memory")}}
		got, err := l.Recognize(context.Background(), mix, t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		if h.heard != string(mixData) {
			t.Error("the full mix was not heard")
		}
		if got.Separation != FullMix || got.SeparationError != "demucs: out of memory" || len(got.Units) != 1 || got.Gated != 0 {
			t.Errorf("heard %+v", got)
		}
	})

	t.Run("the program is missing", func(t *testing.T) {
		h := &recordingHearer{units: units}
		l := Local{FFmpeg: fakeFFmpeg(t), Hearer: h, Separator: Demucs{Path: "/nonexistent/demucs", Model: "/nonexistent/model.bin"}}
		got, err := l.Recognize(context.Background(), mix, t.TempDir(), "")
		if err != nil || got.Separation != FullMix || !strings.Contains(got.SeparationError, "model") {
			t.Errorf("heard %+v, %v", got, err)
		}
	})

	t.Run("separation times out", func(t *testing.T) {
		h := &recordingHearer{units: units}
		l := Local{FFmpeg: fakeFFmpeg(t), Hearer: h, Separator: &fakeSeparator{block: true}, SeparateTimeout: 50 * time.Millisecond}
		got, err := l.Recognize(context.Background(), mix, t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		if got.Separation != FullMix || !strings.Contains(got.SeparationError, "longer than 50ms") || h.heard != string(mixData) {
			t.Errorf("heard %+v", got)
		}
	})

	t.Run("the job is stopped", func(t *testing.T) {
		h := &recordingHearer{units: units}
		l := Local{FFmpeg: fakeFFmpeg(t), Hearer: h, Separator: &fakeSeparator{block: true}}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if _, err := l.Recognize(ctx, mix, t.TempDir(), ""); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a stopped job fell back: %v", err)
		}
		if h.heard != "" {
			t.Error("whisper ran after the job was stopped")
		}
	})

	t.Run("separation off", func(t *testing.T) {
		h := &recordingHearer{units: units}
		got, err := Local{FFmpeg: fakeFFmpeg(t), Hearer: h}.Recognize(context.Background(), mix, t.TempDir(), "")
		if err != nil || got.Separation != "" || h.heard != string(mixData) {
			t.Errorf("heard %+v, %v", got, err)
		}
	})
}

// Through the service: the worker learns whether separation was used.
func TestServiceSeparation(t *testing.T) {
	h := &recordingHearer{units: []Unit{{Text: "rain", Ms: 12_000}}}
	url := serveRecognizer(t, Local{FFmpeg: fakeFFmpeg(t), Hearer: h, Separator: &fakeSeparator{err: errors.New("no model")}})
	got, err := client(t, url, testToken).Recognize(context.Background(), testWAV(t, 1000), t.TempDir(), "")
	if err != nil || got.Separation != FullMix || got.SeparationError != "no model" || len(got.Units) != 1 {
		t.Errorf("heard %+v, %v", got, err)
	}
}

func serveRecognizer(t *testing.T, r Local) string {
	t.Helper()
	return serveWith(t, &Server{Hearer: r.Hearer, Recognizer: r, Token: testToken, SeparationCheck: r.SeparationCheck})
}

// Demucs runs demucs_mt.cpp.main as model, input, output directory and
// threads, and takes the vocals from target_3_vocals.wav.
func TestDemucs(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "demucs_mt.cpp.main")
	log := filepath.Join(dir, "args")
	script := "#!/bin/sh\necho \"$# $1 $4 $OMP_NUM_THREADS\" > " + log + "\nprintf vocals > \"$3/target_3_vocals.wav\"\nprintf drums > \"$3/target_0_drums.wav\"\n"
	if err := os.WriteFile(prog, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(dir, "ggml-model-htdemucs-4s-f16.bin")
	_ = os.WriteFile(model, []byte("m"), 0o600)
	d := Demucs{Path: prog, Model: model, Threads: 6}
	if err := d.Check(); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	out := filepath.Join(work, "vocals.wav")
	if err := d.Separate(context.Background(), testWAV(t, 100), out, work); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != "vocals" {
		t.Errorf("vocals %q", b)
	}
	if b, _ := os.ReadFile(log); strings.TrimSpace(string(b)) != "4 "+model+" 2 3" {
		t.Errorf("ran with %q", b)
	}
	if _, err := os.Stat(filepath.Join(work, "stems")); !os.IsNotExist(err) {
		t.Error("the other stems were left behind")
	}

	// A program that writes no vocals is a failure.
	_ = os.WriteFile(prog, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if err := d.Separate(context.Background(), testWAV(t, 100), out, t.TempDir()); err == nil {
		t.Error("no vocals accepted")
	}
	if err := (Demucs{Path: prog, Model: filepath.Join(dir, "missing.bin")}).Check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("missing model: %v", err)
	}
}

func TestDemucsSplit(t *testing.T) {
	for threads, want := range map[int][2]int{0: {1, 1}, 1: {1, 1}, 2: {1, 2}, 4: {1, 4}, 6: {2, 3}, 8: {2, 4}, 12: {4, 3}, 16: {5, 3}} {
		if p, b := demucsSplit(threads); p != want[0] || b != want[1] {
			t.Errorf("%d threads: %d pieces × %d, want %v", threads, p, b, want)
		}
	}
}
