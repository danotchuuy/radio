-- Stations owns track_ratings. It reads the catalogue (tracks, releases,
-- artists) and the play log without writing them.

-- Seeds -------------------------------------------------------------------------

-- name: SeedTrack :one
SELECT t.id, t.title, t.artist_id, COALESCE(r.genres, '{}')::text[] AS genres
FROM tracks t
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE t.id = $1 AND t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL
  AND radio_release_out(t.release_id);

-- name: SeedRelease :one
SELECT r.id, r.title, r.artist_id, r.genres
FROM releases r
JOIN artists a ON a.id = r.artist_id
WHERE r.id = $1 AND r.deleted_at IS NULL AND a.suspended_at IS NULL
  AND (r.publish_at IS NULL OR r.publish_at <= now());

-- An artist's genres, most used first, from their public releases.
-- name: SeedArtist :one
SELECT a.id, a.name,
       COALESCE((SELECT array_agg(g ORDER BY n DESC, g)
                 FROM (SELECT g, count(*) AS n
                       FROM releases r, unnest(r.genres) AS g
                       WHERE r.artist_id = a.id AND r.deleted_at IS NULL
                         AND (r.publish_at IS NULL OR r.publish_at <= now())
                       GROUP BY g) x), '{}')::text[] AS genres
FROM artists a
WHERE a.slug = $1 AND a.suspended_at IS NULL;

-- Candidates --------------------------------------------------------------------

-- Public tracks with how many genres they share with the seed, whether the
-- listener gave them a thumbs up, and a random tie-breaker; the listener's
-- thumbs-down tracks, what they played in the last hours and what the
-- station has already queued are left out.
-- name: Candidates :many
SELECT t.id, t.release_id, t.title, t.position, t.duration_ms, t.credits, t.status, t.preview_key,
       t.artist_id, a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key,
       r.artwork_key, r.artwork_color, t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color, (t.lyrics IS NOT NULL)::boolean AS has_lyrics,
       COALESCE(r.genres, '{}')::text[] AS genres,
       cardinality(ARRAY(SELECT unnest(COALESCE(r.genres, '{}')) INTERSECT SELECT unnest(sqlc.arg(seed_genres)::text[])))::int AS shared,
       EXISTS (SELECT 1 FROM track_ratings tr WHERE tr.user_id = sqlc.narg(user_id)::uuid AND tr.track_id = t.id AND tr.rating = 1)::boolean AS liked,
       random()::float8 AS luck
FROM tracks t
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL AND radio_release_out(t.release_id)
  AND NOT (t.id = ANY(sqlc.arg(exclude)::uuid[]))
  -- The seed track of a track station's first batch is always a candidate.
  AND (t.id = sqlc.narg(seed_track)::uuid OR (
      NOT EXISTS (SELECT 1 FROM track_ratings tr WHERE tr.user_id = sqlc.narg(user_id)::uuid AND tr.track_id = t.id AND tr.rating = -1)
      AND NOT EXISTS (SELECT 1 FROM play_sessions p WHERE p.user_id = sqlc.narg(user_id)::uuid AND p.track_id = t.id
                      AND p.started_at > sqlc.arg(recent_since)::timestamptz)))
ORDER BY (cardinality(ARRAY(SELECT unnest(COALESCE(r.genres, '{}')) INTERSECT SELECT unnest(sqlc.arg(seed_genres)::text[]))) * 10
          + CASE WHEN EXISTS (SELECT 1 FROM track_ratings tr WHERE tr.user_id = sqlc.narg(user_id)::uuid AND tr.track_id = t.id AND tr.rating = 1) THEN 5 ELSE 0 END
          + random() * 6) DESC
LIMIT 300;

-- Ratings -----------------------------------------------------------------------

-- name: TrackPublic :one
SELECT EXISTS (
    SELECT 1 FROM tracks t JOIN artists a ON a.id = t.artist_id
    WHERE t.id = $1 AND t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL AND radio_release_out(t.release_id)
)::boolean;

-- name: SetRating :exec
INSERT INTO track_ratings (user_id, track_id, rating) VALUES ($1, $2, $3)
ON CONFLICT (user_id, track_id) DO UPDATE SET rating = EXCLUDED.rating, updated_at = now();

-- name: ClearRating :exec
DELETE FROM track_ratings WHERE user_id = $1 AND track_id = $2;

-- name: Ratings :many
SELECT track_id, rating FROM track_ratings
WHERE user_id = sqlc.arg(user_id) AND track_id = ANY(sqlc.arg(track_ids)::uuid[]);

-- name: ForgetUserRatings :exec
DELETE FROM track_ratings WHERE user_id = $1;

-- Data for listener-behaviour matching ------------------------------------------

-- How much listening data there is, over the last days.
-- name: BehaviourData :one
SELECT
  (SELECT count(DISTINCT user_id) FROM play_sessions WHERE started_at > sqlc.arg(since)::timestamptz AND credited_seconds > 0)::bigint AS members,
  (SELECT count(*) FROM play_sessions WHERE started_at > sqlc.arg(since)::timestamptz AND credited_seconds > 0)::bigint AS plays,
  (SELECT count(*) FROM play_sessions WHERE started_at > sqlc.arg(since)::timestamptz AND seconds_listened < 30 AND ended_at IS NOT NULL)::bigint AS skips,
  (SELECT count(*) FROM track_ratings WHERE updated_at > sqlc.arg(since)::timestamptz)::bigint AS ratings,
  (SELECT count(*) FROM (SELECT track_id FROM play_sessions
                         WHERE started_at > sqlc.arg(since)::timestamptz AND credited_seconds > 0
                         GROUP BY track_id HAVING count(DISTINCT user_id) >= sqlc.arg(min_listeners)::int) x)::bigint AS tracks_with_listeners;
