package whisper

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
)

// Command separates vocals with any program that follows this contract, so
// a machine can use whatever runs fast on it (on a Mac, one that uses the
// GPU) without a change here:
//
//	<program> <model> <music.wav> <vocals.wav>
//
// music.wav is 44.1 kHz stereo 16-bit WAV (MusicWAV). The program writes the
// vocals alone to vocals.wav, as any WAV file ffmpeg reads, and exits 0; on
// failure it exits non-zero with the reason on its last lines of stderr. Its
// working directory is scratch space that is removed afterwards, and
// RADIO_SEPARATION_THREADS says how many CPU threads it may use.
//
// deploy/lyrics/macos/separate is one such program.
type Command struct {
	Path    string
	Model   string
	Threads int
}

func (c Command) Check() error {
	if _, err := os.Stat(c.Model); err != nil {
		return fmt.Errorf("%w: separation model: %v", ErrUnavailable, err)
	}
	if _, err := exec.LookPath(c.Path); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return nil
}

func (c Command) Separate(ctx context.Context, music, vocals, workDir string) error {
	if err := c.Check(); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(workDir, "separate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	env := []string{"RADIO_SEPARATION_THREADS=" + strconv.Itoa(max(c.Threads, 1))}
	if err := runIn(ctx, scratch, env, c.Path, c.Model, music, vocals); err != nil {
		return err
	}
	if st, err := os.Stat(vocals); err != nil || st.Size() < 44 {
		return fmt.Errorf("%s wrote no vocals", c.Path)
	}
	return nil
}
