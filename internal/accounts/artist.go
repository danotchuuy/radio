package accounts

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/links"
	"github.com/danotchuuy/radio/internal/web"
)

const (
	maxArtistNameLen = 100
	maxBioLen        = 5000
	maxLinks         = 10
	maxLinkLabelLen  = 40
	maxLinkURLLen    = 500
)

// Slugs are 3-40 lowercase letters, digits and single hyphens, and start and
// end with a letter or digit.
var slugRE = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// linkJSON is one profile link. Platform is worked out from the URL when the
// link is shown (internal/links) and never stored.
type linkJSON struct {
	Label    string `json:"label"`
	URL      string `json:"url"`
	Platform string `json:"platform,omitempty"`
}

type artistJSON struct {
	ID              uuid.UUID  `json:"id"`
	Slug            string     `json:"slug"`
	Name            string     `json:"name"`
	Bio             string     `json:"bio"`
	Links           []linkJSON `json:"links"`
	ImageURL        *string    `json:"imageUrl"`
	TermsAcceptedAt *time.Time `json:"termsAcceptedAt"`
	StripeConnected bool       `json:"stripeConnected"`
	PayoutsEnabled  bool       `json:"payoutsEnabled"`
	PayoutsPaused   bool       `json:"payoutsPaused"`
	TwitchLinked    bool       `json:"twitchLinked"`
	TwitchTier      *int16     `json:"twitchTier"` // nil: subscriber access off
	PatreonLinked   bool       `json:"patreonLinked"`
	PatreonMinCents *int32     `json:"patreonMinCents"` // nil: patron access off; 1: any paying patron
}

func (m *Module) artistJSON(a store.Artist) artistJSON {
	out := artistJSON{
		ID:              a.ID,
		Slug:            a.Slug,
		Name:            a.Name,
		Bio:             a.Bio,
		Links:           []linkJSON{},
		TermsAcceptedAt: utcPtr(a.TermsAcceptedAt),
		StripeConnected: a.StripeAccountID != nil && *a.StripeAccountID != "",
		PayoutsEnabled:  a.PayoutsEnabled,
		PayoutsPaused:   a.PayoutsPaused,
		TwitchTier:      a.TwitchDefaultTier,
		PatreonMinCents: a.PatreonMinCents,
	}
	var stored []linkJSON
	if json.Unmarshal(a.Links, &stored) == nil {
		for _, l := range stored {
			out.Links = append(out.Links, linkJSON{Label: l.Label, URL: l.URL, Platform: links.Of(l.URL)})
		}
	}
	if a.ImageKey != nil && *a.ImageKey != "" {
		u := m.artURL(*a.ImageKey)
		out.ImageURL = &u
	}
	return out
}

// artURL is the public address of an image key: the edge serves GET /art/{key}.
// The key may be stored with or without the bucket's art/ prefix.
func (m *Module) artURL(key string) string {
	key = strings.TrimPrefix(strings.TrimPrefix(key, "/"), "art/")
	return m.d.Cfg.MediaBaseURL + "/art/" + key
}

func validSlug(s string) bool {
	return len(s) >= 3 && len(s) <= 40 && slugRE.MatchString(s)
}

func cleanLinks(in []linkJSON) ([]linkJSON, *web.Error) {
	if len(in) > maxLinks {
		return nil, invalid("Too many links.")
	}
	out := make([]linkJSON, 0, len(in))
	for _, l := range in {
		raw := strings.TrimSpace(l.URL)
		u, err := url.Parse(raw)
		if err != nil || len(raw) > maxLinkURLLen || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, invalid("Each link must be an http or https address.")
		}
		label, ok := cleanText(l.Label, maxLinkLabelLen, false)
		if !ok {
			return nil, invalid("A link's label is at most 40 characters.")
		}
		// A link to a known platform is labelled with its name unless the
		// artist gives another; any other link needs a label.
		if label == "" {
			if label = links.Name(links.Of(u.String())); label == links.Name(links.Website) {
				return nil, invalid("Each link to a website needs a short label.")
			}
		}
		out = append(out, linkJSON{Label: label, URL: u.String()})
	}
	return out, nil
}

func (m *Module) createArtist(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	var in struct {
		Name        string `json:"name"`
		Slug        string `json:"slug"`
		AcceptTerms bool   `json:"acceptTerms"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !in.AcceptTerms {
		return invalid("You must accept the artist terms.")
	}
	name, ok := cleanText(in.Name, maxArtistNameLen, false)
	if !ok || name == "" {
		return invalid("Enter an artist name.")
	}
	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	if !validSlug(slug) {
		return invalid("The address must be 3 to 40 lowercase letters, digits or hyphens.")
	}
	if id.IsArtist() {
		return conflict("This account already has an artist profile.")
	}
	termsVersion := m.d.Cfg.TermsVersion

	tx, err := m.d.Pool.Begin(r.Context())
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Context()) //nolint:errcheck // no-op after commit
	a, err := m.q.WithTx(tx).CreateArtist(r.Context(), store.CreateArtistParams{
		UserID:       id.UserID,
		Slug:         slug,
		Name:         name,
		TermsVersion: &termsVersion,
	})
	if err != nil {
		if c, dup := uniqueViolation(err); dup {
			if c == "artists_user_id_key" {
				return conflict("This account already has an artist profile.")
			}
			return conflict("That address is already taken.")
		}
		return err
	}
	err = audit.Write(r.Context(), tx, audit.Entry{
		ActorUserID: id.UserID,
		Actor:       "user",
		Action:      "artist.create",
		SubjectType: "artist",
		SubjectID:   a.ID.String(),
		Details: map[string]any{
			"slug":            a.Slug,
			"termsVersion":    termsVersion,
			"termsAcceptedAt": utcPtr(a.TermsAcceptedAt),
		},
	})
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return err
	}
	return m.writeArtist(w, r, a)
}

func (m *Module) getArtist(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	a, err := m.q.GetArtist(r.Context(), id.ArtistID)
	if err != nil {
		return err
	}
	return m.writeArtist(w, r, a)
}

// writeArtist answers with the profile, noting whether the account has a
// Twitch account to use as the subscriber-access channel.
func (m *Module) writeArtist(w http.ResponseWriter, r *http.Request, a store.Artist) error {
	out := m.artistJSON(a)
	_, err := m.q.GetTwitchIdentity(r.Context(), a.UserID)
	switch {
	case err == nil:
		out.TwitchLinked = true
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	_, err = m.q.GetProviderIdentity(r.Context(), store.GetProviderIdentityParams{UserID: a.UserID, Provider: "patreon"})
	switch {
	case err == nil:
		out.PatreonLinked = true
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (m *Module) patchArtist(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	var in struct {
		Name  *string     `json:"name"`
		Bio   *string     `json:"bio"`
		Links *[]linkJSON `json:"links"`
		// Lowest Twitch tier that unlocks the music, or null to turn
		// subscriber access off.
		TwitchTier json.RawMessage `json:"twitchTier"`
		// Lowest Patreon pledge in cents that unlocks the music (1: any
		// paying patron), or null to turn patron access off.
		PatreonMinCents json.RawMessage `json:"patreonMinCents"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	p := store.UpdateArtistParams{ID: id.ArtistID}
	if in.Name != nil {
		name, ok := cleanText(*in.Name, maxArtistNameLen, false)
		if !ok || name == "" {
			return invalid("Enter an artist name.")
		}
		p.Name = &name
	}
	if in.Bio != nil {
		bio, ok := cleanText(*in.Bio, maxBioLen, true)
		if !ok {
			return invalid("The bio is too long.")
		}
		p.Bio = &bio
	}
	if in.Links != nil {
		cleaned, verr := cleanLinks(*in.Links)
		if verr != nil {
			return verr
		}
		b, err := json.Marshal(cleaned)
		if err != nil {
			return err
		}
		p.Links = b
	}
	setTwitch := len(in.TwitchTier) > 0
	var tier *int16
	if setTwitch && string(in.TwitchTier) != "null" {
		var t int16
		if json.Unmarshal(in.TwitchTier, &t) != nil || t < 1 || t > 3 {
			return invalid("The Twitch tier must be 1, 2 or 3.")
		}
		tier = &t
	}
	setPatreon := len(in.PatreonMinCents) > 0
	var minCents *int32
	if setPatreon && string(in.PatreonMinCents) != "null" {
		var c int32
		if json.Unmarshal(in.PatreonMinCents, &c) != nil || c < 1 || c > maxPledgeCents {
			return invalid("The Patreon amount must be a whole number of cents from 1 to 1000000.")
		}
		minCents = &c
	}
	ctx := r.Context()
	var campaignID *string
	if minCents != nil {
		// Asked before the transaction: it waits on Patreon.
		cid, _, err := m.patreonCampaignFor(ctx, id.UserID)
		if err != nil {
			return err
		}
		campaignID = &cid
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	a, err := q.UpdateArtist(ctx, p)
	if err != nil {
		return err
	}
	if setTwitch {
		sp := store.SetArtistTwitchAccessParams{ID: a.ID, Tier: tier}
		if tier != nil {
			channel, err := q.GetTwitchIdentity(ctx, a.UserID)
			if errors.Is(err, pgx.ErrNoRows) {
				return conflict("Link your Twitch account on the Account page first.")
			}
			if err != nil {
				return err
			}
			sp.BroadcasterID = &channel
		}
		before := a.TwitchDefaultTier
		if a, err = q.SetArtistTwitchAccess(ctx, sp); err != nil {
			return err
		}
		if (before == nil) != (tier == nil) || (before != nil && *before != *tier) {
			err = audit.Write(ctx, tx, audit.Entry{
				ActorUserID: id.UserID, Actor: "user", Action: "artist.twitch_access",
				SubjectType: "artist", SubjectID: a.ID.String(),
				Details: map[string]any{"tier": tier},
			})
			if err != nil {
				return err
			}
		}
	}
	if setPatreon {
		before := a.PatreonMinCents
		if a, err = q.SetArtistPatreonAccess(ctx, store.SetArtistPatreonAccessParams{ID: a.ID, CampaignID: campaignID, MinCents: minCents}); err != nil {
			if _, dup := uniqueViolation(err); dup {
				return conflict("That Patreon page is already used by another artist.")
			}
			return err
		}
		if (before == nil) != (minCents == nil) || (before != nil && *before != *minCents) {
			err = audit.Write(ctx, tx, audit.Entry{
				ActorUserID: id.UserID, Actor: "user", Action: "artist.patreon_access",
				SubjectType: "artist", SubjectID: a.ID.String(),
				Details: map[string]any{"minCents": minCents},
			})
			if err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return m.writeArtist(w, r, a)
}

// maxPledgeCents bounds a minimum pledge: $10,000.
const maxPledgeCents = 1_000_000
