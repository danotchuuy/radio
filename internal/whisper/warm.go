package whisper

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Warm-up: the first whisper run after a machine starts is slower (on a Mac,
// about 14 s against 6.5 s while Metal compiles its kernels and the model is
// read from disk), so the lyrics service hears a second of silence when it
// starts. It also learns what whisper computes on, which /healthz reports:
// that is how to tell whether the GPU is used, for example from a launchd
// daemon with nobody logged in.

// CPU is the Backend when whisper found no GPU.
const CPU = "cpu"

// whisper_backend_init_gpu logs one of these (src/whisper.cpp): "using MTL0
// backend" for Metal, "CUDA0" for an NVIDIA card, or "no GPU found".
var (
	gpuBackend   = regexp.MustCompile(`whisper_backend_init_gpu: using (\S+) backend`)
	gpuFailed    = regexp.MustCompile(`whisper_backend_init_gpu: failed to initialize (\S+) backend`)
	gpuNotFound  = "whisper_backend_init_gpu: no GPU found"
	metalDevName = regexp.MustCompile(`ggml_metal_init: picking default device: (.+)`)
)

// Backend reads from whisper-cli's log what it computed on: CPU, or the GPU
// device's name such as "MTL0 (Apple M6)". It returns "" when the log does
// not say (a whisper.cpp that logs differently).
func Backend(log string) string {
	if gpuFailed.MatchString(log) || strings.Contains(log, gpuNotFound) {
		return CPU
	}
	m := gpuBackend.FindStringSubmatch(log)
	if m == nil {
		return ""
	}
	name := m[1]
	if d := metalDevName.FindStringSubmatch(log); d != nil {
		name += " (" + strings.TrimSpace(d[1]) + ")"
	}
	return name
}

// Warm runs whisper once on a second of silence and returns what it
// computed on (see Backend).
func (r Runner) Warm(ctx context.Context) (string, error) {
	if err := r.Check(); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "radio-warm-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	wav := filepath.Join(dir, "silence.wav")
	if err := os.WriteFile(wav, silenceWAV(16000), 0o600); err != nil {
		return "", err
	}
	// Without -np, which would hide the log that names the backend.
	args := []string{"-m", r.Model, "-f", wav, "-l", "en", "-t", strconv.Itoa(max(r.Threads, 1)),
		"-nfa", "-ojf", "-of", filepath.Join(dir, "heard")}
	if r.DTW != "" {
		args = append(args, "--dtw", r.DTW)
	}
	log, err := runCapture(ctx, dir, nil, r.Path, args...)
	if err != nil {
		return Backend(log), err
	}
	return Backend(log), nil
}

// silenceWAV is n samples of 16 kHz mono 16-bit silence as a WAV file.
func silenceWAV(n int) []byte {
	data := n * 2
	b := make([]byte, 44+data)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+data))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1) // PCM
	binary.LittleEndian.PutUint16(b[22:], 1) // mono
	binary.LittleEndian.PutUint32(b[24:], 16000)
	binary.LittleEndian.PutUint32(b[28:], 16000*2)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(data))
	return b
}
