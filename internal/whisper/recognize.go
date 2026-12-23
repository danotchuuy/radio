package whisper

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Recognition from a whole track: optionally separate the vocals first, then
// hear them. Separation runs wherever whisper runs (in the worker, or in the
// lyrics service), because it needs the track at full rate and in stereo,
// which the speech file has lost.

// Heard is what a recognition found, and how. It is also the lyrics
// service's answer to /v2/hear.
type Heard struct {
	Units []Unit `json:"units"`
	// Separation says what whisper heard: "" with separation turned off,
	// SeparatedVocals, or FullMix when separation failed or timed out and the
	// full mix was heard instead (SeparationError says why).
	Separation      string `json:"separation,omitempty"`
	SeparationError string `json:"separationError,omitempty"`
	// Gated counts units dropped because the vocals were silent where they
	// were heard (see gateSilence).
	Gated int `json:"gated,omitempty"`
}

const (
	SeparatedVocals = "vocals"
	FullMix         = "full_mix"
)

// Recognizer hears the words sung in a track: any audio file ffmpeg reads.
type Recognizer interface {
	Recognize(ctx context.Context, src, workDir, prompt string) (Heard, error)
}

// Separator isolates the vocals of a song.
type Separator interface {
	// Separate reads music, a 44.1 kHz stereo 16-bit WAV (MusicWAV), and
	// writes the vocals alone to vocals as a WAV file ffmpeg can read.
	// workDir is scratch space.
	Separate(ctx context.Context, music, vocals, workDir string) error
	// Check reports whether the program and its model are there.
	Check() error
}

// MusicWAV converts any audio file to what separation models read: 44.1 kHz
// stereo 16-bit WAV (a mono track is copied to both channels).
func MusicWAV(ctx context.Context, ffmpeg, src, dst string) error {
	err := run(ctx, ffmpeg, "-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-i", src, "-map", "0:a:0", "-vn", "-ac", "2", "-ar", "44100", "-c:a", "pcm_s16le", dst)
	if err != nil && !errors.Is(err, ErrUnavailable) && ctx.Err() == nil {
		return fmt.Errorf("%w: ffmpeg: %v", ErrBadAudio, err)
	}
	return err
}

// MusicFLAC is MusicWAV compressed without loss, about half the size: what
// the worker sends the lyrics service (/v2/hear).
func MusicFLAC(ctx context.Context, ffmpeg, src, dst string) error {
	err := run(ctx, ffmpeg, "-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-i", src, "-map", "0:a:0", "-vn", "-ac", "2", "-ar", "44100", "-sample_fmt", "s16", "-c:a", "flac", "-f", "flac", dst)
	if err != nil && !errors.Is(err, ErrUnavailable) && ctx.Err() == nil {
		return fmt.Errorf("%w: ffmpeg: %v", ErrBadAudio, err)
	}
	return err
}

// DefaultSeparateTimeout bounds separation when no timeout is set. On a
// 6-thread CPU a 4-minute song takes a few minutes; past this the full mix
// is heard instead, so the sync still finishes.
const DefaultSeparateTimeout = 15 * time.Minute

// Local recognizes on this machine: ffmpeg, then the Separator (when set),
// then the Hearer.
type Local struct {
	FFmpeg          string
	Hearer          Hearer
	Separator       Separator     // nil: separation off
	SeparateTimeout time.Duration // 0: DefaultSeparateTimeout
	Log             *slog.Logger  // nil: no logging
}

func (l Local) Recognize(ctx context.Context, src, workDir, prompt string) (Heard, error) {
	if l.Separator == nil {
		units, err := l.hearMix(ctx, src, workDir, prompt)
		return Heard{Units: units}, err
	}
	music := filepath.Join(workDir, "music.wav")
	if err := MusicWAV(ctx, l.FFmpeg, src, music); err != nil {
		return Heard{}, err
	}
	vocals := filepath.Join(workDir, "vocals.wav")
	timeout := l.SeparateTimeout
	if timeout <= 0 {
		timeout = DefaultSeparateTimeout
	}
	sctx, cancel := context.WithTimeout(ctx, timeout)
	start := time.Now()
	serr := l.Separator.Separate(sctx, music, vocals, workDir)
	if serr == nil && sctx.Err() != nil {
		serr = sctx.Err()
	}
	cancel()
	_ = os.Remove(music)
	if ctx.Err() != nil {
		return Heard{}, ctx.Err() // the job itself was stopped: no fallback
	}
	if serr != nil {
		if errors.Is(serr, context.DeadlineExceeded) {
			serr = fmt.Errorf("separation took longer than %s", timeout)
		}
		l.logWarn("lyrics: vocal separation failed; hearing the full mix instead", "seconds", time.Since(start).Seconds(), "err", serr)
		units, err := l.hearMix(ctx, src, workDir, prompt)
		return Heard{Units: units, Separation: FullMix, SeparationError: serr.Error()}, err
	}
	l.logInfo("lyrics: vocals separated", "seconds", time.Since(start).Seconds())

	speech := filepath.Join(workDir, "speech.wav")
	if err := SpeechWAV(ctx, l.FFmpeg, vocals, speech); err != nil {
		return Heard{}, err
	}
	units, err := l.Hearer.Hear(ctx, speech, workDir, prompt)
	if err != nil {
		return Heard{}, err
	}
	kept, gated, gerr := gateSilence(speech, units)
	if gerr != nil {
		// The gate is a safeguard; without it the units are still usable.
		l.logWarn("lyrics: could not check the vocals for silence", "err", gerr)
		kept, gated = units, 0
	}
	return Heard{Units: kept, Separation: SeparatedVocals, Gated: gated}, nil
}

func (l Local) hearMix(ctx context.Context, src, workDir, prompt string) ([]Unit, error) {
	speech := filepath.Join(workDir, "speech.wav")
	if err := SpeechWAV(ctx, l.FFmpeg, src, speech); err != nil {
		return nil, err
	}
	return l.Hearer.Hear(ctx, speech, workDir, prompt)
}

// SeparationCheck reports whether separation can run: nil when it is off.
// A broken separator does not stop recognition (the full mix is heard), so
// it is reported apart from whisper's own check.
func (l Local) SeparationCheck() error {
	if l.Separator == nil {
		return nil
	}
	return l.Separator.Check()
}

func (l Local) logInfo(msg string, args ...any) {
	if l.Log != nil {
		l.Log.Info(msg, args...)
	}
}

func (l Local) logWarn(msg string, args ...any) {
	if l.Log != nil {
		l.Log.Warn(msg, args...)
	}
}

// The silence gate. Over instrumental stretches whisper invents text
// ("Thank you for watching", or the lyrics prompt itself), which the matching
// could then place as a line. With the vocals separated, a stretch with no
// singing is close to silent, so a unit heard there is dropped.
const (
	gateFrameMs = 50
	// A unit counts as sung when the vocals are loud enough anywhere from
	// gateBeforeMs before to gateAfterMs after its time: DTW times run a
	// little late, and a unit lasts a while.
	gateBeforeMs = 300
	gateAfterMs  = 700
	// Loud enough: at least this fraction of the vocals' typical loud level
	// (the 95th percentile of frame levels), about 26 dB below it.
	gateRelative = 0.05
	// And never below this absolute level (of full scale), so that a whole
	// track of near-silence does not count as singing.
	gateFloor = 0.002
)

// gateSilence drops the units heard where the speech file (16 kHz mono
// 16-bit WAV, SpeechWAV) is silent. It returns the units kept and how many
// were dropped.
func gateSilence(speechWAV string, units []Unit) ([]Unit, int, error) {
	levels, err := frameLevels(speechWAV, gateFrameMs)
	if err != nil {
		return nil, 0, err
	}
	if len(levels) == 0 {
		return units, 0, nil
	}
	sorted := slices.Clone(levels)
	slices.Sort(sorted)
	loud := sorted[min(len(sorted)-1, len(sorted)*95/100)]
	threshold := max(loud*gateRelative, gateFloor)
	kept := make([]Unit, 0, len(units))
	for _, u := range units {
		from := max((u.Ms-gateBeforeMs)/gateFrameMs, 0)
		to := min((u.Ms+gateAfterMs)/gateFrameMs, len(levels)-1)
		sung := false
		for i := from; i <= to; i++ {
			if levels[i] >= threshold {
				sung = true
				break
			}
		}
		if sung {
			kept = append(kept, u)
		}
	}
	return kept, len(units) - len(kept), nil
}

// frameLevels reads a 16-bit mono PCM WAV and returns the RMS level of each
// frame of frameMs, as a fraction of full scale.
func frameLevels(path string, frameMs int) ([]float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rate, err := findPCMData(f)
	if err != nil {
		return nil, err
	}
	per := max(rate*frameMs/1000, 1)
	buf := make([]byte, per*2)
	var levels []float64
	for {
		n, err := io.ReadFull(f, buf)
		if n >= 2 {
			var sum float64
			k := n / 2
			for i := range k {
				s := float64(int16(binary.LittleEndian.Uint16(buf[2*i:]))) / 32768
				sum += s * s
			}
			levels = append(levels, math.Sqrt(sum/float64(k)))
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return levels, nil
			}
			return nil, err
		}
	}
}

// findPCMData checks a WAV header for 16-bit mono PCM, leaves r at the start
// of the samples, and returns the sample rate.
func findPCMData(r io.Reader) (int, error) {
	head := make([]byte, 12)
	if _, err := io.ReadFull(r, head); err != nil || string(head[:4]) != "RIFF" || string(head[8:]) != "WAVE" {
		return 0, errors.New("not a WAV file")
	}
	rate := 0
	for {
		ch := make([]byte, 8)
		if _, err := io.ReadFull(r, ch); err != nil {
			return 0, errors.New("WAV file without samples")
		}
		size := int64(binary.LittleEndian.Uint32(ch[4:]))
		switch string(ch[:4]) {
		case "fmt ":
			b := make([]byte, size)
			if _, err := io.ReadFull(r, b); err != nil || size < 16 {
				return 0, errors.New("bad WAV format chunk")
			}
			format, channels, bits := binary.LittleEndian.Uint16(b[0:]), binary.LittleEndian.Uint16(b[2:]), binary.LittleEndian.Uint16(b[14:])
			if (format != 1 && format != 0xFFFE) || channels != 1 || bits != 16 {
				return 0, fmt.Errorf("WAV is not 16-bit mono PCM (format %d, %d channels, %d bits)", format, channels, bits)
			}
			rate = int(binary.LittleEndian.Uint32(b[4:]))
		case "data":
			if rate == 0 {
				return 0, errors.New("WAV data before its format")
			}
			return rate, nil
		default:
			if _, err := io.CopyN(io.Discard, r, size+size%2); err != nil {
				return 0, errors.New("WAV file without samples")
			}
		}
		if size%2 == 1 && string(ch[:4]) == "fmt " {
			if _, err := io.CopyN(io.Discard, r, 1); err != nil {
				return 0, err
			}
		}
	}
}
