package payouts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"time"

	"github.com/google/uuid"
)

// Rules are the abuse-review thresholds. The real values live in a private
// JSON file named by ABUSE_RULES_FILE; abuse-rules.example.json shows the
// shape. Shares are basis points (10000 = all of it). A rule whose thresholds
// are zero is off, so the placeholder file holds nothing if used as it is.
type Rules struct {
	// A member whose listening is essentially one artist, around the clock.
	SingleArtist struct {
		Disabled       bool  `json:"disabled"`
		MinSeconds     int64 `json:"min_seconds"`      // member's credited seconds in the month
		MinArtistShare int64 `json:"min_artist_share"` // of those seconds going to one artist
	} `json:"single_artist"`
	// Many member accounts at one address feeding one artist.
	SharedAddress struct {
		Disabled       bool  `json:"disabled"`
		MinAccounts    int   `json:"min_accounts"`
		MinArtistShare int64 `json:"min_artist_share"` // of each account's seconds going to that artist
	} `json:"shared_address"`
	// An artist whose month's income comes mostly from a few new accounts.
	NewAccounts struct {
		Disabled       bool  `json:"disabled"`
		MaxAccountDays int   `json:"max_account_age_days"` // "new" = created this many days before month end, or later
		MaxAccounts    int   `json:"max_accounts"`         // "a few"
		MinIncomeShare int64 `json:"min_income_share"`     // of the artist's month income from those accounts
		MinIncomeCents int64 `json:"min_income_cents"`     // ignore artists earning less than this in the month
	} `json:"new_accounts"`
}

// DefaultRules are deliberately conservative: without the private file only
// blatant patterns are held for review.
func DefaultRules() Rules {
	var r Rules
	r.SingleArtist.MinSeconds = 400 * 3600
	r.SingleArtist.MinArtistShare = 9500
	r.SharedAddress.MinAccounts = 5
	r.SharedAddress.MinArtistShare = 8000
	r.NewAccounts.MaxAccountDays = 45
	r.NewAccounts.MaxAccounts = 3
	r.NewAccounts.MinIncomeShare = 8000
	r.NewAccounts.MinIncomeCents = 1000
	return r
}

// LoadRules reads the private thresholds. With no path, or no file at the
// path, it returns the defaults; a file that exists but cannot be read or
// parsed is an error, so a typo never silently loosens the rules. Fields the
// file leaves out keep their defaults.
func LoadRules(path string) (Rules, error) {
	r := DefaultRules()
	if path == "" {
		return r, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, fmt.Errorf("abuse rules: %w", err)
	}
	// The same file also holds the playback thresholds read by internal/media.
	// Name those keys here so they are accepted, while any other unknown key
	// is still rejected.
	file := struct {
		*Rules
		MaxSimultaneousSessions        json.RawMessage `json:"maxSimultaneousSessions"`
		MaxCreditedPlaysPerTrackPerDay json.RawMessage `json:"maxCreditedPlaysPerTrackPerDay"`
	}{Rules: &r}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return r, fmt.Errorf("abuse rules %s: %w", path, err)
	}
	return r, nil
}

const (
	reasonSingleArtist  = "single_artist_around_the_clock"
	reasonSharedAddress = "shared_address"
	reasonNewAccounts   = "income_from_few_new_accounts"
)

// reviewAllocation is one 'listening' allocation of the month under review.
type reviewAllocation struct {
	ID          uuid.UUID
	UserID      uuid.UUID
	ArtistID    uuid.UUID
	AmountCents int64
}

type addressListen struct {
	Address  string // opaque: the stored hash, as a map key
	ArtistID uuid.UUID
	UserID   uuid.UUID
}

type reviewInput struct {
	MonthEnd     time.Time
	Listening    map[uuid.UUID]map[uuid.UUID]int64 // member -> artist -> credited seconds
	Allocations  []reviewAllocation
	Addresses    []addressListen
	ArtistIncome map[uuid.UUID]int64 // artist -> month income from members' fees
	NewUsers     map[uuid.UUID]bool  // members created inside the "new" window
}

// flagDraft is a flag to open, with the allocations it holds.
type flagDraft struct {
	UserID        *uuid.UUID
	ArtistID      uuid.UUID
	Reason        string
	Details       map[string]any
	AllocationIDs []uuid.UUID
	HeldCents     int64
}

// evaluateRules decides which of the month's allocations to hold. It is pure:
// the same input always gives the same flags in the same order.
func evaluateRules(rules Rules, in reviewInput) []flagDraft {
	type pair struct{ user, artist uuid.UUID }
	byPair := map[pair][]reviewAllocation{}
	for _, a := range in.Allocations {
		k := pair{a.UserID, a.ArtistID}
		byPair[k] = append(byPair[k], a)
	}
	totals := map[uuid.UUID]int64{}
	for user, artists := range in.Listening {
		for _, s := range artists {
			totals[user] += s
		}
	}
	share := func(user, artist uuid.UUID) int64 { // basis points of the member's listening
		if totals[user] <= 0 {
			return 0
		}
		return int64(mulDivRound(10000, uint64(in.Listening[user][artist]), uint64(totals[user])))
	}
	collect := func(d *flagDraft, user, artist uuid.UUID) {
		for _, a := range byPair[pair{user, artist}] {
			d.AllocationIDs = append(d.AllocationIDs, a.ID)
			d.HeldCents += a.AmountCents
		}
	}
	var out []flagDraft

	if r := rules.SingleArtist; !r.Disabled && r.MinSeconds > 0 && r.MinArtistShare > 0 {
		for user, artists := range in.Listening {
			if totals[user] < r.MinSeconds {
				continue
			}
			for artist := range artists {
				if share(user, artist) < r.MinArtistShare {
					continue
				}
				u := user
				d := flagDraft{UserID: &u, ArtistID: artist, Reason: reasonSingleArtist, Details: map[string]any{
					"member_seconds": totals[user], "artist_seconds": artists[artist],
				}}
				collect(&d, user, artist)
				out = append(out, d)
			}
		}
	}

	if r := rules.SharedAddress; !r.Disabled && r.MinAccounts > 1 && r.MinArtistShare > 0 {
		type group struct {
			address string
			artist  uuid.UUID
		}
		groups := map[group]map[uuid.UUID]bool{}
		for _, l := range in.Addresses {
			if share(l.UserID, l.ArtistID) < r.MinArtistShare {
				continue
			}
			k := group{l.Address, l.ArtistID}
			if groups[k] == nil {
				groups[k] = map[uuid.UUID]bool{}
			}
			groups[k][l.UserID] = true
		}
		// One flag per artist, covering every qualifying address group.
		perArtist := map[uuid.UUID]map[uuid.UUID]bool{}
		addresses := map[uuid.UUID]int{}
		for k, users := range groups {
			if len(users) < r.MinAccounts {
				continue
			}
			if perArtist[k.artist] == nil {
				perArtist[k.artist] = map[uuid.UUID]bool{}
			}
			for u := range users {
				perArtist[k.artist][u] = true
			}
			addresses[k.artist]++
		}
		for artist, users := range perArtist {
			ids := sortedIDs(users)
			d := flagDraft{ArtistID: artist, Reason: reasonSharedAddress, Details: map[string]any{
				"accounts": len(ids), "addresses": addresses[artist], "user_ids": ids,
			}}
			for _, u := range ids {
				collect(&d, u, artist)
			}
			out = append(out, d)
		}
	}

	if r := rules.NewAccounts; !r.Disabled && r.MaxAccounts > 0 && r.MinIncomeShare > 0 {
		type contribution struct {
			user  uuid.UUID
			cents int64
		}
		perArtist := map[uuid.UUID]map[uuid.UUID]int64{}
		for _, a := range in.Allocations {
			if !in.NewUsers[a.UserID] {
				continue
			}
			if perArtist[a.ArtistID] == nil {
				perArtist[a.ArtistID] = map[uuid.UUID]int64{}
			}
			perArtist[a.ArtistID][a.UserID] += a.AmountCents
		}
		for artist, users := range perArtist {
			income := in.ArtistIncome[artist]
			if income <= 0 || income < r.MinIncomeCents {
				continue
			}
			list := make([]contribution, 0, len(users))
			for u, c := range users {
				list = append(list, contribution{u, c})
			}
			sort.Slice(list, func(i, j int) bool {
				if list[i].cents != list[j].cents {
					return list[i].cents > list[j].cents
				}
				return bytes.Compare(list[i].user[:], list[j].user[:]) < 0
			})
			if len(list) > r.MaxAccounts {
				list = list[:r.MaxAccounts]
			}
			var fromNew int64
			for _, c := range list {
				fromNew += c.cents
			}
			// fromNew/income >= MinIncomeShare/10000, without dividing.
			if fromNew*10000 < income*r.MinIncomeShare {
				continue
			}
			ids := make([]uuid.UUID, len(list))
			for i, c := range list {
				ids[i] = c.user
			}
			d := flagDraft{ArtistID: artist, Reason: reasonNewAccounts, Details: map[string]any{
				"accounts": len(ids), "user_ids": ids, "income_cents": income, "from_new_accounts_cents": fromNew,
			}}
			for _, u := range ids {
				collect(&d, u, artist)
			}
			out = append(out, d)
		}
	}

	// A flag that would hold nothing is not worth a reviewer's time.
	kept := out[:0]
	for _, d := range out {
		if len(d.AllocationIDs) > 0 {
			sort.Slice(d.AllocationIDs, func(i, j int) bool {
				return bytes.Compare(d.AllocationIDs[i][:], d.AllocationIDs[j][:]) < 0
			})
			kept = append(kept, d)
		}
	}
	sort.Slice(kept, func(i, j int) bool {
		a, b := kept[i], kept[j]
		if a.Reason != b.Reason {
			return a.Reason < b.Reason
		}
		if c := bytes.Compare(a.ArtistID[:], b.ArtistID[:]); c != 0 {
			return c < 0
		}
		var au, bu uuid.UUID
		if a.UserID != nil {
			au = *a.UserID
		}
		if b.UserID != nil {
			bu = *b.UserID
		}
		return bytes.Compare(au[:], bu[:]) < 0
	})
	return kept
}

func sortedIDs(set map[uuid.UUID]bool) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return bytes.Compare(ids[i][:], ids[j][:]) < 0 })
	return ids
}
