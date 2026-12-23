package media

import (
	"context"

	"github.com/danotchuuy/radio/internal/whisper"
)

// Transcriber hears the words sung in a track.
type Transcriber interface {
	// Transcribe reads the audio file src and returns the units heard, in
	// order, with when each started, and whether the vocals were separated
	// first. workDir is scratch space it may use. prompt, when not empty, is
	// text the singing is likely to contain.
	Transcribe(ctx context.Context, src, workDir, prompt string) (whisper.Heard, error)
}

// recognizerTranscriber hears with whisper-cli on this machine (separating
// the vocals first when that is on) or with the lyrics service
// (LYRICS_SYNC_URL), whichever Recognizer is.
type recognizerTranscriber struct {
	whisper.Recognizer
}

func (t recognizerTranscriber) Transcribe(ctx context.Context, src, workDir, prompt string) (whisper.Heard, error) {
	return t.Recognize(ctx, src, workDir, prompt)
}
