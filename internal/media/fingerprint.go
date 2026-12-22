package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/bits"
	"os/exec"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/danotchuuy/radio/internal/media/store"
)

// Duplicate check: every upload is fingerprinted with Chromaprint (the fpcalc
// tool) while it is converted, and compared with the site's own catalogue,
// taken-down tracks included. A close match with another artist's track, or
// with any taken-down track, holds the upload for an admin instead of
// publishing it. Matches with the artist's own tracks pass, so remasters and
// alternate versions are not held. Nothing is sent to an outside service.

// fingerprintSeconds is how much of each track is fingerprinted: enough to
// recognise a song, short enough to compare quickly.
const fingerprintSeconds = 120

// Fingerprinter returns a track's Chromaprint fingerprint: about eight 32-bit
// values a second.
type Fingerprinter interface {
	Fingerprint(ctx context.Context, path string) ([]uint32, error)
}

// fpcalc runs the fpcalc tool that ships with Chromaprint.
type fpcalc struct{ path string }

func (f fpcalc) Fingerprint(ctx context.Context, path string) ([]uint32, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.path, "-raw", "-json", "-length", strconv.Itoa(fingerprintSeconds), path)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("fpcalc: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	var res struct {
		Fingerprint []uint32 `json:"fingerprint"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		return nil, fmt.Errorf("fpcalc: reading its output: %w", err)
	}
	return res.Fingerprint, nil
}

const (
	// maxShiftValues is how far two fingerprints are slid against each other
	// looking for the best alignment: about 12 seconds either way, for a copy
	// with a different intro or a cut start.
	maxShiftValues = 100
	// minOverlapValues is the least overlap compared: about 5 seconds.
	minOverlapValues = 40
	// matchThreshold is the similarity at or above which two fingerprints are
	// taken as the same recording. The same recording re-encoded, trimmed or
	// made quieter scores above 0.95; unrelated audio below 0.4, even similar
	// synthetic tones (see the test fixtures).
	matchThreshold = 0.6
)

// fpSimilarity compares two fingerprints: 1 for identical, around 0 for
// unrelated audio. It finds the alignment with the fewest differing bits and
// scales the bit error rate so that chance (half the bits differ) is 0.
func fpSimilarity(a, b []uint32) float64 {
	best := 1.0 // the lowest bit error rate seen
	for shift := -maxShiftValues; shift <= maxShiftValues; shift++ {
		var diff, n int
		for i := range a {
			j := i + shift
			if j < 0 {
				continue
			}
			if j >= len(b) {
				break
			}
			diff += bits.OnesCount32(a[i] ^ b[j])
			n++
		}
		if n < minOverlapValues {
			continue
		}
		if ber := float64(diff) / float64(32*n); ber < best {
			best = ber
		}
	}
	return max(0, 1-2*best)
}

// fingerprintKeys are the distinct values of a fingerprint, for the index
// that finds candidates to compare: the same recording shares many exact
// values even after re-encoding.
func fingerprintKeys(fp []uint32) []int32 {
	seen := make(map[uint32]bool, len(fp))
	keys := make([]int32, 0, len(fp))
	for _, v := range fp {
		if !seen[v] {
			seen[v] = true
			keys = append(keys, int32(v))
		}
	}
	return keys
}

func toInt32s(fp []uint32) []int32 {
	out := make([]int32, len(fp))
	for i, v := range fp {
		out[i] = int32(v)
	}
	return out
}

func toUint32s(fp []int32) []uint32 {
	out := make([]uint32, len(fp))
	for i, v := range fp {
		out[i] = uint32(v)
	}
	return out
}

// fingerprint returns the fingerprint of the file at path, or nil when there
// is no fingerprinter or it fails. A failure is logged and the track is
// published unchecked: a broken tool must not stop every upload.
func (m *Module) fingerprint(ctx context.Context, trackID uuid.UUID, path string) []uint32 {
	if m.fingerprinter == nil {
		return nil
	}
	fp, err := m.fingerprinter.Fingerprint(ctx, path)
	if err != nil {
		m.d.Log.Error("media: duplicate check skipped: fingerprinting failed", "track", trackID, "err", err)
		return nil
	}
	if len(fp) < minOverlapValues {
		return nil // too short to compare
	}
	return fp
}

// uploadMatch is why an upload is held.
type uploadMatch struct {
	TrackID uuid.UUID
	Score   float64
	Reason  string // "other_artist" or "taken_down"
}

// findMatch compares a new fingerprint with the closest ones in the catalogue
// and returns the strongest match that holds the upload, or nil.
func (m *Module) findMatch(ctx context.Context, trackID, artistID uuid.UUID, fp []uint32) (*uploadMatch, error) {
	if fp == nil {
		return nil, nil
	}
	cands, err := store.New(m.d.Pool).FingerprintCandidates(ctx, store.FingerprintCandidatesParams{Keys: fingerprintKeys(fp), TrackID: trackID})
	if err != nil {
		return nil, err
	}
	var best *uploadMatch
	for _, c := range cands {
		reason := ""
		switch {
		case c.Status == "taken_down":
			reason = "taken_down" // even the artist's own: re-uploading a removed track
		case c.ArtistID != artistID:
			reason = "other_artist"
		default:
			continue // the artist's own track: a remaster or another version
		}
		s := fpSimilarity(fp, toUint32s(c.Fp))
		if s >= matchThreshold && (best == nil || s > best.Score) {
			best = &uploadMatch{TrackID: c.TrackID, Score: s, Reason: reason}
		}
	}
	return best, nil
}
