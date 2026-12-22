-- Access owns access_codes, access_grants and access_code_attempts. It reads
-- users (for the listener's email) and artists (for names on the listener's
-- page) without writing them.

-- name: HasAccess :one
-- Whether a listener holds a live grant for an artist's music.
SELECT EXISTS (
    SELECT 1 FROM access_grants g
    WHERE g.artist_id = sqlc.arg(artist_id) AND g.revoked_at IS NULL AND g.expires_at > now()
      AND (g.user_id = sqlc.arg(user_id)::uuid
           OR g.email = (SELECT lower(u.email::text) FROM users u WHERE u.id = sqlc.arg(user_id)::uuid))
)::boolean;

-- Artist side: codes ---------------------------------------------------------

-- name: CountLiveCodes :one
SELECT count(*) FROM access_codes
WHERE artist_id = $1 AND revoked_at IS NULL AND expires_at > now();

-- name: InsertCode :one
INSERT INTO access_codes (artist_id, code, label, max_uses, access_days, expires_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: ListCodes :many
SELECT * FROM access_codes WHERE artist_id = $1
ORDER BY created_at DESC, id DESC
LIMIT 200;

-- name: RevokeCode :one
UPDATE access_codes SET revoked_at = COALESCE(revoked_at, now())
WHERE id = $1 AND artist_id = $2
RETURNING *;

-- name: RevokeGrantsOfCode :exec
UPDATE access_grants SET revoked_at = now()
WHERE code_id = $1 AND revoked_at IS NULL;

-- Artist side: grants --------------------------------------------------------

-- name: CountLiveManualGrants :one
SELECT count(*) FROM access_grants
WHERE artist_id = $1 AND email IS NOT NULL AND revoked_at IS NULL AND expires_at > now();

-- name: ExtendManualGrant :one
-- Granting an address that already has a live grant moves its expiry.
UPDATE access_grants SET expires_at = sqlc.arg(expires_at), note = sqlc.arg(note)
WHERE artist_id = sqlc.arg(artist_id) AND email = sqlc.arg(email) AND revoked_at IS NULL AND expires_at > now()
RETURNING *;

-- name: InsertManualGrant :one
INSERT INTO access_grants (artist_id, email, note, expires_at)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListGrants :many
-- An artist's grants, newest first. A redeemed code's grant shows the code
-- and not the listener's address: the artist learns no one's email from it.
SELECT g.id, g.email, g.note, g.expires_at, g.revoked_at, g.created_at,
       c.code AS code, c.label AS code_label
FROM access_grants g
LEFT JOIN access_codes c ON c.id = g.code_id
WHERE g.artist_id = sqlc.arg(artist_id)
  AND (sqlc.arg(include_ended)::bool OR (g.revoked_at IS NULL AND g.expires_at > now()))
ORDER BY g.created_at DESC, g.id DESC
LIMIT 500;

-- name: RevokeGrant :execrows
UPDATE access_grants SET revoked_at = now()
WHERE id = $1 AND artist_id = $2 AND revoked_at IS NULL;

-- Listener side --------------------------------------------------------------

-- name: CountRecentAttempts :one
SELECT count(*) FROM access_code_attempts
WHERE user_id = $1 AND attempted_at > sqlc.arg(since)::timestamptz;

-- name: RecordAttempt :exec
INSERT INTO access_code_attempts (user_id) VALUES ($1);

-- name: ForgetOldAttempts :exec
DELETE FROM access_code_attempts WHERE attempted_at < sqlc.arg(before)::timestamptz;

-- name: LockCode :one
SELECT * FROM access_codes WHERE code = $1 FOR UPDATE;

-- name: GetCodeGrant :one
SELECT * FROM access_grants WHERE code_id = $1 AND user_id = $2;

-- name: InsertCodeGrant :one
INSERT INTO access_grants (artist_id, user_id, code_id, expires_at)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: UseCode :exec
UPDATE access_codes SET uses = uses + 1 WHERE id = $1;

-- name: ListMyAccess :many
-- The artists a listener can play through a grant, with the latest expiry.
SELECT a.id AS artist_id, a.slug, a.name, a.image_key, max(g.expires_at)::timestamptz AS expires_at
FROM access_grants g
JOIN artists a ON a.id = g.artist_id
WHERE g.revoked_at IS NULL AND g.expires_at > now() AND a.suspended_at IS NULL
  AND (g.user_id = sqlc.arg(user_id)::uuid
       OR g.email = (SELECT lower(u.email::text) FROM users u WHERE u.id = sqlc.arg(user_id)::uuid))
GROUP BY a.id
ORDER BY lower(a.name), a.id;

-- name: GetArtistCard :one
SELECT id, slug, name, image_key FROM artists WHERE id = $1;
