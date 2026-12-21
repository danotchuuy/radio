package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Transcriber hears the words sung in a track.
type Transcriber interface {
	// Transcribe reads the audio file src and returns the units heard, in
	// order, with when each started. workDir is scratch space it may use.
	// prompt, when not empty, is text the singing is likely to contain.
	Transcribe(ctx context.Context, src, workDir, prompt string) ([]heardUnit, error)
}

// errSyncUnavailable marks a deployment problem: the recogniser or its model
// is missing. Retrying will not help until someone fixes the worker.
var errSyncUnavailable = errors.New("media: automatic lyric sync is not available on this worker")

// whisperTranscriber turns the track into 16 kHz mono with ffmpeg, then runs
// whisper.cpp's command-line program with DTW token timestamps.
type whisperTranscriber struct {
	FFmpeg, Whisper, Model, DTW, Language string
	Threads                               int
}

// dtwPresets are the --dtw values whisper-cli knows (examples/cli/cli.cpp).
var dtwPresets = map[string]bool{
	"tiny": true, "tiny.en": true, "base": true, "base.en": true, "small": true, "small.en": true,
	"medium": true, "medium.en": true, "large.v1": true, "large.v2": true, "large.v3": true, "large.v3.turbo": true,
}

var quantSuffix = regexp.MustCompile(`-q\d.*$`)

// dtwPreset works out the --dtw preset from a model file name, as the
// whisper.cpp download script names them: ggml-small.bin is "small",
// ggml-base.en-q5_1.bin is "base.en", ggml-large-v3-turbo.bin is
// "large.v3.turbo". It returns "" when the name says nothing it knows.
func dtwPreset(modelPath string) string {
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(modelPath), "ggml-"), ".bin")
	name = quantSuffix.ReplaceAllString(name, "")
	name = strings.ReplaceAll(name, "-", ".")
	if dtwPresets[name] {
		return name
	}
	return ""
}

// whisperArgs builds the whisper-cli command line. Flash attention is turned
// off because whisper.cpp skips DTW timestamps when it is on (v1.9.6 enables
// it by default, without a warning).
func (w whisperTranscriber) whisperArgs(wav, outBase, prompt string) []string {
	lang := w.Language
	if lang == "" {
		lang = "auto"
	}
	args := []string{
		"-m", w.Model, "-f", wav, "-l", lang, "-t", strconv.Itoa(max(w.Threads, 1)),
		"-nfa", "-ojf", "-of", outBase, "-np",
	}
	if w.DTW != "" {
		args = append(args, "--dtw", w.DTW)
	}
	if prompt != "" {
		args = append(args, "--prompt", prompt)
	}
	return args
}

func (w whisperTranscriber) Transcribe(ctx context.Context, src, workDir, prompt string) ([]heardUnit, error) {
	if _, err := os.Stat(w.Model); err != nil {
		return nil, fmt.Errorf("%w: model: %v", errSyncUnavailable, err)
	}
	wav := filepath.Join(workDir, "speech.wav")
	if err := run(ctx, w.FFmpeg, "-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-i", src, "-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-af", "highpass=f=80",
		"-c:a", "pcm_s16le", wav); err != nil {
		return nil, fmt.Errorf("ffmpeg: %w", err)
	}
	outBase := filepath.Join(workDir, "heard")
	if err := run(ctx, w.Whisper, w.whisperArgs(wav, outBase, prompt)...); err != nil {
		return nil, fmt.Errorf("whisper: %w", err)
	}
	b, err := os.ReadFile(outBase + ".json")
	if err != nil {
		return nil, fmt.Errorf("whisper wrote no output: %w", err)
	}
	return parseWhisperJSON(b)
}

// run runs a program. A program that cannot be started at all is a
// deployment problem; one that runs and fails says why on stderr.
func run(ctx context.Context, path string, args ...string) error {
	cmd := exec.CommandContext(ctx, path, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("%s: %s", filepath.Base(path), lastLines(stderr.String(), 3))
	}
	return fmt.Errorf("%w: %v", errSyncUnavailable, err)
}

// whisper-cli's full JSON output (-ojf), only the parts used here.
type whisperOutput struct {
	Transcription []struct {
		Text    string `json:"text"`
		Offsets struct {
			From int `json:"from"`
			To   int `json:"to"`
		} `json:"offsets"`
		Tokens []struct {
			Text    string `json:"text"`
			Offsets struct {
				From int `json:"from"`
			} `json:"offsets"`
			TDTW *int `json:"t_dtw"` // centiseconds; -1 when DTW was not computed
		} `json:"tokens"`
	} `json:"transcription"`
}

// parseWhisperJSON turns whisper-cli's output into heard units, each timed
// by the token it starts in: the DTW time when there is one, else the
// token's own (rougher) start.
func parseWhisperJSON(b []byte) ([]heardUnit, error) {
	var out whisperOutput
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("whisper output: %w", err)
	}
	var units []heardUnit
	for _, seg := range out.Transcription {
		// Every byte of the segment's text with the time of its token.
		var text strings.Builder
		var at []int
		for _, tok := range seg.Tokens {
			if strings.HasPrefix(tok.Text, "[_") && strings.HasSuffix(tok.Text, "]") {
				continue // [_BEG_], [_TT_150] and the like
			}
			ms := tok.Offsets.From
			if tok.TDTW != nil && *tok.TDTW >= 0 {
				ms = *tok.TDTW * 10
			}
			text.WriteString(tok.Text)
			for range len(tok.Text) {
				at = append(at, ms)
			}
		}
		s := text.String()
		if s != seg.Text {
			// Tokens can split a character between them, and then their
			// texts do not add up to the segment's. Spread the segment's
			// time over its text instead.
			s, at = seg.Text, make([]int, len(seg.Text))
			span := seg.Offsets.To - seg.Offsets.From
			for i := range at {
				at[i] = seg.Offsets.From + span*i/max(len(seg.Text), 1)
			}
		}
		splitUnits(s, func(u string, i int) { units = append(units, heardUnit{Text: u, Ms: at[i]}) })
	}
	return units, nil
}

// lyricsPrompt is the start of the lyrics, given to the recogniser as words
// it is likely to hear. whisper keeps at most about 220 tokens of prompt.
func lyricsPrompt(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if b.Len()+len(l) > 600 {
			break
		}
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		b.WriteString(l)
	}
	return b.String()
}
