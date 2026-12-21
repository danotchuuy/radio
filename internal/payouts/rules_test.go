package payouts

import (
	"os"
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestLoadRules(t *testing.T) {
	def := DefaultRules()
	if r, err := LoadRules(""); err != nil || r != def {
		t.Fatalf("no path: %+v %v", r, err)
	}
	if r, err := LoadRules(t.TempDir() + "/absent.json"); err != nil || r != def {
		t.Fatalf("absent file: %+v %v", r, err)
	}
	path := t.TempDir() + "/rules.json"
	if err := os.WriteFile(path, []byte(`{"shared_address": {"min_accounts": 9}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := LoadRules(path)
	if err != nil {
		t.Fatal(err)
	}
	want := def
	want.SharedAddress.MinAccounts = 9
	// Fields the file does not name keep their defaults.
	if r != want {
		t.Fatalf("partial file: got %+v want %+v", r, want)
	}
	for _, bad := range []string{`{`, `{"unknown": 1}`, `{"single_artist": {"min_seconds": "x"}}`} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadRules(path); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

// The committed example has placeholder values only, and holds nothing as it is.
func TestExampleRulesFile(t *testing.T) {
	r, err := LoadRules("abuse-rules.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var zero Rules
	if r != zero {
		t.Fatalf("the example file must hold placeholders only, got %+v", r)
	}
	u, a := aid(1), aid(2)
	in := reviewInput{
		Listening:    map[uuid.UUID]map[uuid.UUID]int64{u: {a: 999999}},
		Allocations:  []reviewAllocation{{aid(9), u, a, 800}},
		Addresses:    []addressListen{{"x", a, u}},
		ArtistIncome: map[uuid.UUID]int64{a: 800},
		NewUsers:     map[uuid.UUID]bool{u: true},
	}
	if flags := evaluateRules(r, in); len(flags) != 0 {
		t.Fatalf("placeholder rules flagged %+v", flags)
	}
}

func TestEvaluateRulesSingleArtist(t *testing.T) {
	var r Rules
	r.SingleArtist.MinSeconds = 1000
	r.SingleArtist.MinArtistShare = 9000
	a, b := aid(1), aid(2)
	heavy, mixed, light := aid(11), aid(12), aid(13)
	in := reviewInput{
		Listening: map[uuid.UUID]map[uuid.UUID]int64{
			heavy: {a: 9000, b: 1000}, // exactly 90% to A
			mixed: {a: 8999, b: 1001}, // just under
			light: {a: 999},           // all one artist, but too little listening
		},
		Allocations: []reviewAllocation{
			{aid(21), heavy, a, 700}, {aid(22), heavy, b, 100}, {aid(23), mixed, a, 700}, {aid(24), light, a, 800},
			{aid(25), heavy, a, 50}, // a second charge for the same member and artist
		},
	}
	flags := evaluateRules(r, in)
	if len(flags) != 1 {
		t.Fatalf("flags %+v", flags)
	}
	f := flags[0]
	if *f.UserID != heavy || f.ArtistID != a || f.Reason != reasonSingleArtist || f.HeldCents != 750 ||
		!reflect.DeepEqual(f.AllocationIDs, []uuid.UUID{aid(21), aid(25)}) {
		t.Fatalf("flag %+v", f)
	}
	r.SingleArtist.Disabled = true
	if flags := evaluateRules(r, in); len(flags) != 0 {
		t.Fatalf("disabled rule flagged %+v", flags)
	}
}

func TestEvaluateRulesDeterministic(t *testing.T) {
	var r Rules
	r.SingleArtist.MinSeconds = 1
	r.SingleArtist.MinArtistShare = 5000
	r.SharedAddress.MinAccounts = 2
	r.SharedAddress.MinArtistShare = 5000
	r.NewAccounts.MaxAccounts = 2
	r.NewAccounts.MinIncomeShare = 1
	in := reviewInput{Listening: map[uuid.UUID]map[uuid.UUID]int64{}, ArtistIncome: map[uuid.UUID]int64{}, NewUsers: map[uuid.UUID]bool{}}
	for i := byte(0); i < 40; i++ {
		u, a := aid(100+i), aid(1+i%5)
		in.Listening[u] = map[uuid.UUID]int64{a: 100}
		in.Allocations = append(in.Allocations, reviewAllocation{aid(200 + i), u, a, 10 + int64(i)})
		in.Addresses = append(in.Addresses, addressListen{"addr", a, u})
		in.ArtistIncome[a] += 10 + int64(i)
		in.NewUsers[u] = i%2 == 0
	}
	first := evaluateRules(r, in)
	if len(first) != 40+5+5 {
		t.Fatalf("%d flags", len(first))
	}
	for i := 0; i < 20; i++ {
		if again := evaluateRules(r, in); !reflect.DeepEqual(first, again) {
			t.Fatal("evaluation order is not stable")
		}
	}
}
