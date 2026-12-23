-- Moderation owns takedowns. It also sets tracks.status to taken_down (and
-- back) and keeps the repeat-infringer counter on artists.

-- name: TrackExists :one
SELECT EXISTS (SELECT 1 FROM tracks WHERE id = sqlc.arg(id));

-- name: InsertTakedown :one
INSERT INTO takedowns (track_id, claimant_name, claimant_email, notice_text)
VALUES (sqlc.arg(track_id), sqlc.arg(claimant_name), sqlc.arg(claimant_email), sqlc.arg(notice_text))
RETURNING id;

-- name: ListTakedowns :many
SELECT td.id, td.claimant_name, td.notice_text, td.received_at, td.status, td.action_note,
       td.counter_notice,
       t.id AS track_id, t.artist_id, t.release_id, t.title, t.position, t.duration_ms, t.credits,
       t.status AS track_status, t.preview_key,
       a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key,
       r.artwork_key, r.artwork_color, t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color
FROM takedowns td
JOIN tracks t ON t.id = td.track_id
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE (sqlc.narg(takedown_id)::uuid IS NULL OR td.id = sqlc.narg(takedown_id)::uuid)
  AND (sqlc.narg(artist_id)::uuid IS NULL OR t.artist_id = sqlc.narg(artist_id)::uuid)
  -- An artist no longer sees notices against a track they withdrew, unless a
  -- removal (and its strike) stands and can still be answered.
  AND (NOT sqlc.arg(hide_withdrawn)::bool OR t.deleted_at IS NULL
       OR td.status IN ('removed', 'counter_noticed'))
  AND (sqlc.arg(status)::text = '' OR td.status = sqlc.arg(status)::text)
  AND (NOT sqlc.arg(has_cursor)::bool
       OR (td.received_at, td.id) < (sqlc.arg(before_time)::timestamptz, sqlc.arg(before_id)::uuid))
ORDER BY td.received_at DESC, td.id DESC
LIMIT sqlc.arg(max_rows);

-- name: LockTakedown :one
SELECT id, status, track_id FROM takedowns WHERE id = sqlc.arg(id) FOR UPDATE;

-- name: LockTrack :one
SELECT id, artist_id, status, hls_prefix FROM tracks WHERE id = sqlc.arg(id) FOR UPDATE;

-- name: LockArtist :one
SELECT strikes, suspended_at FROM artists WHERE id = sqlc.arg(id) FOR UPDATE;

-- name: SetTrackStatus :exec
UPDATE tracks SET status = sqlc.arg(status) WHERE id = sqlc.arg(id);

-- name: AddStrike :one
UPDATE artists SET
    strikes = strikes + 1,
    suspended_at = CASE WHEN strikes + 1 >= sqlc.arg(threshold)::int AND suspended_at IS NULL
                        THEN now() ELSE suspended_at END
WHERE id = sqlc.arg(id)
RETURNING strikes, suspended_at;

-- name: CountOtherStandingTakedowns :one
SELECT count(*) FROM takedowns
WHERE track_id = sqlc.arg(track_id) AND id <> sqlc.arg(id) AND status IN ('removed', 'counter_noticed');

-- name: SetTakedownAction :exec
UPDATE takedowns SET status = sqlc.arg(status), action_note = sqlc.arg(action_note),
    action_at = now(), action_by = sqlc.arg(action_by)
WHERE id = sqlc.arg(id);

-- name: SetCounterNotice :exec
UPDATE takedowns SET status = 'counter_noticed', counter_notice = sqlc.arg(counter_notice),
    counter_notice_at = now()
WHERE id = sqlc.arg(id);

-- New artists ------------------------------------------------------------------

-- Artists with music out that no admin has looked at, oldest first, with
-- their first few tracks.
-- name: ListNewArtists :many
SELECT a.id, a.slug, a.name, a.created_at,
       COALESCE((SELECT min(t.published_at) FROM tracks t WHERE t.artist_id = a.id AND t.status = 'live' AND radio_release_out(t.release_id) AND t.deleted_at IS NULL), a.created_at)::timestamptz AS first_live_at,
       (SELECT count(*) FROM tracks t WHERE t.artist_id = a.id AND t.status = 'live' AND radio_release_out(t.release_id) AND t.deleted_at IS NULL)::bigint AS live_tracks
FROM artists a
WHERE a.suspended_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM artist_reviews r WHERE r.artist_id = a.id)
  AND EXISTS (SELECT 1 FROM tracks t WHERE t.artist_id = a.id AND t.status = 'live' AND radio_release_out(t.release_id) AND t.deleted_at IS NULL)
ORDER BY first_live_at, a.id
LIMIT 100;

-- name: ListNewArtistTracks :many
SELECT t.id, t.artist_id, t.title, t.duration_ms, t.preview_key, t.published_at
FROM tracks t
WHERE t.artist_id = ANY(sqlc.arg(artist_ids)::uuid[]) AND t.status = 'live' AND radio_release_out(t.release_id) AND t.deleted_at IS NULL
ORDER BY t.artist_id, t.published_at, t.id;

-- name: CountNewArtists :one
SELECT count(*) FROM artists a
WHERE a.suspended_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM artist_reviews r WHERE r.artist_id = a.id)
  AND EXISTS (SELECT 1 FROM tracks t WHERE t.artist_id = a.id AND t.status = 'live' AND radio_release_out(t.release_id) AND t.deleted_at IS NULL);

-- name: InsertArtistReview :execrows
INSERT INTO artist_reviews (artist_id, reviewed_by, note) VALUES ($1, $2, $3)
ON CONFLICT (artist_id) DO NOTHING;

-- Counts for the review page -----------------------------------------------------

-- name: CountOpenTakedowns :one
SELECT count(*) FROM takedowns WHERE status = 'received';
