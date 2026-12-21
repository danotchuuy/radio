package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// AbuseRules are the thresholds that bound what one account can claim. The
// real values are private: they are read from the JSON file named by
// ABUSE_RULES_FILE, which lives outside the repository. The file may hold
// keys for other packages too, so unknown keys are ignored.
// abuse-rules.example.json documents the keys this package reads.
type AbuseRules struct {
	// MaxSimultaneousSessions is how many play sessions one account may have
	// live at once. More than this is refused with 429.
	MaxSimultaneousSessions int `json:"maxSimultaneousSessions"`
	// MaxCreditedPlaysPerTrackPerDay is how many plays of the same track by
	// one member in one UTC day count toward payouts. Later plays still
	// stream, but credit nothing.
	MaxCreditedPlaysPerTrackPerDay int `json:"maxCreditedPlaysPerTrackPerDay"`
}

// defaultAbuseRules are deliberately conservative stand-ins used when no
// private file is configured. They are not the production thresholds.
func defaultAbuseRules() AbuseRules {
	return AbuseRules{MaxSimultaneousSessions: 2, MaxCreditedPlaysPerTrackPerDay: 5}
}

// loadAbuseRules reads path. An empty path or a missing file gives the
// defaults; a file that exists but cannot be parsed is an error, so a typo in
// the private file does not silently loosen the rules. Keys that are absent or
// not positive keep their default.
func loadAbuseRules(path string) (AbuseRules, error) {
	rules := defaultAbuseRules()
	if path == "" {
		return rules, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rules, nil
	}
	if err != nil {
		return rules, fmt.Errorf("media: abuse rules: %w", err)
	}
	var file AbuseRules
	if err := json.Unmarshal(b, &file); err != nil {
		return rules, fmt.Errorf("media: abuse rules %s: %w", path, err)
	}
	if file.MaxSimultaneousSessions > 0 {
		rules.MaxSimultaneousSessions = file.MaxSimultaneousSessions
	}
	if file.MaxCreditedPlaysPerTrackPerDay > 0 {
		rules.MaxCreditedPlaysPerTrackPerDay = file.MaxCreditedPlaysPerTrackPerDay
	}
	return rules, nil
}
