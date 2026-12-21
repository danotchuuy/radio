package payouts

import (
	"os"
	"path/filepath"
	"testing"
)

// One private file serves both internal/media and this package.
func TestLoadRulesAcceptsSharedFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rules.json")
	body := `{"maxSimultaneousSessions": 3, "maxCreditedPlaysPerTrackPerDay": 8,
		"shared_address": {"min_accounts": 7}}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := LoadRules(p)
	if err != nil {
		t.Fatalf("shared file rejected: %v", err)
	}
	if r.SharedAddress.MinAccounts != 7 {
		t.Fatalf("min_accounts = %d, want 7", r.SharedAddress.MinAccounts)
	}
	if r.NewAccounts.MaxAccounts != DefaultRules().NewAccounts.MaxAccounts {
		t.Fatal("a field the file leaves out lost its default")
	}

	if err := os.WriteFile(p, []byte(`{"shared_adress": {}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRules(p); err == nil {
		t.Fatal("a misspelt key was accepted")
	}
}
