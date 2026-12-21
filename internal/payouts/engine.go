package payouts

import (
	"bytes"
	"math/bits"
	"sort"

	"github.com/google/uuid"
)

// This file is the allocation arithmetic. It touches no database and no clock,
// so every rule here can be tested exhaustively.

// Breakdown is how one membership charge divides. The four parts always
// satisfy ChargedCents = ProcessingCents + SiteShareCents + DistributableCents.
type Breakdown struct {
	ChargedCents       int64 // what the member paid, net of refunds
	ProcessingCents    int64
	SiteShareCents     int64
	DistributableCents int64
}

// Distribute divides a charge: the card processing fee comes off first, then
// the site takes siteShareBPS basis points of what remains, rounded half-up to
// a cent, and the rest is distributable to artists.
//
// The processing fee is capped at the charge and the share at 0..10000 basis
// points, so no part is ever negative.
func Distribute(chargedCents, processingFeeCents, siteShareBPS int64) Breakdown {
	if chargedCents < 0 {
		chargedCents = 0
	}
	fee := min(max(processingFeeCents, 0), chargedCents)
	bps := min(max(siteShareBPS, 0), 10000)
	after := chargedCents - fee
	site := int64(mulDivRound(uint64(after), uint64(bps), 10000))
	return Breakdown{
		ChargedCents:       chargedCents,
		ProcessingCents:    fee,
		SiteShareCents:     site,
		DistributableCents: after - site,
	}
}

// Weight is an artist's listening time in a split.
type Weight struct {
	ArtistID uuid.UUID
	Seconds  int64
}

// Share is an artist's part of a split.
type Share struct {
	ArtistID    uuid.UUID
	Seconds     int64
	AmountCents int64
}

// Split divides amountCents among artists in proportion to seconds.
//
// The rounding rule: every artist except the most-played one receives their
// exact proportional share rounded to the nearest cent (half up); the
// most-played artist receives whatever is left, so the shares always sum to
// amountCents exactly. Ties for most-played, and the order of the result, go by
// seconds descending and then artist id ascending. No share is ever negative:
// if rounding up would hand out more than there is (only possible when the
// amount is a few cents spread over near-equal artists), later artists in that
// order receive what remains.
//
// Weights with no seconds are dropped and repeated artists are added together.
// The result is nil when there is nothing to split or nobody to give it to.
func Split(amountCents int64, weights []Weight) []Share {
	if amountCents <= 0 {
		return nil
	}
	merged := make(map[uuid.UUID]uint64, len(weights))
	for _, w := range weights {
		if w.Seconds <= 0 {
			continue
		}
		sum, carry := bits.Add64(merged[w.ArtistID], uint64(w.Seconds), 0)
		if carry != 0 {
			sum = ^uint64(0)
		}
		merged[w.ArtistID] = sum
	}
	if len(merged) == 0 {
		return nil
	}
	type entry struct {
		id      uuid.UUID
		seconds uint64
	}
	entries := make([]entry, 0, len(merged))
	for id, s := range merged {
		entries = append(entries, entry{id, s})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].seconds != entries[j].seconds {
			return entries[i].seconds > entries[j].seconds
		}
		return bytes.Compare(entries[i].id[:], entries[j].id[:]) < 0
	})

	// Work on scaled copies when the total would not fit in 64 bits. Halving
	// every weight keeps the proportions to within one part in 2^62.
	scaled := make([]uint64, len(entries))
	for i, e := range entries {
		scaled[i] = e.seconds
	}
	var total uint64
	for {
		total = 0
		overflow := false
		for _, s := range scaled {
			var carry uint64
			total, carry = bits.Add64(total, s, 0)
			if carry != 0 {
				overflow = true
				break
			}
		}
		if !overflow {
			break
		}
		for i := range scaled {
			scaled[i] >>= 1
		}
	}

	shares := make([]Share, len(entries))
	remaining := amountCents
	for i := 1; i < len(entries); i++ {
		part := min(int64(mulDivRound(uint64(amountCents), scaled[i], total)), remaining)
		remaining -= part
		shares[i] = Share{ArtistID: entries[i].id, Seconds: clampSeconds(entries[i].seconds), AmountCents: part}
	}
	shares[0] = Share{ArtistID: entries[0].id, Seconds: clampSeconds(entries[0].seconds), AmountCents: remaining}
	return shares
}

func clampSeconds(s uint64) int64 {
	const maxInt64 = 1<<63 - 1
	if s > maxInt64 {
		return maxInt64
	}
	return int64(s)
}

// mulDivRound returns a*b/d rounded half-up, using a 128-bit intermediate.
// It requires d > 0 and b <= d, which keeps the result no larger than a.
func mulDivRound(a, b, d uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	q, r := bits.Div64(hi, lo, d)
	if r >= d-r {
		q++
	}
	return q
}
