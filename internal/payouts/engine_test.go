package payouts

import (
	"math"
	"math/rand"
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func aid(n byte) uuid.UUID {
	var u uuid.UUID
	u[15] = n
	return u
}

func TestDistributeWorkedExample(t *testing.T) {
	got := Distribute(500, 45, 1500)
	want := Breakdown{ChargedCents: 500, ProcessingCents: 45, SiteShareCents: 68, DistributableCents: 387}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestDistributeRounding(t *testing.T) {
	cases := []struct {
		charged, fee, bps  int64
		wantSite, wantDist int64
	}{
		{500, 45, 1500, 68, 387}, // 68.25 rounds down
		{510, 0, 1500, 77, 433},  // 76.5 rounds half up
		{509, 0, 1500, 76, 433},  // 76.35
		{100, 0, 0, 0, 100},      // no site share
		{100, 0, 10000, 100, 0},  // everything to the site
		{100, 0, 20000, 100, 0},  // share capped
		{100, 0, -5, 0, 100},     // share floored
		{30, 45, 1500, 0, 0},     // fee larger than the charge
		{0, 45, 1500, 0, 0},      // nothing charged
		{-10, 0, 1500, 0, 0},     // negative charge treated as nothing
		{500, -3, 1500, 75, 425}, // negative fee treated as none
		{3, 0, 1500, 0, 3},       // 0.45 rounds down
		{4, 0, 1500, 1, 3},       // 0.6 rounds up
	}
	for _, c := range cases {
		b := Distribute(c.charged, c.fee, c.bps)
		if b.SiteShareCents != c.wantSite || b.DistributableCents != c.wantDist {
			t.Errorf("Distribute(%d,%d,%d) = %+v, want site %d dist %d", c.charged, c.fee, c.bps, b, c.wantSite, c.wantDist)
		}
		if b.ProcessingCents+b.SiteShareCents+b.DistributableCents != b.ChargedCents {
			t.Errorf("Distribute(%d,%d,%d) parts do not sum: %+v", c.charged, c.fee, c.bps, b)
		}
	}
}

func TestDistributeProperties(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 200000; i++ {
		charged := r.Int63n(1_000_000) - 100
		fee := r.Int63n(2000) - 100
		bps := r.Int63n(12000) - 1000
		b := Distribute(charged, fee, bps)
		if b.ProcessingCents < 0 || b.SiteShareCents < 0 || b.DistributableCents < 0 {
			t.Fatalf("negative part: %+v", b)
		}
		if b.ProcessingCents+b.SiteShareCents+b.DistributableCents != b.ChargedCents {
			t.Fatalf("parts do not sum: %+v", b)
		}
	}
	// Largest representable charge does not overflow.
	b := Distribute(math.MaxInt64, 0, 9999)
	if b.SiteShareCents+b.DistributableCents != math.MaxInt64 || b.DistributableCents < 0 {
		t.Fatalf("overflow: %+v", b)
	}
}

func TestSplitWorkedExample(t *testing.T) {
	a, b := aid(1), aid(2)
	got := Split(387, []Weight{{b, 2 * 3600}, {a, 6 * 3600}})
	want := []Share{{a, 6 * 3600, 290}, {b, 2 * 3600, 97}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestSplitCases(t *testing.T) {
	a, b, c := aid(1), aid(2), aid(3)
	cases := []struct {
		name    string
		amount  int64
		weights []Weight
		want    []Share
	}{
		{"single artist takes everything", 387, []Weight{{a, 17}}, []Share{{a, 17, 387}}},
		{"nothing to split", 0, []Weight{{a, 17}}, nil},
		{"negative amount", -5, []Weight{{a, 17}}, nil},
		{"nobody listened", 387, nil, nil},
		{"zero and negative seconds dropped", 100, []Weight{{a, 0}, {b, -4}, {c, 9}}, []Share{{c, 9, 100}}},
		{"only zero seconds", 100, []Weight{{a, 0}}, nil},
		{"duplicates merged", 100, []Weight{{a, 10}, {b, 30}, {a, 20}}, []Share{{a, 30, 50}, {b, 30, 50}}},
		// 33.33 each rounds to 33; the tie for most-played goes to the lowest id, who gets the left-over cent.
		{"three way tie", 100, []Weight{{c, 1}, {b, 1}, {a, 1}}, []Share{{a, 1, 34}, {b, 1, 33}, {c, 1, 33}}},
		// Others round up (0.5 -> 1); the most-played absorbs the difference.
		{"round up taken from most played", 5, []Weight{{a, 4}, {b, 3}, {c, 3}}, []Share{{a, 4, 1}, {b, 3, 2}, {c, 3, 2}}},
		// One cent, two equal artists: rounding up would hand out two cents, so it is capped.
		{"cap keeps shares non-negative", 1, []Weight{{a, 1}, {b, 1}}, []Share{{a, 1, 0}, {b, 1, 1}}},
		{"one cent goes to the clear leader", 1, []Weight{{a, 51}, {b, 49}}, []Share{{a, 51, 1}, {b, 49, 0}}},
		{"exact division", 400, []Weight{{a, 3}, {b, 1}}, []Share{{a, 3, 300}, {b, 1, 100}}},
	}
	for _, tc := range cases {
		got := Split(tc.amount, tc.weights)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func checkSplit(t *testing.T, amount int64, weights []Weight) []Share {
	t.Helper()
	shares := Split(amount, weights)
	positive := map[uuid.UUID]bool{}
	for _, w := range weights {
		if w.Seconds > 0 {
			positive[w.ArtistID] = true
		}
	}
	if amount <= 0 || len(positive) == 0 {
		if shares != nil {
			t.Fatalf("expected nil for amount %d weights %v, got %v", amount, weights, shares)
		}
		return nil
	}
	if len(shares) != len(positive) {
		t.Fatalf("got %d shares for %d artists", len(shares), len(positive))
	}
	var sum int64
	seen := map[uuid.UUID]bool{}
	for i, s := range shares {
		if s.AmountCents < 0 {
			t.Fatalf("negative share %+v (amount %d, weights %v)", s, amount, weights)
		}
		if seen[s.ArtistID] || !positive[s.ArtistID] {
			t.Fatalf("unexpected artist in %+v", shares)
		}
		seen[s.ArtistID] = true
		if i > 0 && shares[i-1].Seconds < s.Seconds {
			t.Fatalf("not ordered by seconds: %+v", shares)
		}
		sum += s.AmountCents
	}
	if sum != amount {
		t.Fatalf("shares sum to %d, want %d (weights %v)", sum, amount, weights)
	}
	return shares
}

func TestSplitProperties(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	for i := 0; i < 50000; i++ {
		n := r.Intn(40)
		weights := make([]Weight, n)
		for j := range weights {
			weights[j] = Weight{ArtistID: aid(byte(r.Intn(30))), Seconds: r.Int63n(3_000_000) - 1000}
		}
		amount := r.Int63n(5000) - 10
		if i%7 == 0 {
			amount = r.Int63n(6) // tiny amounts are where rounding bites
		}
		first := checkSplit(t, amount, weights)

		// Determinism: the same inputs in another order give the same result.
		shuffled := append([]Weight(nil), weights...)
		r.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		if second := Split(amount, shuffled); !reflect.DeepEqual(first, second) {
			t.Fatalf("order changed the result:\n%v\n%v", first, second)
		}

		// Away from the cap, every artist but the most-played is within half a
		// cent of their exact share.
		var total int64
		for _, s := range first {
			total += s.Seconds
		}
		for _, s := range first[min(1, len(first)):] {
			exact := float64(amount) * float64(s.Seconds) / float64(total)
			if d := float64(s.AmountCents) - exact; d > 0.5+1e-6 || (d < -0.5-1e-6 && first[0].AmountCents > 0) {
				t.Fatalf("share %+v is %.3f from exact %.3f", s, d, exact)
			}
		}
	}
}

func TestSplitHugeSeconds(t *testing.T) {
	a, b, c := aid(1), aid(2), aid(3)

	// A product that overflows 64 bits without a wide intermediate.
	got := checkSplit(t, 1_000_000_000_000, []Weight{{a, 3_000_000_000_000}, {b, 1_000_000_000_000}})
	if got[0].AmountCents != 750_000_000_000 || got[1].AmountCents != 250_000_000_000 {
		t.Fatalf("got %+v", got)
	}

	// A total that overflows 64 bits.
	got = checkSplit(t, 300, []Weight{{a, math.MaxInt64}, {b, math.MaxInt64}, {c, math.MaxInt64}})
	for _, s := range got {
		if s.AmountCents != 100 {
			t.Fatalf("got %+v", got)
		}
	}

	// The same artist repeated until its own sum overflows.
	got = checkSplit(t, 100, []Weight{{a, math.MaxInt64}, {a, math.MaxInt64}, {a, math.MaxInt64}, {b, 1}})
	if got[0].ArtistID != a || got[0].AmountCents != 100 {
		t.Fatalf("got %+v", got)
	}

	got = checkSplit(t, math.MaxInt64, []Weight{{a, math.MaxInt64}, {b, math.MaxInt64 - 1}, {c, 1}})
	if got[0].ArtistID != a {
		t.Fatalf("got %+v", got)
	}
}

func FuzzSplit(f *testing.F) {
	f.Add(int64(387), int64(21600), int64(7200), int64(0))
	f.Add(int64(1), int64(1), int64(1), int64(1))
	f.Add(int64(math.MaxInt64), int64(math.MaxInt64), int64(math.MaxInt64), int64(math.MaxInt64))
	f.Fuzz(func(t *testing.T, amount, s1, s2, s3 int64) {
		checkSplit(t, amount, []Weight{{aid(1), s1}, {aid(2), s2}, {aid(3), s3}})
	})
}
