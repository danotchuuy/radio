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
       m.cancel_at_period_end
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
INSERT INTO sessions (token_hash, user_id, user_agent, ip_hash, expires_at)
VALUES ($1, $2, $3, $4, $5)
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
SELECT id, user_agent, created_at, last_used_at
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
