package accounts

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/app"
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

	// A stored answer about one channel is used for this long before Twitch
	// is asked again at play time; "not subscribed" for less, so someone who
	// has just subscribed is not kept waiting.
	twitchFresh     = time.Hour
	twitchFreshNone = 5 * time.Minute
	// When Twitch cannot be reached, an older answer is still trusted for this long.
	twitchStale = 24 * time.Hour
	// A listener can ask for a whole check again this often.
	twitchCheckEvery = time.Minute
	// Pages of 100 followed channels read in one whole check.
	maxFollowPages = 20
)

var errNoTwitchTokens = errors.New("accounts: no usable twitch tokens")

// twitchTokenSet is what Twitch's token endpoint returns.
type twitchTokenSet struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	ExpiresIn    int      `json:"expires_in"`
	Scope        []string `json:"scope"`
}

// deriveTokenKey makes the key that seals stored Twitch tokens from the
// deployment's existing secrets, like deriveStateKey. With none configured
// the key lasts for this process only: stored tokens then stop working at
// restart and the listener has to link Twitch again.
func deriveTokenKey(d *app.Deps) []byte {
	if d.Cfg.TokenSigningKey == "" && d.Cfg.IPHashSalt == "" {
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			panic(err)
		}
		return k
	}
	sum := sha256.Sum256([]byte("radio twitch tokens v1\x00" + d.Cfg.TokenSigningKey + "\x00" + d.Cfg.IPHashSalt))
	return sum[:]
}

// sealToken encrypts a token for one user and field, so a sealed value
// copied to another row or column does not open.
func (m *Module) sealToken(userID uuid.UUID, field, plain string) ([]byte, error) {
	block, err := aes.NewCipher(m.tokenKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(plain), tokenAAD(userID, field)), nil
}

func (m *Module) openToken(userID uuid.UUID, field string, sealed []byte) (string, error) {
	block, err := aes.NewCipher(m.tokenKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(sealed) < gcm.NonceSize() {
		return "", errNoTwitchTokens
	}
	plain, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], tokenAAD(userID, field))
	if err != nil {
		return "", errNoTwitchTokens
	}
	return string(plain), nil
}

func tokenAAD(userID uuid.UUID, field string) []byte {
	return append(userID[:], []byte("\x00"+field)...)
}

// saveTwitchTokens stores a listener's tokens after a link or sign-in and
// queues a whole check of their subscriptions.
func (m *Module) saveTwitchTokens(ctx context.Context, userID uuid.UUID, tok twitchTokenSet) error {
	if tok.AccessToken == "" || tok.RefreshToken == "" {
		return nil
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if err := m.writeTwitchTokens(ctx, m.q.WithTx(tx), userID, tok); err != nil {
		return err
	}
	if m.d.River != nil && hasScope(tok.Scope, scopeSubscriptions) {
		if _, err := m.d.River.InsertTx(ctx, tx, TwitchCheckArgs{UserID: userID}, nil); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (m *Module) writeTwitchTokens(ctx context.Context, q *store.Queries, userID uuid.UUID, tok twitchTokenSet) error {
	access, err := m.sealToken(userID, "access", tok.AccessToken)
	if err != nil {
		return err
	}
	refresh, err := m.sealToken(userID, "refresh", tok.RefreshToken)
	if err != nil {
		return err
	}
	scopes := tok.Scope
	if scopes == nil {
		scopes = []string{}
	}
	return q.UpsertTwitchTokens(ctx, store.UpsertTwitchTokensParams{
		UserID: userID, AccessToken: access, RefreshToken: refresh, Scopes: scopes,
		ExpiresAt: m.now().Add(time.Duration(tok.ExpiresIn) * time.Second),
	})
}

// forgetTwitch removes everything the site keeps from a listener's Twitch
// account, and turns off subscriber access for their artist profile.
func forgetTwitch(ctx context.Context, q *store.Queries, userID uuid.UUID) error {
	if err := q.DeleteTwitchTokens(ctx, userID); err != nil {
		return err
	}
	if err := q.DeleteTwitchSubscriptions(ctx, userID); err != nil {
		return err
	}
	return q.ClearArtistTwitchAccess(ctx, userID)
}

func hasScope(scopes []string, want string) bool {
	for _, s := range scopes {
		if s == want {
			return true
		}
	}
	return false
}

// twitchClient makes Helix calls with one listener's tokens, refreshing them
// when Twitch says they have expired.
type twitchClient struct {
	m        *Module
	userID   uuid.UUID
	twitchID string // the listener's Twitch user id
	access   string
	scopes   []string
}

func (m *Module) twitchClientFor(ctx context.Context, userID uuid.UUID) (*twitchClient, error) {
	if !m.d.Cfg.TwitchEnabled() {
		return nil, errNoTwitchTokens
	}
	twitchID, err := m.q.GetTwitchIdentity(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoTwitchTokens
	}
	if err != nil {
		return nil, err
	}
	row, err := m.q.GetTwitchTokens(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoTwitchTokens
	}
	if err != nil {
		return nil, err
	}
	c := &twitchClient{m: m, userID: userID, twitchID: twitchID, scopes: row.Scopes}
	if !hasScope(row.Scopes, scopeSubscriptions) {
		return nil, errNoTwitchTokens
	}
	if c.access, err = m.openToken(userID, "access", row.AccessToken); err != nil {
		if errors.Is(err, errNoTwitchTokens) {
			// Sealed with a key this deployment no longer has: forget them,
			// so the listener is asked to link Twitch again.
			if derr := m.q.DeleteTwitchTokens(ctx, userID); derr != nil {
				return nil, derr
			}
		}
		return nil, err
	}
	if !m.now().Before(row.ExpiresAt.Add(-time.Minute)) {
		if err := c.refresh(ctx, row.AccessToken); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// refresh replaces the access token. The row lock makes two requests that
// both found it expired refresh it once: the second sees the first's token.
func (c *twitchClient) refresh(ctx context.Context, staleSealed []byte) error {
	m := c.m
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	row, err := q.LockTwitchTokens(ctx, c.userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNoTwitchTokens
	}
	if err != nil {
		return err
	}
	if staleSealed != nil && string(row.AccessToken) != string(staleSealed) {
		// Someone else refreshed it meanwhile.
		c.access, err = m.openToken(c.userID, "access", row.AccessToken)
		return err
	}
	refresh, err := m.openToken(c.userID, "refresh", row.RefreshToken)
	if err != nil {
		return err
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
		"client_id":     {m.d.Cfg.TwitchClientID},
		"client_secret": {m.d.Cfg.TwitchClientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.twitch.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
		// The listener revoked the site's access at Twitch, or the refresh
		// token is no longer valid: forget it until they link Twitch again.
		if err := q.DeleteTwitchTokens(ctx, c.userID); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return errNoTwitchTokens
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("twitch token refresh: status %d", resp.StatusCode)
	}
	var tok twitchTokenSet
	if err := json.Unmarshal(body, &tok); err != nil {
		return err
	}
	if tok.AccessToken == "" {
		return errors.New("twitch token refresh: no access token")
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = refresh
	}
	if tok.Scope == nil {
		tok.Scope = row.Scopes
	}
	if err := m.writeTwitchTokens(ctx, q, c.userID, tok); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	c.access, c.scopes = tok.AccessToken, tok.Scope
	return nil
}

// get calls a Helix endpoint and returns the status. A 401 refreshes the
// token and tries once more.
func (c *twitchClient) get(ctx context.Context, path string, query url.Values, out any) (int, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.m.twitch.APIURL+path+"?"+query.Encode(), nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+c.access)
		req.Header.Set("Client-Id", c.m.d.Cfg.TwitchClientID)
		req.Header.Set("Accept", "application/json")
		resp, err := c.m.httpClient.Do(req)
		if err != nil {
			return 0, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil {
			return 0, err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			if err := c.refresh(ctx, nil); err != nil {
				return 0, err
			}
			continue
		}
		if resp.StatusCode == http.StatusOK && out != nil {
			if err := json.Unmarshal(body, out); err != nil {
				return 0, err
			}
		}
		return resp.StatusCode, nil
	}
}

// subscriptionTier asks Twitch whether the listener subscribes to a channel:
// 0 for no, else the tier (Prime counts as Tier 1, as Twitch reports it).
func (c *twitchClient) subscriptionTier(ctx context.Context, broadcasterID string) (int, error) {
	var out struct {
		Data []struct {
			Tier string `json:"tier"`
		} `json:"data"`
	}
	status, err := c.get(ctx, "/subscriptions/user", url.Values{"broadcaster_id": {broadcasterID}, "user_id": {c.twitchID}}, &out)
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
		return 0, errNoTwitchTokens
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
		q := url.Values{"user_id": {c.twitchID}, "first": {"100"}}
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
	fresh := twitchFresh
	if have && row.Tier == 0 {
		fresh = twitchFreshNone
	}
	if have && now.Sub(row.CheckedAt) < fresh {
		return int(row.Tier), nil
	}
	c, err := m.twitchClientFor(ctx, userID)
	if errors.Is(err, errNoTwitchTokens) {
		return 0, nil
	}
	var tier int
	if err == nil {
		tier, err = c.subscriptionTier(ctx, broadcasterID)
		if errors.Is(err, errNoTwitchTokens) {
			return 0, nil
		}
	}
	if err != nil {
		if have && now.Sub(row.CheckedAt) < twitchStale {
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
	if errors.Is(err, errNoTwitchTokens) {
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
		if errors.Is(err, errNoTwitchTokens) {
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
	return river.InsertOpts{MaxAttempts: 3, UniqueOpts: river.UniqueOpts{ByArgs: true, ByPeriod: twitchCheckEvery}}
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
	row, err := m.q.GetTwitchTokens(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !hasScope(row.Scopes, scopeSubscriptions)) {
		return conflict("Link your Twitch account again to let the site check your subscriptions.")
	}
	if err != nil {
		return err
	}
	now := m.now()
	n, err := m.q.ClaimTwitchCheck(ctx, store.ClaimTwitchCheckParams{ID: userID, Now: now, NotBefore: now.Add(-twitchCheckEvery)})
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
