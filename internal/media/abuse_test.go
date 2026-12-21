package media

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAbuseRules(t *testing.T) {
	def := defaultAbuseRules()
	if def.MaxSimultaneousSessions < 1 || def.MaxCreditedPlaysPerTrackPerDay < 1 {
		t.Fatalf("defaults are not usable: %+v", def)
	}
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if got, err := loadAbuseRules(""); err != nil || got != def {
		t.Errorf("no path: %+v %v", got, err)
	}
	if got, err := loadAbuseRules(filepath.Join(dir, "absent.json")); err != nil || got != def {
		t.Errorf("absent file: %+v %v", got, err)
	}
	// Keys for other packages are ignored.
	got, err := loadAbuseRules(write("full.json", `{"maxSimultaneousSessions": 7, "maxCreditedPlaysPerTrackPerDay": 9, "somethingElse": {"x": 1}}`))
	if err != nil || got != (AbuseRules{MaxSimultaneousSessions: 7, MaxCreditedPlaysPerTrackPerDay: 9}) {
		t.Errorf("full file: %+v %v", got, err)
	}
	// Missing, zero or negative values keep the default rather than disabling a rule.
	got, err = loadAbuseRules(write("partial.json", `{"maxSimultaneousSessions": 0, "maxCreditedPlaysPerTrackPerDay": -1}`))
	if err != nil || got != def {
		t.Errorf("partial file: %+v %v", got, err)
	}
	if _, err := loadAbuseRules(write("broken.json", `{"maxSimultaneousSessions": `)); err == nil {
		t.Error("a broken file was accepted")
	}
	// The committed example holds placeholders only, and loads as the defaults.
	if got, err := loadAbuseRules("abuse-rules.example.json"); err != nil || got != def {
		t.Errorf("example file: %+v %v", got, err)
	}
}
