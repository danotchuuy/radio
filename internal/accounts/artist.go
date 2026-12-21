package accounts

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/audit"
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

type linkJSON struct {
	Label string `json:"label"`
	URL   string `json:"url"`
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
	}
	var links []linkJSON
	if json.Unmarshal(a.Links, &links) == nil && links != nil {
		out.Links = links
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
		label, ok := cleanText(l.Label, maxLinkLabelLen, false)
		if !ok || label == "" {
			return nil, invalid("Each link needs a short label.")
		}
		raw := strings.TrimSpace(l.URL)
		u, err := url.Parse(raw)
		if err != nil || len(raw) > maxLinkURLLen || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, invalid("Each link must be an http or https address.")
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
	web.WriteJSON(w, http.StatusOK, m.artistJSON(a))
	return nil
}

func (m *Module) getArtist(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	a, err := m.q.GetArtist(r.Context(), id.ArtistID)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, m.artistJSON(a))
	return nil
}

func (m *Module) patchArtist(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	var in struct {
		Name  *string     `json:"name"`
		Bio   *string     `json:"bio"`
		Links *[]linkJSON `json:"links"`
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
		links, verr := cleanLinks(*in.Links)
		if verr != nil {
			return verr
		}
		b, err := json.Marshal(links)
		if err != nil {
			return err
		}
		p.Links = b
	}
	a, err := m.q.UpdateArtist(r.Context(), p)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, m.artistJSON(a))
	return nil
}
