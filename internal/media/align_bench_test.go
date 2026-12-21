package media

import (
	"fmt"
	"testing"

	"github.com/danotchuuy/radio/internal/whisper"
)

func BenchmarkAlignAtLimit(b *testing.B) {
	var lines []string
	var heard []whisper.Unit
	for i := range maxAlignUnits / 6 {
		lines = append(lines, fmt.Sprintf("word%d and the line number %d", i%40, i))
	}
	for i := range maxAlignUnits {
		heard = append(heard, whisper.Unit{Text: fmt.Sprintf("w%d", i%300), Ms: i * 300})
	}
	for b.Loop() {
		if _, err := alignLyrics(lines, heard); err != nil && err != errNoMatch {
			b.Fatal(err)
		}
	}
}
