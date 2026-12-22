package media

import (
	"encoding/json"
	"os"
	"testing"
)

func loadFingerprint(t *testing.T, name string) []uint32 {
	t.Helper()
	b, err := os.ReadFile("testdata/fingerprints/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Fingerprint []uint32 `json:"fingerprint"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d.Fingerprint
}

// The fixtures are real fpcalc output for synthetic audio: a, a re-encoded to
// 96 kb/s MP3, a cut from 7 s to 47 s and quieter, and an unrelated b.
func TestSimilarity(t *testing.T) {
	a, mp3, trim, b := loadFingerprint(t, "a_wav"), loadFingerprint(t, "a_mp3"), loadFingerprint(t, "a_trim_wav"), loadFingerprint(t, "b_wav")
	for _, c := range []struct {
		name  string
		x, y  []uint32
		match bool
	}{
		{"same file", a, a, true},
		{"re-encoded", a, mp3, true},
		{"trimmed and quieter", a, trim, true},
		{"trimmed, other way round", trim, a, true},
		{"unrelated", a, b, false},
		{"unrelated re-encoded", mp3, b, false},
	} {
		s := fpSimilarity(c.x, c.y)
		t.Logf("%s: %.3f", c.name, s)
		if (s >= matchThreshold) != c.match {
			t.Errorf("%s: similarity %.3f, match %v", c.name, s, c.match)
		}
	}
	if s := fpSimilarity(a[:10], a[:10]); s != 0 {
		t.Errorf("too short to compare: %.3f", s)
	}
	if k := fingerprintKeys([]uint32{1, 2, 1, 3, 2}); len(k) != 3 {
		t.Errorf("keys %v", k)
	}
	if got := toUint32s(toInt32s([]uint32{0, 1 << 31, 4294967295})); got[1] != 1<<31 || got[2] != 4294967295 {
		t.Errorf("round trip %v", got)
	}
}
