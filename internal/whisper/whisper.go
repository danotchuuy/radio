// Package whisper hears the words sung in a track, with when each starts,
// using whisper.cpp's command-line program. It runs either inside the worker
// (Runner) or as its own service on a faster machine (Server), which
// the worker then calls (Client). Both sides cut text into units the same way
// (SplitUnits), so what is heard can be matched against lyrics.
package whisper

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
	"unicode"
)

// Unit is one unit heard (a word, or one character in scripts written
// without spaces), lower-case, and when it started in milliseconds.
type Unit struct {
	Text string `json:"text"`
	Ms   int    `json:"ms"`
}

// Hearer hears the words in a speech file: 16 kHz mono 16-bit WAV (see
// SpeechWAV). workDir is scratch space. prompt, when not empty, is text the
// singing is likely to contain.
type Hearer interface {
	Hear(ctx context.Context, wav, workDir, prompt string) ([]Unit, error)
}

// ErrUnavailable marks a deployment problem: the program, its model or the
// service is missing or refuses us. Retrying will not help until someone
// fixes the set-up.
var ErrUnavailable = errors.New("whisper: automatic lyric sync is not available")

// ErrBadAudio marks a file whisper could not read.
var ErrBadAudio = errors.New("whisper: the audio could not be read")

// noSpaceScript reports scripts written without spaces between words: each
// character is a unit of its own.
func noSpaceScript(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// SplitUnits cuts s into lower-case units and calls emit with each and the
// byte offset where it starts. Apostrophes join ("don't" is "dont") and
// punctuation separates.
func SplitUnits(s string, emit func(unit string, at int)) {
	var b strings.Builder
	start := -1
	flush := func() {
		if b.Len() > 0 {
			emit(b.String(), start)
		}
		b.Reset()
		start = -1
	}
	for i, r := range s {
		switch {
		case r == '\'' || r == '’' || r == 'ʼ' || unicode.Is(unicode.Mn, r):
			continue
		case noSpaceScript(r):
			flush()
			emit(string(r), i)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if start < 0 {
				start = i
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			flush()
		}
	}
	flush()
}

// Prompt is the start of the lyrics, given to whisper as words it is likely
// to hear. whisper keeps at most about 220 tokens of prompt.
func Prompt(lines []string) string {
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

// SpeechWAV converts any audio file to what whisper reads: 16 kHz mono
// 16-bit WAV, with rumble below 80 Hz removed. A 4-minute track is about
// 7.5 MiB, so this is also what is sent to a remote service.
func SpeechWAV(ctx context.Context, ffmpeg, src, dst string) error {
	err := run(ctx, ffmpeg, "-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-i", src, "-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-af", "highpass=f=80",
		"-c:a", "pcm_s16le", dst)
	if err != nil && !errors.Is(err, ErrUnavailable) && ctx.Err() == nil {
		return fmt.Errorf("%w: ffmpeg: %v", ErrBadAudio, err)
	}
	return err
}

// Runner runs whisper-cli on this machine.
type Runner struct {
	Path     string // whisper-cli
	Model    string // a ggml model file
	DTW      string // --dtw preset; empty: no DTW (rough times)
	Language string // a code, or "auto"
	Threads  int
}

// dtwPresets are the --dtw values whisper-cli knows (examples/cli/cli.cpp).
var dtwPresets = map[string]bool{
	"tiny": true, "tiny.en": true, "base": true, "base.en": true, "small": true, "small.en": true,
	"medium": true, "medium.en": true, "large.v1": true, "large.v2": true, "large.v3": true, "large.v3.turbo": true,
}

var quantSuffix = regexp.MustCompile(`-q\d.*$`)

// DTWPreset works out the --dtw preset from a model file name, as the
// whisper.cpp download script names them: ggml-small.bin is "small",
// ggml-base.en-q5_1.bin is "base.en", ggml-large-v3-turbo.bin is
// "large.v3.turbo". It returns "" when the name says nothing it knows.
func DTWPreset(modelPath string) string {
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(modelPath), "ggml-"), ".bin")
	name = quantSuffix.ReplaceAllString(name, "")
	name = strings.ReplaceAll(name, "-", ".")
	if dtwPresets[name] {
		return name
	}
	return ""
}

// args builds the whisper-cli command line. Flash attention is turned off
// because whisper.cpp skips DTW timestamps when it is on (v1.9.6 enables it
// by default, without a warning).
func (r Runner) args(wav, outBase, prompt string) []string {
	lang := r.Language
	if lang == "" {
		lang = "auto"
	}
	args := []string{
		"-m", r.Model, "-f", wav, "-l", lang, "-t", strconv.Itoa(max(r.Threads, 1)),
		"-nfa", "-ojf", "-of", outBase, "-np",
	}
	if r.DTW != "" {
		args = append(args, "--dtw", r.DTW)
	}
	if prompt != "" {
		args = append(args, "--prompt", prompt)
	}
	return args
}

// Check reports whether the model and the program are there.
func (r Runner) Check() error {
	if _, err := os.Stat(r.Model); err != nil {
		return fmt.Errorf("%w: model: %v", ErrUnavailable, err)
	}
	if _, err := exec.LookPath(r.Path); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return nil
}

func (r Runner) Hear(ctx context.Context, wav, workDir, prompt string) ([]Unit, error) {
	if _, err := os.Stat(r.Model); err != nil {
		return nil, fmt.Errorf("%w: model: %v", ErrUnavailable, err)
	}
	outBase := filepath.Join(workDir, "heard")
	if err := run(ctx, r.Path, r.args(wav, outBase, prompt)...); err != nil {
		if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrBadAudio, err)
	}
	b, err := os.ReadFile(outBase + ".json")
	if err != nil {
		return nil, fmt.Errorf("whisper wrote no output: %w", err)
	}
	return ParseJSON(b)
}

// run runs a program. A program that cannot be started at all is a
// deployment problem; one that runs and fails says why on stderr.
func run(ctx context.Context, path string, args ...string) error {
	return runEnv(ctx, nil, path, args...)
}

// runEnv is run with extra environment variables.
func runEnv(ctx context.Context, env []string, path string, args ...string) error {
	return runIn(ctx, "", env, path, args...)
}

// runIn is runEnv in the directory dir ("" for this one).
func runIn(ctx context.Context, dir string, env []string, path string, args ...string) error {
	_, err := runCapture(ctx, dir, env, path, args...)
	return err
}

// runCapture is runIn that also returns what the program wrote to stderr.
func runCapture(ctx context.Context, dir string, env []string, path string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stderr.String(), nil
	}
	if ctx.Err() != nil {
		return stderr.String(), ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stderr.String(), fmt.Errorf("%s: %s", filepath.Base(path), lastLines(stderr.String(), 3))
	}
	return stderr.String(), fmt.Errorf("%w: %v", ErrUnavailable, err)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// whisper-cli's full JSON output (-ojf), only the parts used here.
type output struct {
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

// ParseJSON turns whisper-cli's output into units, each timed by the token
// it starts in: the DTW time when there is one, else the token's own
// (rougher) start.
func ParseJSON(b []byte) ([]Unit, error) {
	var out output
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("whisper output: %w", err)
	}
	var units []Unit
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
		SplitUnits(s, func(u string, i int) { units = append(units, Unit{Text: u, Ms: at[i]}) })
	}
	return units, nil
}
