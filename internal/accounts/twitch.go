package accounts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// Twitch subscriber access. With the listener's permission the site asks
// Twitch whether they subscribe to an artist's channel, and at which tier.
// Twitch has no call listing every channel a user subscribes to, only a check
// of one channel at a time, so a whole check looks at the channels the
// listener follows that belong to artists with access turned on.

// twitchScopes are asked for whenever Twitch is linked or used to sign in.
const twitchScopes = "user:read:subscriptions user:read:follows"

const (
	scopeSubscriptions = "user:read:subscriptions"
	scopeFollows       = "user:read:follows"

	// A stored answer about one artist is used for this long before the
	// provider is asked again at play time; "no" for less, so someone who
	// has just subscribed or pledged is not kept waiting.
	accessFresh     = time.Hour
	accessFreshNone = 5 * time.Minute
	// When the provider cannot be reached, an older answer is still trusted for this long.
	accessStale = 24 * time.Hour
	// A listener can ask for a whole check again this often.
	checkEvery = time.Minute
	// Pages of 100 followed channels read in one whole check.
	maxFollowPages = 20
)

// saveTwitchTokens stores a listener's Twitch tokens after a link or sign-in
// and queues a whole check of their subscriptions.
func (m *Module) saveTwitchTokens(ctx context.Context, userID uuid.UUID, tok tokenSet) error {
	var job func(context.Context, pgx.Tx) error
	if hasScope(tok.Scope, scopeSubscriptions) {
		job = func(ctx context.Context, tx pgx.Tx) error {
			_, err := m.d.River.InsertTx(ctx, tx, TwitchCheckArgs{UserID: userID}, nil)
			return err
		}
	}
	return m.saveTokens(ctx, "twitch", userID, tok, job)
}

// forgetTwitch removes everything the site keeps from a person's Twitch
// account, and turns off subscriber access for their artist profile.
func forgetTwitch(ctx context.Context, q *store.Queries, userID uuid.UUID) error {
	if err := q.DeleteProviderTokens(ctx, store.DeleteProviderTokensParams{UserID: userID, Provider: "twitch"}); err != nil {
		return err
	}
	if err := q.DeleteTwitchSubscriptions(ctx, userID); err != nil {
		return err
	}
	return q.ClearArtistTwitchAccess(ctx, userID)
}

// twitchClient asks Helix about one listener.
type twitchClient struct{ *providerClient }

func (m *Module) twitchClientFor(ctx context.Context, userID uuid.UUID) (twitchClient, error) {
	c, err := m.clientFor(ctx, "twitch", userID, scopeSubscriptions)
	return twitchClient{c}, err
}

// subscriptionTier asks Twitch whether the listener subscribes to a channel:
// 0 for no, else the tier (Prime counts as Tier 1, as Twitch reports it).
func (c *twitchClient) subscriptionTier(ctx context.Context, broadcasterID string) (int, error) {
	var out struct {
		Data []struct {
			Tier string `json:"tier"`
		} `json:"data"`
	}
	status, err := c.get(ctx, "/subscriptions/user", url.Values{"broadcaster_id": {broadcasterID}, "user_id": {c.externalID}}, &out)
	if err != nil {
		return 0, err
	}
	switch status {
	case http.StatusOK:
		if len(out.Data) == 0 {
			return 0, nil
		}
		return parseTier(out.Data[0].Tier), nil
	case http.StatusNotFound:
		return 0, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return 0, errNoTokens
	}
	return 0, fmt.Errorf("twitch subscription check: status %d", status)
}

func parseTier(s string) int {
	switch s {
	case "1000":
		return 1
	case "2000":
		return 2
	case "3000":
		return 3
	}
	return 0
}

// followedChannels lists the ids of channels the listener follows.
func (c *twitchClient) followedChannels(ctx context.Context) ([]string, error) {
	if !hasScope(c.scopes, scopeFollows) {
		return nil, nil
	}
	var ids []string
	cursor := ""
	for page := 0; page < maxFollowPages; page++ {
		q := url.Values{"user_id": {c.externalID}, "first": {"100"}}
		if cursor != "" {
			q.Set("after", cursor)
		}
		var out struct {
			Data []struct {
				BroadcasterID string `json:"broadcaster_id"`
			} `json:"data"`
			Pagination struct {
				Cursor string `json:"cursor"`
			} `json:"pagination"`
		}
		status, err := c.get(ctx, "/channels/followed", q, &out)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("twitch followed channels: status %d", status)
		}
		for _, d := range out.Data {
			ids = append(ids, d.BroadcasterID)
		}
		if out.Pagination.Cursor == "" || len(out.Data) == 0 {
			break
		}
		cursor = out.Pagination.Cursor
	}
	return ids, nil
}

// TwitchTier is the listener's Twitch subscription tier to an artist's
// channel, 0 for none. An answer under an hour old is reused; otherwise
// Twitch is asked, falling back to an answer under a day old when Twitch
// cannot be reached. media calls it at play time.
func (m *Module) TwitchTier(ctx context.Context, userID, artistID uuid.UUID, broadcasterID string) (int, error) {
	row, err := m.q.GetTwitchSubscription(ctx, store.GetTwitchSubscriptionParams{UserID: userID, ArtistID: artistID})
	have := err == nil && row.BroadcasterID == broadcasterID
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	now := m.now()
	fresh := accessFresh
	if have && row.Tier == 0 {
		fresh = accessFreshNone
	}
	if have && now.Sub(row.CheckedAt) < fresh {
		return int(row.Tier), nil
	}
	c, err := m.twitchClientFor(ctx, userID)
	if errors.Is(err, errNoTokens) {
		return 0, nil
	}
	var tier int
	if err == nil {
		tier, err = c.subscriptionTier(ctx, broadcasterID)
		if errors.Is(err, errNoTokens) {
			return 0, nil
		}
	}
	if err != nil {
		if have && now.Sub(row.CheckedAt) < accessStale {
			m.log.WarnContext(ctx, "accounts: twitch check failed, using the last answer", "err", err)
			return int(row.Tier), nil
		}
		return 0, err
	}
	err = m.q.UpsertTwitchSubscription(ctx, store.UpsertTwitchSubscriptionParams{
		UserID: userID, ArtistID: artistID, BroadcasterID: broadcasterID, Tier: int16(tier), CheckedAt: now,
	})
	return tier, err
}

// checkAllTwitch asks Twitch about every artist with subscriber access whose
// channel the listener follows, and every artist they were subscribed to.
func (m *Module) checkAllTwitch(ctx context.Context, userID uuid.UUID) error {
	c, err := m.twitchClientFor(ctx, userID)
	if errors.Is(err, errNoTokens) {
		return nil
	}
	if err != nil {
		return err
	}
	follows, err := c.followedChannels(ctx)
	if err != nil {
		return err
	}
	artists := map[uuid.UUID]string{}
	if len(follows) > 0 {
		rows, err := m.q.ListTwitchArtistsByChannel(ctx, follows)
		if err != nil {
			return err
		}
		for _, r := range rows {
			artists[r.ID] = r.BroadcasterID
		}
	}
	rows, err := m.q.ListTwitchArtistsToRecheck(ctx, userID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		artists[r.ID] = r.BroadcasterID
	}
	for artistID, channel := range artists {
		tier, err := c.subscriptionTier(ctx, channel)
		if errors.Is(err, errNoTokens) {
			return nil
		}
		if err != nil {
			return err
		}
		err = m.q.UpsertTwitchSubscription(ctx, store.UpsertTwitchSubscriptionParams{
			UserID: userID, ArtistID: artistID, BroadcasterID: channel, Tier: int16(tier), CheckedAt: m.now(),
		})
		if err != nil {
			return err
		}
	}
	return m.q.SetTwitchCheckedAt(ctx, store.SetTwitchCheckedAtParams{ID: userID, CheckedAt: m.now()})
}

// TwitchCheckArgs is the job that runs a whole check after a link or sign-in.
type TwitchCheckArgs struct {
	UserID uuid.UUID `json:"user_id"`
}

func (TwitchCheckArgs) Kind() string { return "accounts_twitch_check" }

func (TwitchCheckArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3, UniqueOpts: river.UniqueOpts{ByArgs: true, ByPeriod: checkEvery}}
}

type twitchCheckWorker struct {
	river.WorkerDefaults[TwitchCheckArgs]
	m *Module
}

func (w *twitchCheckWorker) Timeout(*river.Job[TwitchCheckArgs]) time.Duration {
	return 5 * time.Minute
}

func (w *twitchCheckWorker) Work(ctx context.Context, job *river.Job[TwitchCheckArgs]) error {
	return w.m.checkAllTwitch(ctx, job.Args.UserID)
}

// Routes ----------------------------------------------------------------------

type twitchSubscriptionJSON struct {
	Artist artistCardJSON `json:"artist"`
	Tier   int            `json:"tier"`
}

type artistCardJSON struct {
	ID       uuid.UUID `json:"id"`
	Slug     string    `json:"slug"`
	Name     string    `json:"name"`
	ImageURL *string   `json:"imageUrl"`
}

type twitchSubscriptionsJSON struct {
	Items     []twitchSubscriptionJSON `json:"items"`
	CheckedAt *time.Time               `json:"checkedAt"`
}

func (m *Module) twitchSubscriptions(ctx context.Context, userID uuid.UUID) (twitchSubscriptionsJSON, error) {
	out := twitchSubscriptionsJSON{Items: []twitchSubscriptionJSON{}}
	checked, err := m.q.GetTwitchCheckedAt(ctx, userID)
	if err != nil {
		return out, err
	}
	out.CheckedAt = utcPtr(checked)
	rows, err := m.q.ListTwitchSubscribedArtists(ctx, userID)
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		card := artistCardJSON{ID: r.ID, Slug: r.Slug, Name: r.Name}
		if r.ImageKey != nil && *r.ImageKey != "" {
			u := m.artURL(*r.ImageKey)
			card.ImageURL = &u
		}
		out.Items = append(out.Items, twitchSubscriptionJSON{Artist: card, Tier: int(r.Tier)})
	}
	return out, nil
}

// GET /api/artist/twitch/channel
//
// The address of the artist's own Twitch channel, for their profile links.
// The login is asked of Twitch each time: it can change, so it is not kept.
func (m *Module) getTwitchChannel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	c, err := m.clientFor(ctx, "twitch", web.IdentityFrom(ctx).UserID, "")
	if errors.Is(err, errNoTokens) {
		return conflict("Link your Twitch account on the Account page first.")
	}
	var body struct {
		Data []struct {
			Login       string `json:"login"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	status := 0
	if err == nil {
		status, err = c.get(ctx, "/users", nil, &body)
	}
	if errors.Is(err, errNoTokens) {
		return conflict("Link your Twitch account on the Account page first.")
	}
	if err != nil || status != http.StatusOK || len(body.Data) == 0 || !twitchLoginRE.MatchString(body.Data[0].Login) {
		m.log.WarnContext(ctx, "accounts: twitch channel", "status", status, "err", err)
		return web.Err(http.StatusBadGateway, "upstream_error", "Twitch could not be reached. Try again in a minute.")
	}
	d := body.Data[0]
	web.WriteJSON(w, http.StatusOK, map[string]string{
		"login": d.Login, "displayName": d.DisplayName, "url": "https://www.twitch.tv/" + d.Login,
	})
	return nil
}

// Twitch logins are up to 25 letters, digits and underscores.
var twitchLoginRE = regexp.MustCompile(`^[a-zA-Z0-9_]{1,25}$`)

// GET /api/me/twitch/subscriptions
func (m *Module) getTwitchSubscriptions(w http.ResponseWriter, r *http.Request) error {
	out, err := m.twitchSubscriptions(r.Context(), web.IdentityFrom(r.Context()).UserID)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// POST /api/me/twitch/subscriptions/refresh
func (m *Module) refreshTwitchSubscriptions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	userID := web.IdentityFrom(ctx).UserID
	row, err := m.q.GetProviderTokens(ctx, store.GetProviderTokensParams{UserID: userID, Provider: "twitch"})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !hasScope(row.Scopes, scopeSubscriptions)) {
		return conflict("Link your Twitch account again to let the site check your subscriptions.")
	}
	if err != nil {
		return err
	}
	now := m.now()
	n, err := m.q.ClaimTwitchCheck(ctx, store.ClaimTwitchCheckParams{ID: userID, Now: now, NotBefore: now.Add(-checkEvery)})
	if err != nil {
		return err
	}
	if n == 1 {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := m.checkAllTwitch(cctx, userID)
		cancel()
		if err != nil {
			m.log.WarnContext(ctx, "accounts: twitch check", "err", err)
			return web.Err(http.StatusBadGateway, "upstream_error", "Twitch could not be reached. Try again in a minute.")
		}
	}
	out, err := m.twitchSubscriptions(ctx, userID)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}
