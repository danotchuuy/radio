package whisper

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// Demucs separates vocals with demucs.cpp (github.com/sevagh/demucs.cpp, MIT),
// a C++ port of Demucs v4 that needs no Python. It runs the multi-threaded
// program, demucs_mt.cpp.main, which splits the track into Threads pieces and
// separates them at once.
//
// The model is a converted Demucs file such as ggml-model-htdemucs-4s-f16.bin.
// The Demucs weights are not licensed for commercial use (see
// deploy/lyrics/README.md); the program runs whatever model it is given.
type Demucs struct {
	Path    string // demucs_mt.cpp.main
	Model   string
	Threads int
}

// demucsVocals is the file demucs.cpp writes the vocals to, in its output
// directory (target_0_drums.wav ... target_3_vocals.wav for 4-source models;
// the 6-source model writes vocals to the same name).
const demucsVocals = "target_3_vocals.wav"

func (d Demucs) Check() error {
	if _, err := os.Stat(d.Model); err != nil {
		return fmt.Errorf("%w: separation model: %v", ErrUnavailable, err)
	}
	if _, err := exec.LookPath(d.Path); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return nil
}

func (d Demucs) Separate(ctx context.Context, music, vocals, workDir string) error {
	if err := d.Check(); err != nil {
		return err
	}
	out := filepath.Join(workDir, "stems")
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(out)
	pieces, blas := demucsSplit(d.Threads)
	env := []string{"OMP_NUM_THREADS=" + strconv.Itoa(blas), "OPENBLAS_NUM_THREADS=" + strconv.Itoa(blas)}
	if err := runEnv(ctx, env, d.Path, d.Model, music, out, strconv.Itoa(pieces)); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(out, demucsVocals), vocals); err != nil {
		return fmt.Errorf("demucs wrote no vocals: %w", err)
	}
	return nil
}

// demucsSplit shares threads between the pieces demucs_mt separates at once
// and the matrix (BLAS) threads inside each, so pieces × blas stays within
// threads. Three BLAS threads a piece was fastest on the build host (Ryzen 9
// 7945HX, 6 threads: 2 × 3 took 60 s for 30 s of audio, 6 × 1 took 70 s,
// 1 × 6 took 141 s).
func demucsSplit(threads int) (pieces, blas int) {
	threads = max(threads, 1)
	pieces = max(threads/3, 1)
	return pieces, max(threads/pieces, 1)
}
