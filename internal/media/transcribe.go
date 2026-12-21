package media

import (
	"context"
	"path/filepath"

	"github.com/danotchuuy/radio/internal/whisper"
)

// Transcriber hears the words sung in a track.
type Transcriber interface {
	// Transcribe reads the audio file src and returns the units heard, in
	// order, with when each started. workDir is scratch space it may use.
	// prompt, when not empty, is text the singing is likely to contain.
	Transcribe(ctx context.Context, src, workDir, prompt string) ([]whisper.Unit, error)
}

// speechTranscriber converts the track to a speech file with ffmpeg here,
// then hears it with whisper-cli on this machine or with the lyrics service
// (LYRICS_SYNC_URL), whichever Hearer is.
type speechTranscriber struct {
	FFmpeg string
	Hearer whisper.Hearer
}

func (t speechTranscriber) Transcribe(ctx context.Context, src, workDir, prompt string) ([]whisper.Unit, error) {
	wav := filepath.Join(workDir, "speech.wav")
	if err := whisper.SpeechWAV(ctx, t.FFmpeg, src, wav); err != nil {
		return nil, err
	}
	return t.Hearer.Hear(ctx, wav, workDir, prompt)
}
