-- Users ---------------------------------------------------------------------

-- name: CreateUser :one
-- Returns no row when the address already has an account.
INSERT INTO users (email, display_name)
VALUES ($1, $2)
ON CONFLICT (email) DO NOTHING
RETURNING id;

-- name: GetUserByEmail :one
SELECT u.id,
       EXISTS (SELECT 1 FROM sign_in_identities i WHERE i.user_id = u.id AND i.provider = 'email') AS has_email_identity,
       EXISTS (SELECT 1 FROM sign_in_identities i WHERE i.user_id = u.id) AS has_identity
FROM users u
WHERE u.email = $1 AND u.deleted_at IS NULL;

-- name: LockUser :one
SELECT email FROM users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE;

-- name: GetMe :one
SELECT u.id, u.email, u.display_name, u.is_admin,
       a.id AS artist_id,
       m.status AS membership_status,
       m.current_period_end,
       m.grace_until,
       m.cancel_at_period_end,
       EXISTS (SELECT 1 FROM sign_in_identities i
               WHERE i.user_id = u.id AND i.provider = 'twitch')::boolean AS twitch_linked,
       EXISTS (SELECT 1 FROM provider_tokens tt
               WHERE tt.user_id = u.id AND tt.provider = 'twitch'
                 AND tt.scopes @> ARRAY['user:read:subscriptions']::text[])::boolean AS twitch_can_check,
       EXISTS (SELECT 1 FROM sign_in_identities i
               WHERE i.user_id = u.id AND i.provider = 'patreon')::boolean AS patreon_linked,
       EXISTS (SELECT 1 FROM provider_tokens pt
               WHERE pt.user_id = u.id AND pt.provider = 'patreon'
                 AND pt.scopes @> ARRAY['identity.memberships']::text[])::boolean AS patreon_can_check
FROM users u
LEFT JOIN artists a ON a.user_id = u.id
LEFT JOIN memberships m ON m.user_id = u.id
WHERE u.id = $1 AND u.deleted_at IS NULL;

-- name: UpdateDisplayName :exec
UPDATE users SET display_name = $2 WHERE id = $1 AND deleted_at IS NULL;

-- name: UpdateUserEmail :exec
UPDATE users SET email = $2 WHERE id = $1 AND deleted_at IS NULL;

-- name: SoftDeleteUser :execrows
UPDATE users
SET deleted_at = now(),
    email = 'deleted-' || id::text || '@deleted.invalid',
    display_name = '',
    is_admin = false
WHERE id = $1 AND deleted_at IS NULL;

-- Sessions ------------------------------------------------------------------

-- name: CreateSession :one
INSERT INTO sessions (token_hash, user_id, user_agent, ip_hash, expires_at, device_name)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id;

-- name: GetSessionIdentity :one
SELECT s.id AS session_id, s.last_used_at, s.confirmed_at,
       u.id AS user_id, u.email, u.is_admin,
       a.id AS artist_id,
       m.status AS membership_status,
       m.grace_until
FROM sessions s
JOIN users u ON u.id = s.user_id AND u.deleted_at IS NULL
LEFT JOIN artists a ON a.user_id = u.id
LEFT JOIN memberships m ON m.user_id = u.id
WHERE s.token_hash = $1 AND s.expires_at > now();

-- name: TouchSession :execrows
UPDATE sessions
SET last_used_at = sqlc.arg('used_at'), expires_at = sqlc.arg('expires_at')
WHERE id = sqlc.arg('id') AND last_used_at < sqlc.arg('stale_before');

-- name: ConfirmSession :execrows
UPDATE sessions SET confirmed_at = now()
WHERE id = $1 AND user_id = $2 AND expires_at > now();

-- name: ListSessions :many
SELECT id, user_agent, device_name, created_at, last_used_at
FROM sessions
WHERE user_id = $1 AND expires_at > now()
ORDER BY last_used_at DESC, created_at DESC;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE id = $1;

-- name: DeleteOwnSession :execrows
DELETE FROM sessions WHERE id = $1 AND user_id = $2;

-- name: DeleteUserSessions :exec
DELETE FROM sessions WHERE user_id = $1;

-- name: DeleteOtherSessions :exec
DELETE FROM sessions
WHERE user_id = $1 AND id IS DISTINCT FROM sqlc.narg('keep')::uuid;

-- name: DeleteExpiredSessions :execrows
DELETE FROM sessions WHERE expires_at < now();

-- Emailed links -------------------------------------------------------------

-- name: CreateLink :exec
INSERT INTO sign_in_links (purpose, email, user_id, session_id, payload, token_hash, ip_hash, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: SetLinkCode :exec
UPDATE sign_in_links SET code_hash = $2, code_expires_at = $3
WHERE token_hash = $1;

-- name: LiveCodeLinks :many
-- The unused links for an address and purpose whose code may still be tried.
SELECT id, code_hash FROM sign_in_links
WHERE email = $1 AND purpose = $2 AND used_at IS NULL AND code_hash IS NOT NULL
  AND code_expires_at > sqlc.arg('now') AND expires_at > sqlc.arg('now') AND code_attempts < sqlc.arg('max_attempts')
ORDER BY created_at DESC;

-- name: CountCodeAttempt :exec
UPDATE sign_in_links SET code_attempts = code_attempts + 1
WHERE id = ANY(sqlc.arg('ids')::uuid[]);

-- name: ConsumeLinkByID :one
UPDATE sign_in_links SET used_at = now()
WHERE id = $1 AND used_at IS NULL
RETURNING id, purpose, email, user_id, session_id, payload;

-- name: ConsumeLink :one
UPDATE sign_in_links SET used_at = now()
WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now()
RETURNING id, purpose, email, user_id, session_id, payload;

-- name: CountLinksByEmail :one
SELECT count(*) FROM sign_in_links WHERE email = $1 AND created_at > $2;

-- name: CountLinksByIP :one
SELECT count(*) FROM sign_in_links WHERE ip_hash = $1 AND created_at > $2;

-- name: CountUsedChangeLinks :one
SELECT count(*) FROM sign_in_links
WHERE user_id = $1
  AND purpose IN ('email_change_old', 'email_change_new')
  AND payload->>'changeId' = sqlc.arg('change_id')::text
  AND used_at IS NOT NULL;

-- name: DeleteUnusedUserLinks :exec
DELETE FROM sign_in_links WHERE user_id = $1 AND used_at IS NULL;

-- name: DeleteUserLinks :exec
DELETE FROM sign_in_links WHERE user_id = $1 OR email = $2;

-- name: DeleteOldLinks :execrows
DELETE FROM sign_in_links WHERE expires_at < now() - interval '1 day';

-- App sign-in codes ---------------------------------------------------------

-- name: CreateAppCode :exec
INSERT INTO app_auth_codes (code_hash, user_id, code_challenge, expires_at)
VALUES ($1, $2, $3, $4);

-- name: ConsumeAppCode :one
-- Single use: the row goes whether or not the exchange then succeeds.
DELETE FROM app_auth_codes WHERE code_hash = $1
RETURNING user_id, code_challenge, expires_at;

-- name: DeleteExpiredAppCodes :execrows
DELETE FROM app_auth_codes WHERE expires_at < now();

-- Sign-in identities --------------------------------------------------------

-- name: EnsureIdentity :exec
INSERT INTO sign_in_identities (user_id, provider, provider_user_id)
VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING;

-- name: InsertIdentity :exec
INSERT INTO sign_in_identities (user_id, provider, provider_user_id)
VALUES ($1, $2, $3);

-- name: GetIdentityUser :one
SELECT i.user_id
FROM sign_in_identities i
JOIN users u ON u.id = i.user_id AND u.deleted_at IS NULL
WHERE i.provider = $1 AND i.provider_user_id = $2;

-- name: ListIdentities :many
SELECT provider, linked_at FROM sign_in_identities
WHERE user_id = $1
ORDER BY linked_at, provider;

-- name: DeleteIdentity :execrows
DELETE FROM sign_in_identities WHERE user_id = $1 AND provider = $2;

-- name: UpdateEmailIdentity :exec
UPDATE sign_in_identities SET provider_user_id = $2
WHERE user_id = $1 AND provider = 'email';

-- name: DeleteUserIdentities :exec
DELETE FROM sign_in_identities WHERE user_id = $1;

-- Artist profile ------------------------------------------------------------

-- name: CreateArtist :one
INSERT INTO artists (user_id, slug, name, terms_version, terms_accepted_at)
VALUES ($1, $2, $3, $4, now())
RETURNING *;

-- name: GetArtist :one
SELECT * FROM artists WHERE id = $1;

-- name: UpdateArtist :one
UPDATE artists
SET name  = COALESCE(sqlc.narg('name'), name),
    bio   = COALESCE(sqlc.narg('bio'), bio),
    links = COALESCE(sqlc.narg('links')::jsonb, links)
WHERE id = sqlc.arg('id')
RETURNING *;

-- Audit log -----------------------------------------------------------------

-- name: ListAuditEntries :many
SELECT id, actor_user_id, actor, action, subject_type, subject_id, details, created_at
FROM audit_entries
WHERE (sqlc.arg('before_id')::bigint = 0 OR id < sqlc.arg('before_id')::bigint)
ORDER BY id DESC
LIMIT sqlc.arg('max_rows');

-- Twitch subscriber access ---------------------------------------------------

-- name: GetTwitchIdentity :one
SELECT provider_user_id FROM sign_in_identities WHERE user_id = $1 AND provider = 'twitch';

-- name: GetProviderIdentity :one
SELECT provider_user_id FROM sign_in_identities WHERE user_id = $1 AND provider = $2;

-- name: SetArtistTwitchAccess :one
UPDATE artists
SET twitch_broadcaster_id = sqlc.narg('broadcaster_id'),
    twitch_default_tier   = sqlc.narg('tier')
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ClearArtistTwitchAccess :exec
UPDATE artists SET twitch_broadcaster_id = NULL, twitch_default_tier = NULL
WHERE user_id = $1 AND twitch_broadcaster_id IS NOT NULL;

-- name: UpsertProviderTokens :exec
INSERT INTO provider_tokens (user_id, provider, access_token, refresh_token, scopes, expires_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
ON CONFLICT (user_id, provider) DO UPDATE
SET access_token = EXCLUDED.access_token, refresh_token = EXCLUDED.refresh_token,
    scopes = EXCLUDED.scopes, expires_at = EXCLUDED.expires_at, updated_at = now();

-- name: GetProviderTokens :one
SELECT * FROM provider_tokens WHERE user_id = $1 AND provider = $2;

-- name: LockProviderTokens :one
SELECT * FROM provider_tokens WHERE user_id = $1 AND provider = $2 FOR UPDATE;

-- name: UpsertAppleTokens :exec
INSERT INTO provider_tokens (user_id, provider, access_token, refresh_token, scopes, expires_at, client_id, updated_at)
VALUES ($1, 'apple', $2, $3, '{}', $4, $5, now())
ON CONFLICT (user_id, provider) DO UPDATE
SET access_token = EXCLUDED.access_token, refresh_token = EXCLUDED.refresh_token,
    expires_at = EXCLUDED.expires_at, client_id = EXCLUDED.client_id, updated_at = now();

-- name: DeleteProviderTokens :exec
DELETE FROM provider_tokens WHERE user_id = $1 AND provider = $2;

-- name: DeleteTwitchSubscriptions :exec
DELETE FROM twitch_subscriptions WHERE user_id = $1;

-- name: GetTwitchSubscription :one
SELECT broadcaster_id, tier, checked_at FROM twitch_subscriptions
WHERE user_id = $1 AND artist_id = $2;

-- name: UpsertTwitchSubscription :exec
INSERT INTO twitch_subscriptions (user_id, artist_id, broadcaster_id, tier, checked_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id, artist_id) DO UPDATE
SET broadcaster_id = EXCLUDED.broadcaster_id, tier = EXCLUDED.tier, checked_at = EXCLUDED.checked_at;

-- Artists whose current channel the listener was last found subscribed to.
-- name: ListTwitchSubscribedArtists :many
SELECT a.id, a.slug, a.name, a.image_key, s.tier
FROM twitch_subscriptions s
JOIN artists a ON a.id = s.artist_id
WHERE s.user_id = $1 AND s.tier > 0
  AND a.twitch_broadcaster_id = s.broadcaster_id AND a.suspended_at IS NULL
ORDER BY lower(a.name), a.id;

-- Artists with subscriber access whose channel is one of ids.
-- name: ListTwitchArtistsByChannel :many
SELECT id, twitch_broadcaster_id::text AS broadcaster_id FROM artists
WHERE twitch_broadcaster_id = ANY(sqlc.arg('ids')::text[]) AND suspended_at IS NULL;

-- Artists with subscriber access the listener was last found subscribed to.
-- name: ListTwitchArtistsToRecheck :many
SELECT a.id, a.twitch_broadcaster_id::text AS broadcaster_id
FROM twitch_subscriptions s
JOIN artists a ON a.id = s.artist_id
WHERE s.user_id = $1 AND s.tier > 0
  AND a.twitch_broadcaster_id IS NOT NULL AND a.suspended_at IS NULL;

-- name: GetTwitchCheckedAt :one
SELECT twitch_checked_at FROM users WHERE id = $1;

-- name: SetTwitchCheckedAt :exec
UPDATE users SET twitch_checked_at = sqlc.arg('checked_at')::timestamptz WHERE id = sqlc.arg('id');

-- Claims a whole check for the listener unless one started after not_before.
-- name: ClaimTwitchCheck :execrows
UPDATE users SET twitch_checked_at = sqlc.arg('now')::timestamptz
WHERE id = sqlc.arg('id')
  AND (twitch_checked_at IS NULL OR twitch_checked_at < sqlc.arg('not_before')::timestamptz);

-- Patreon supporter access ---------------------------------------------------

-- name: SetArtistPatreonAccess :one
UPDATE artists
SET patreon_campaign_id = sqlc.narg('campaign_id'),
    patreon_min_cents   = sqlc.narg('min_cents')
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ClearArtistPatreonAccess :exec
UPDATE artists SET patreon_campaign_id = NULL, patreon_min_cents = NULL
WHERE user_id = $1 AND patreon_campaign_id IS NOT NULL;

-- name: DeletePatreonMemberships :exec
DELETE FROM patreon_memberships WHERE user_id = $1;

-- name: GetPatreonMembership :one
SELECT campaign_id, amount_cents, checked_at FROM patreon_memberships
WHERE user_id = $1 AND artist_id = $2;

-- name: UpsertPatreonMembership :exec
INSERT INTO patreon_memberships (user_id, artist_id, campaign_id, amount_cents, checked_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id, artist_id) DO UPDATE
SET campaign_id = EXCLUDED.campaign_id, amount_cents = EXCLUDED.amount_cents, checked_at = EXCLUDED.checked_at;

-- Artists with patron access whose Patreon page is one of ids.
-- name: ListPatreonArtistsByCampaign :many
SELECT id, patreon_campaign_id::text AS campaign_id FROM artists
WHERE patreon_campaign_id = ANY(sqlc.arg('ids')::text[]) AND suspended_at IS NULL;

-- After a whole check: the listener supports none of the other artists.
-- name: ZeroOtherPatreonMemberships :exec
UPDATE patreon_memberships
SET amount_cents = 0, checked_at = sqlc.arg('checked_at')::timestamptz
WHERE user_id = sqlc.arg('user_id') AND NOT (artist_id = ANY(sqlc.arg('keep')::uuid[]));

-- name: ListPatreonSupportedArtists :many
SELECT a.id, a.slug, a.name, a.image_key, s.amount_cents
FROM patreon_memberships s
JOIN artists a ON a.id = s.artist_id
WHERE s.user_id = $1 AND s.amount_cents > 0
  AND a.patreon_campaign_id = s.campaign_id AND a.suspended_at IS NULL
ORDER BY lower(a.name), a.id;

-- name: GetPatreonCheckedAt :one
SELECT patreon_checked_at FROM users WHERE id = $1;

-- name: SetPatreonCheckedAt :exec
UPDATE users SET patreon_checked_at = sqlc.arg('checked_at')::timestamptz WHERE id = sqlc.arg('id');

-- name: ClaimPatreonCheck :execrows
UPDATE users SET patreon_checked_at = sqlc.arg('now')::timestamptz
WHERE id = sqlc.arg('id')
  AND (patreon_checked_at IS NULL OR patreon_checked_at < sqlc.arg('not_before')::timestamptz);
