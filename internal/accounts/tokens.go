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

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/app"
)

// Stored provider tokens. Twitch and Patreon tokens are kept, sealed, so the
// site can ask those providers about a listener's subscriptions and
// memberships after they have linked the account.

// errNoTokens: the listener has no usable tokens for the provider (never
// linked, permission not granted, revoked, or sealed with an old key).
var errNoTokens = errors.New("accounts: no usable provider tokens")

// tokenSet is what a provider's token endpoint returns.
type tokenSet struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
	Scope        []string
	ClientID     string // Apple: the client the tokens were issued to
}

// parseScope reads a token response's scope: a list (Twitch) or one
// space-separated string (Patreon, Discord).
func parseScope(raw json.RawMessage) []string {
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.Fields(s)
	}
	return nil
}

// deriveTokenKey makes the key that seals stored tokens from the
// deployment's existing secrets, like deriveStateKey. With none configured
// the key lasts for this process only: stored tokens then stop working at
// restart and the listener has to link the account again.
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

// sealField names what a sealed value is, so one copied to another row,
// column or provider does not open. Twitch's keep the names they were first
// sealed under.
func sealField(provider, field string) string {
	if provider == "twitch" {
		return field
	}
	return provider + ":" + field
}

// sealToken encrypts a token for one user and field.
func (m *Module) sealToken(userID uuid.UUID, field, plain string) ([]byte, error) {
	gcm, err := m.tokenAEAD()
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
	gcm, err := m.tokenAEAD()
	if err != nil {
		return "", err
	}
	if len(sealed) < gcm.NonceSize() {
		return "", errNoTokens
	}
	plain, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], tokenAAD(userID, field))
	if err != nil {
		return "", errNoTokens
	}
	return string(plain), nil
}

func (m *Module) tokenAEAD() (cipher.AEAD, error) {
	block, err := aes.NewCipher(m.tokenKey)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func tokenAAD(userID uuid.UUID, field string) []byte {
	return append(userID[:], []byte("\x00"+field)...)
}

func (m *Module) writeTokens(ctx context.Context, q *store.Queries, provider string, userID uuid.UUID, tok tokenSet) error {
	access, err := m.sealToken(userID, sealField(provider, "access"), tok.AccessToken)
	if err != nil {
		return err
	}
	refresh, err := m.sealToken(userID, sealField(provider, "refresh"), tok.RefreshToken)
	if err != nil {
		return err
	}
	scopes := tok.Scope
	if scopes == nil {
		scopes = []string{}
	}
	return q.UpsertProviderTokens(ctx, store.UpsertProviderTokensParams{
		UserID: userID, Provider: provider, AccessToken: access, RefreshToken: refresh, Scopes: scopes,
		ExpiresAt: m.now().Add(time.Duration(tok.ExpiresIn) * time.Second),
	})
}

// saveTokens stores a listener's tokens after a link or sign-in, and queues
// the job (if any) that checks what they unlock, in the same transaction.
func (m *Module) saveTokens(ctx context.Context, provider string, userID uuid.UUID, tok tokenSet, job func(context.Context, pgx.Tx) error) error {
	if tok.AccessToken == "" || tok.RefreshToken == "" {
		return nil
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if err := m.writeTokens(ctx, m.q.WithTx(tx), provider, userID, tok); err != nil {
		return err
	}
	if job != nil && m.d.River != nil {
		if err := job(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func hasScope(scopes []string, want string) bool {
	for _, s := range scopes {
		if s == want {
			return true
		}
	}
	return false
}

// providerClient makes API calls with one person's stored tokens,
// refreshing them when they have expired.
type providerClient struct {
	m          *Module
	provider   string
	userID     uuid.UUID
	externalID string // the person's id at the provider
	access     string
	scopes     []string
	ep         providerEndpoints
	clientID   string
	secret     string
}

// clientFor loads a person's tokens for a configured provider. need is a
// scope the tokens must carry.
func (m *Module) clientFor(ctx context.Context, provider string, userID uuid.UUID, need string) (*providerClient, error) {
	prov, ok := m.provider(provider)
	if !ok {
		return nil, errNoTokens
	}
	externalID, err := m.q.GetProviderIdentity(ctx, store.GetProviderIdentityParams{UserID: userID, Provider: provider})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoTokens
	}
	if err != nil {
		return nil, err
	}
	row, err := m.q.GetProviderTokens(ctx, store.GetProviderTokensParams{UserID: userID, Provider: provider})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoTokens
	}
	if err != nil {
		return nil, err
	}
	if need != "" && !hasScope(row.Scopes, need) {
		return nil, errNoTokens
	}
	c := &providerClient{m: m, provider: provider, userID: userID, externalID: externalID, scopes: row.Scopes,
		ep: prov.ep, clientID: prov.clientID, secret: prov.clientSecret}
	if c.access, err = m.openToken(userID, sealField(provider, "access"), row.AccessToken); err != nil {
		if errors.Is(err, errNoTokens) {
			// Sealed with a key this deployment no longer has: forget them,
			// so the person is asked to link the account again.
			if derr := m.q.DeleteProviderTokens(ctx, store.DeleteProviderTokensParams{UserID: userID, Provider: provider}); derr != nil {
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
// That matters for Patreon, whose refresh tokens work once.
func (c *providerClient) refresh(ctx context.Context, staleSealed []byte) error {
	m := c.m
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	key := store.LockProviderTokensParams{UserID: c.userID, Provider: c.provider}
	row, err := q.LockProviderTokens(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNoTokens
	}
	if err != nil {
		return err
	}
	if staleSealed != nil && string(row.AccessToken) != string(staleSealed) {
		// Someone else refreshed it meanwhile.
		c.access, err = m.openToken(c.userID, sealField(c.provider, "access"), row.AccessToken)
		return err
	}
	refresh, err := m.openToken(c.userID, sealField(c.provider, "refresh"), row.RefreshToken)
	if err != nil {
		return err
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
		"client_id":     {c.clientID},
		"client_secret": {c.secret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.ep.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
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
		// The person revoked the site's access, or the refresh token is no
		// longer valid: forget it until they link the account again.
		if err := q.DeleteProviderTokens(ctx, store.DeleteProviderTokensParams(key)); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return errNoTokens
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s token refresh: status %d", c.provider, resp.StatusCode)
	}
	var raw struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		ExpiresIn    int             `json:"expires_in"`
		Scope        json.RawMessage `json:"scope"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return err
	}
	if raw.AccessToken == "" {
		return fmt.Errorf("%s token refresh: no access token", c.provider)
	}
	tok := tokenSet{AccessToken: raw.AccessToken, RefreshToken: raw.RefreshToken, ExpiresIn: raw.ExpiresIn, Scope: parseScope(raw.Scope)}
	if tok.RefreshToken == "" {
		tok.RefreshToken = refresh
	}
	if tok.Scope == nil {
		tok.Scope = row.Scopes
	}
	if err := m.writeTokens(ctx, q, c.provider, c.userID, tok); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	c.access, c.scopes = tok.AccessToken, tok.Scope
	return nil
}

// get calls an API endpoint and returns the status. A 401 refreshes the
// token and tries once more.
func (c *providerClient) get(ctx context.Context, path string, query url.Values, out any) (int, error) {
	for attempt := 0; ; attempt++ {
		u := c.ep.APIURL + path
		if len(query) > 0 {
			u += "?" + query.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+c.access)
		if c.provider == "twitch" {
			req.Header.Set("Client-Id", c.clientID)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		resp, err := c.m.httpClient.Do(req)
		if err != nil {
			return 0, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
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

// userAgent is sent to providers; Patreon drops calls without one.
const userAgent = "radio-membership-site/1"
