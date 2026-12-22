package accounts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// Access for Patreon supporters. An artist links the Patreon account that
// owns their creator page (campaign) and sets the lowest pledge that unlocks
// their music. A listener links theirs; one call to Patreon returns every
// page they are a member of, with their status and what their payment covers.
//
// Only active, paying patrons count: patron_status "active_patron" and not a
// free trial, at currently_entitled_amount_cents. A declined payment
// (declined_patron) or a free membership gives no access.

// patreonScopes are asked for when Patreon is linked: identity and
// memberships for listeners, campaigns for artists' own pages and tiers.
const patreonScopes = "identity identity.memberships campaigns"

const (
	scopeMemberships = "identity.memberships"
	scopeCampaigns   = "campaigns"
)

// savePatreonTokens stores tokens after Patreon is linked and queues a whole
// check of the listener's memberships.
func (m *Module) savePatreonTokens(ctx context.Context, userID uuid.UUID, tok tokenSet) error {
	var job func(context.Context, pgx.Tx) error
	if hasScope(tok.Scope, scopeMemberships) {
		job = func(ctx context.Context, tx pgx.Tx) error {
			_, err := m.d.River.InsertTx(ctx, tx, PatreonCheckArgs{UserID: userID}, nil)
			return err
		}
	}
	return m.saveTokens(ctx, "patreon", userID, tok, job)
}

// forgetPatreon removes everything the site keeps from a person's Patreon
// account, and turns off patron access for their artist profile.
func forgetPatreon(ctx context.Context, q *store.Queries, userID uuid.UUID) error {
	if err := q.DeleteProviderTokens(ctx, store.DeleteProviderTokensParams{UserID: userID, Provider: "patreon"}); err != nil {
		return err
	}
	if err := q.DeletePatreonMemberships(ctx, userID); err != nil {
		return err
	}
	return q.ClearArtistPatreonAccess(ctx, userID)
}

// jsonAPIRef is a JSON:API relationship to one resource.
type jsonAPIRef struct {
	Data *struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	} `json:"data"`
}

// patronAmounts asks Patreon what each of the listener's memberships covers:
// campaign id -> cents, for active, paying memberships only.
func (c *providerClient) patronAmounts(ctx context.Context) (map[string]int, error) {
	q := url.Values{
		"include":        {"memberships,memberships.campaign"},
		"fields[member]": {"patron_status,currently_entitled_amount_cents,is_free_trial"},
	}
	var out struct {
		Included []struct {
			Type       string `json:"type"`
			Attributes struct {
				PatronStatus *string `json:"patron_status"`
				Cents        int     `json:"currently_entitled_amount_cents"`
				FreeTrial    *bool   `json:"is_free_trial"`
			} `json:"attributes"`
			Relationships struct {
				Campaign jsonAPIRef `json:"campaign"`
			} `json:"relationships"`
		} `json:"included"`
	}
	status, err := c.get(ctx, "/identity", q, &out)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errNoTokens
	default:
		return nil, fmt.Errorf("patreon memberships: status %d", status)
	}
	amounts := map[string]int{}
	for _, inc := range out.Included {
		a := inc.Attributes
		if inc.Type != "member" || inc.Relationships.Campaign.Data == nil {
			continue
		}
		if a.PatronStatus == nil || *a.PatronStatus != "active_patron" || (a.FreeTrial != nil && *a.FreeTrial) || a.Cents <= 0 {
			continue
		}
		amounts[inc.Relationships.Campaign.Data.ID] = a.Cents
	}
	return amounts, nil
}

// patreonTier is one tier of an artist's Patreon page.
type patreonTier struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	AmountCents int    `json:"amountCents"`
}

var errNoCampaign = errors.New("accounts: no patreon creator page")

// campaign reads the person's own Patreon page and its published tiers,
// cheapest first.
func (c *providerClient) campaign(ctx context.Context) (string, []patreonTier, error) {
	q := url.Values{
		"include":      {"tiers"},
		"fields[tier]": {"title,amount_cents,published"},
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Included []struct {
			ID         string `json:"id"`
			Type       string `json:"type"`
			Attributes struct {
				Title     string `json:"title"`
				Cents     int    `json:"amount_cents"`
				Published *bool  `json:"published"`
			} `json:"attributes"`
		} `json:"included"`
	}
	status, err := c.get(ctx, "/campaigns", q, &out)
	if err != nil {
		return "", nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", nil, errNoTokens
	default:
		return "", nil, fmt.Errorf("patreon campaigns: status %d", status)
	}
	if len(out.Data) == 0 {
		return "", nil, errNoCampaign
	}
	tiers := []patreonTier{}
	for _, inc := range out.Included {
		a := inc.Attributes
		// Patreon lists a free tier at 0 cents; free members never count.
		if inc.Type != "tier" || a.Cents <= 0 || (a.Published != nil && !*a.Published) {
			continue
		}
		tiers = append(tiers, patreonTier{ID: inc.ID, Title: a.Title, AmountCents: a.Cents})
	}
	sort.SliceStable(tiers, func(i, j int) bool { return tiers[i].AmountCents < tiers[j].AmountCents })
	return out.Data[0].ID, tiers, nil
}

// storePatronAmounts records the answer for every artist with patron access
// the listener supports, and returns their ids.
func (m *Module) storePatronAmounts(ctx context.Context, userID uuid.UUID, amounts map[string]int, now time.Time) ([]uuid.UUID, error) {
	ids := make([]string, 0, len(amounts))
	for id := range amounts {
		ids = append(ids, id)
	}
	supported := []uuid.UUID{}
	if len(ids) == 0 {
		return supported, nil
	}
	rows, err := m.q.ListPatreonArtistsByCampaign(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		err := m.q.UpsertPatreonMembership(ctx, store.UpsertPatreonMembershipParams{
			UserID: userID, ArtistID: r.ID, CampaignID: r.CampaignID, AmountCents: int32(amounts[r.CampaignID]), CheckedAt: now,
		})
		if err != nil {
			return nil, err
		}
		supported = append(supported, r.ID)
	}
	return supported, nil
}

// PatronCents is what the listener's active Patreon membership of an
// artist's page (campaignID) covers, in cents, 0 for none. Answers are reused
// like Twitch's: an hour, five minutes for "none", a day when Patreon cannot
// be reached. media calls it at play time.
func (m *Module) PatronCents(ctx context.Context, userID, artistID uuid.UUID, campaignID string) (int, error) {
	row, err := m.q.GetPatreonMembership(ctx, store.GetPatreonMembershipParams{UserID: userID, ArtistID: artistID})
	have := err == nil && row.CampaignID == campaignID
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	now := m.now()
	fresh := accessFresh
	if have && row.AmountCents == 0 {
		fresh = accessFreshNone
	}
	if have && now.Sub(row.CheckedAt) < fresh {
		return int(row.AmountCents), nil
	}
	c, err := m.clientFor(ctx, "patreon", userID, scopeMemberships)
	if errors.Is(err, errNoTokens) {
		return 0, nil
	}
	var amounts map[string]int
	if err == nil {
		amounts, err = c.patronAmounts(ctx)
		if errors.Is(err, errNoTokens) {
			return 0, nil
		}
	}
	if err != nil {
		if have && now.Sub(row.CheckedAt) < accessStale {
			m.log.WarnContext(ctx, "accounts: patreon check failed, using the last answer", "err", err)
			return int(row.AmountCents), nil
		}
		return 0, err
	}
	if _, err := m.storePatronAmounts(ctx, userID, amounts, now); err != nil {
		return 0, err
	}
	cents := amounts[campaignID]
	err = m.q.UpsertPatreonMembership(ctx, store.UpsertPatreonMembershipParams{
		UserID: userID, ArtistID: artistID, CampaignID: campaignID, AmountCents: int32(cents), CheckedAt: now,
	})
	return cents, err
}

// checkAllPatreon refreshes the listener's memberships of every artist with
// patron access.
func (m *Module) checkAllPatreon(ctx context.Context, userID uuid.UUID) error {
	c, err := m.clientFor(ctx, "patreon", userID, scopeMemberships)
	if errors.Is(err, errNoTokens) {
		return nil
	}
	if err != nil {
		return err
	}
	amounts, err := c.patronAmounts(ctx)
	if errors.Is(err, errNoTokens) {
		return nil
	}
	if err != nil {
		return err
	}
	now := m.now()
	supported, err := m.storePatronAmounts(ctx, userID, amounts, now)
	if err != nil {
		return err
	}
	err = m.q.ZeroOtherPatreonMemberships(ctx, store.ZeroOtherPatreonMembershipsParams{UserID: userID, Keep: supported, CheckedAt: now})
	if err != nil {
		return err
	}
	return m.q.SetPatreonCheckedAt(ctx, store.SetPatreonCheckedAtParams{ID: userID, CheckedAt: now})
}

// PatreonCheckArgs is the job that runs a whole check after Patreon is linked.
type PatreonCheckArgs struct {
	UserID uuid.UUID `json:"user_id"`
}

func (PatreonCheckArgs) Kind() string { return "accounts_patreon_check" }

func (PatreonCheckArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3, UniqueOpts: river.UniqueOpts{ByArgs: true, ByPeriod: checkEvery}}
}

type patreonCheckWorker struct {
	river.WorkerDefaults[PatreonCheckArgs]
	m *Module
}

func (w *patreonCheckWorker) Timeout(*river.Job[PatreonCheckArgs]) time.Duration {
	return 5 * time.Minute
}

func (w *patreonCheckWorker) Work(ctx context.Context, job *river.Job[PatreonCheckArgs]) error {
	return w.m.checkAllPatreon(ctx, job.Args.UserID)
}

// patreonCampaignFor reads the artist's own Patreon page, mapping failures
// to what the artist should be told.
func (m *Module) patreonCampaignFor(ctx context.Context, userID uuid.UUID) (string, []patreonTier, error) {
	c, err := m.clientFor(ctx, "patreon", userID, scopeCampaigns)
	if err == nil {
		var id string
		var tiers []patreonTier
		if id, tiers, err = c.campaign(ctx); err == nil {
			return id, tiers, nil
		}
	}
	switch {
	case errors.Is(err, errNoTokens):
		return "", nil, conflict("Link your Patreon account on the Account page first.")
	case errors.Is(err, errNoCampaign):
		return "", nil, conflict("Your Patreon account has no creator page.")
	}
	m.log.WarnContext(ctx, "accounts: patreon campaign", "err", err)
	return "", nil, web.Err(http.StatusBadGateway, "upstream_error", "Patreon could not be reached. Try again in a minute.")
}

// Routes ----------------------------------------------------------------------

// GET /api/artist/patreon/tiers
func (m *Module) getPatreonTiers(w http.ResponseWriter, r *http.Request) error {
	_, tiers, err := m.patreonCampaignFor(r.Context(), web.IdentityFrom(r.Context()).UserID)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": tiers})
	return nil
}

type patreonMembershipJSON struct {
	Artist      artistCardJSON `json:"artist"`
	AmountCents int            `json:"amountCents"`
}

type patreonMembershipsJSON struct {
	Items     []patreonMembershipJSON `json:"items"`
	CheckedAt *time.Time              `json:"checkedAt"`
}

func (m *Module) patreonMemberships(ctx context.Context, userID uuid.UUID) (patreonMembershipsJSON, error) {
	out := patreonMembershipsJSON{Items: []patreonMembershipJSON{}}
	checked, err := m.q.GetPatreonCheckedAt(ctx, userID)
	if err != nil {
		return out, err
	}
	out.CheckedAt = utcPtr(checked)
	rows, err := m.q.ListPatreonSupportedArtists(ctx, userID)
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		card := artistCardJSON{ID: r.ID, Slug: r.Slug, Name: r.Name}
		if r.ImageKey != nil && *r.ImageKey != "" {
			u := m.artURL(*r.ImageKey)
			card.ImageURL = &u
		}
		out.Items = append(out.Items, patreonMembershipJSON{Artist: card, AmountCents: int(r.AmountCents)})
	}
	return out, nil
}

// GET /api/me/patreon/memberships
func (m *Module) getPatreonMemberships(w http.ResponseWriter, r *http.Request) error {
	out, err := m.patreonMemberships(r.Context(), web.IdentityFrom(r.Context()).UserID)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// POST /api/me/patreon/memberships/refresh
func (m *Module) refreshPatreonMemberships(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	userID := web.IdentityFrom(ctx).UserID
	row, err := m.q.GetProviderTokens(ctx, store.GetProviderTokensParams{UserID: userID, Provider: "patreon"})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !hasScope(row.Scopes, scopeMemberships)) {
		return conflict("Link your Patreon account again to let the site check your memberships.")
	}
	if err != nil {
		return err
	}
	now := m.now()
	n, err := m.q.ClaimPatreonCheck(ctx, store.ClaimPatreonCheckParams{ID: userID, Now: now, NotBefore: now.Add(-checkEvery)})
	if err != nil {
		return err
	}
	if n == 1 {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := m.checkAllPatreon(cctx, userID)
		cancel()
		if err != nil {
			m.log.WarnContext(ctx, "accounts: patreon check", "err", err)
			return web.Err(http.StatusBadGateway, "upstream_error", "Patreon could not be reached. Try again in a minute.")
		}
	}
	out, err := m.patreonMemberships(ctx, userID)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

