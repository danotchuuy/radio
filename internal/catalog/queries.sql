-- Catalog reads artists (owned by accounts) for public pages and writes
-- releases and tracks. It never writes tracks.status after creation: the media
-- package moves a track to live and moderation takes it down.

-- name: ListArtists :many
SELECT a.id, a.slug, a.name, a.image_key, lower(a.name)::text AS sort_name
FROM artists a
WHERE a.suspended_at IS NULL
  AND EXISTS (SELECT 1 FROM tracks t WHERE t.artist_id = a.id AND t.status = 'live' AND t.deleted_at IS NULL
              AND radio_release_out(t.release_id))
  AND (sqlc.arg(pattern)::text = ''
       OR a.name ILIKE sqlc.arg(pattern)::text
       OR a.slug::text ILIKE sqlc.arg(pattern)::text)
  AND (NOT sqlc.arg(has_cursor)::bool
       OR (lower(a.name), a.id) > (sqlc.arg(after_name)::text, sqlc.arg(after_id)::uuid))
ORDER BY lower(a.name), a.id
LIMIT sqlc.arg(max_rows);

-- name: GetArtistBySlug :one
SELECT id, slug, name, bio, links, image_key, image_color, suspended_at
FROM artists
WHERE slug = sqlc.arg(slug);

-- name: ListReleases :many
SELECT r.id, r.artist_id, r.title, r.kind, r.artwork_key, r.artwork_color, r.release_date, r.created_at, r.twitch_tier, r.patreon_min_cents,
       r.genres, r.publish_at, r.upc, COALESCE(r.publish_at, r.created_at)::timestamptz AS out_at, a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key
FROM releases r
JOIN artists a ON a.id = r.artist_id
WHERE r.deleted_at IS NULL
  AND (sqlc.narg(artist_id)::uuid IS NULL OR r.artist_id = sqlc.narg(artist_id)::uuid)
  AND (sqlc.narg(release_id)::uuid IS NULL OR r.id = sqlc.narg(release_id)::uuid)
  AND (NOT sqlc.arg(has_ids)::bool OR r.id = ANY(sqlc.arg(release_ids)::uuid[]))
  AND (sqlc.narg(genre)::text IS NULL OR sqlc.narg(genre)::text = ANY(r.genres))
  AND (NOT sqlc.arg(public_only)::bool
       OR (a.suspended_at IS NULL
           AND (r.publish_at IS NULL OR r.publish_at <= now())
           AND EXISTS (SELECT 1 FROM tracks t WHERE t.release_id = r.id AND t.status = 'live'
                       AND t.deleted_at IS NULL)))
  AND (NOT sqlc.arg(has_cursor)::bool
       OR (COALESCE(r.publish_at, r.created_at), r.id) < (sqlc.arg(before_time)::timestamptz, sqlc.arg(before_id)::uuid))
ORDER BY COALESCE(r.publish_at, r.created_at) DESC, r.id DESC
LIMIT sqlc.arg(max_rows);

-- name: ListTracksForReleases :many
SELECT t.id, t.release_id, t.title, t.position, t.duration_ms, t.credits, t.status, t.preview_key,
       t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color,
       (t.lyrics IS NOT NULL)::boolean AS has_lyrics, t.isrc
FROM tracks t
WHERE t.release_id = ANY(sqlc.arg(release_ids)::uuid[])
  AND t.deleted_at IS NULL
  AND (NOT sqlc.arg(live_only)::bool OR t.status = 'live')
ORDER BY t.release_id, t.position, t.created_at, t.id;

-- name: GetTrack :one
SELECT t.id, t.artist_id, t.release_id, t.title, t.position, t.duration_ms, t.credits, t.status,
       t.preview_key,
       a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key,
       a.suspended_at AS artist_suspended_at,
       r.artwork_key, r.artwork_color, t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color, (t.lyrics IS NOT NULL)::boolean AS has_lyrics,
       radio_release_out(t.release_id) AS released, t.isrc
FROM tracks t
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE t.id = sqlc.arg(id) AND t.deleted_at IS NULL;

-- name: ListTracks :many
SELECT t.id, t.artist_id, t.release_id, t.title, t.position, t.duration_ms, t.credits, t.status,
       t.preview_key, t.created_at,
       a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key,
       r.artwork_key, r.artwork_color, t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color, (t.lyrics IS NOT NULL)::boolean AS has_lyrics, t.isrc
FROM tracks t
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE t.artist_id = sqlc.arg(artist_id)
  AND t.deleted_at IS NULL
  AND (NOT sqlc.arg(standalone_live_only)::bool OR (t.release_id IS NULL AND t.status = 'live'))
  AND (NOT sqlc.arg(has_cursor)::bool
       OR (t.created_at, t.id) < (sqlc.arg(before_time)::timestamptz, sqlc.arg(before_id)::uuid))
ORDER BY t.created_at DESC, t.id DESC
LIMIT sqlc.arg(max_rows);

-- name: InsertRelease :one
INSERT INTO releases (artist_id, title, kind, release_date, twitch_tier, patreon_min_cents, genres, publish_at)
VALUES (sqlc.arg(artist_id), sqlc.arg(title), sqlc.arg(kind), sqlc.narg(release_date), sqlc.narg(twitch_tier),
        sqlc.narg(patreon_min_cents), sqlc.arg(genres)::text[], sqlc.narg(publish_at))
RETURNING id;

-- name: UpdateRelease :execrows
UPDATE releases SET
    title = COALESCE(sqlc.narg(title)::text, title),
    kind = COALESCE(sqlc.narg(kind)::text, kind),
    release_date = CASE WHEN sqlc.arg(set_release_date)::bool
                        THEN sqlc.narg(release_date)::date ELSE release_date END,
    twitch_tier = CASE WHEN sqlc.arg(set_twitch_tier)::bool
                       THEN sqlc.narg(twitch_tier)::smallint ELSE twitch_tier END,
    patreon_min_cents = CASE WHEN sqlc.arg(set_patreon_min_cents)::bool
                             THEN sqlc.narg(patreon_min_cents)::integer ELSE patreon_min_cents END,
    genres = COALESCE(sqlc.narg(genres)::text[], genres),
    upc = CASE WHEN sqlc.arg(set_upc)::bool THEN sqlc.narg(upc)::text ELSE upc END,
    -- Publishing a scheduled release now records now as when it came out, so
    -- it is listed as new; one that is already out keeps its time.
    publish_at = CASE WHEN NOT sqlc.arg(set_publish_at)::bool THEN publish_at
                      WHEN sqlc.narg(publish_at)::timestamptz IS NOT NULL THEN sqlc.narg(publish_at)::timestamptz
                      WHEN publish_at > now() THEN now()
                      ELSE publish_at END
WHERE id = sqlc.arg(id) AND artist_id = sqlc.arg(artist_id) AND deleted_at IS NULL;

-- name: LockRelease :one
SELECT id FROM releases
WHERE id = sqlc.arg(id) AND artist_id = sqlc.arg(artist_id) AND deleted_at IS NULL FOR UPDATE;

-- name: LockReleaseTracks :many
SELECT id, status, original_key FROM tracks
WHERE release_id = sqlc.arg(release_id) AND deleted_at IS NULL
ORDER BY id FOR UPDATE;

-- name: CountTracksPointingAtRelease :one
SELECT count(*) FROM tracks WHERE release_id = sqlc.arg(release_id);

-- name: DeleteRelease :exec
DELETE FROM releases WHERE id = sqlc.arg(id);

-- name: WithdrawRelease :exec
UPDATE releases SET deleted_at = now() WHERE id = sqlc.arg(id);

-- tracks_per_day is an admin's override (artist_limits belongs to media).
-- name: LockArtistForUpload :one
SELECT a.terms_accepted_at, a.suspended_at, l.tracks_per_day
FROM artists a
LEFT JOIN artist_limits l ON l.artist_id = a.id
WHERE a.id = sqlc.arg(id)
FOR UPDATE OF a;

-- Counts withdrawn tracks too, so deleting does not free a slot.
-- name: CountTracksCreatedSince :one
SELECT count(*) FROM tracks WHERE artist_id = sqlc.arg(artist_id) AND created_at >= sqlc.arg(since);

-- name: ReleaseOwned :one
SELECT EXISTS (SELECT 1 FROM releases
               WHERE id = sqlc.arg(id) AND artist_id = sqlc.arg(artist_id) AND deleted_at IS NULL);

-- name: NextPosition :one
SELECT (COALESCE(max(position), 0) + 1)::int AS next FROM tracks
WHERE release_id = sqlc.arg(release_id) AND deleted_at IS NULL;

-- name: InsertTrack :one
INSERT INTO tracks (artist_id, release_id, title, position, credits)
VALUES (sqlc.arg(artist_id), sqlc.narg(release_id), sqlc.arg(title), sqlc.arg(position), sqlc.arg(credits))
RETURNING id;

-- name: UpdateTrack :execrows
UPDATE tracks SET
    title = COALESCE(sqlc.narg(title)::text, title),
    position = COALESCE(sqlc.narg(position)::int, position),
    credits = COALESCE(sqlc.narg(credits)::jsonb, credits),
    release_id = CASE WHEN sqlc.arg(set_release)::bool
                      THEN sqlc.narg(release_id)::uuid ELSE release_id END,
    isrc = CASE WHEN sqlc.arg(set_isrc)::bool THEN sqlc.narg(isrc)::text ELSE isrc END
WHERE id = sqlc.arg(id) AND artist_id = sqlc.arg(artist_id) AND deleted_at IS NULL;

-- name: LockOwnTrack :one
SELECT id, status, original_key FROM tracks
WHERE id = sqlc.arg(id) AND artist_id = sqlc.arg(artist_id) AND deleted_at IS NULL FOR UPDATE;

-- Only for a draft that was never uploaded and that nothing refers to.
-- name: DeleteTrack :exec
DELETE FROM tracks WHERE id = sqlc.arg(id);

-- Withdrawal is what "delete" means otherwise: the row stays for the ledger and
-- the takedown record, and every route hides it.
-- name: WithdrawTrack :exec
UPDATE tracks SET deleted_at = now() WHERE id = sqlc.arg(id);

-- Lyrics ---------------------------------------------------------------------

-- name: GetTrackLyrics :one
SELECT t.lyrics, t.status, t.artist_id, a.suspended_at AS artist_suspended_at,
       radio_release_out(t.release_id) AS released
FROM tracks t
JOIN artists a ON a.id = t.artist_id
WHERE t.id = $1 AND t.deleted_at IS NULL;

-- name: SetTrackLyrics :execrows
UPDATE tracks SET lyrics = sqlc.narg(lyrics)::jsonb
WHERE id = sqlc.arg(id) AND artist_id = sqlc.arg(artist_id) AND deleted_at IS NULL;

-- Release as single -----------------------------------------------------------

-- name: LockTrackForSingle :one
SELECT id, title, release_id, status, artwork_key, artwork_color FROM tracks
WHERE id = sqlc.arg(id) AND artist_id = sqlc.arg(artist_id) AND deleted_at IS NULL FOR UPDATE;

-- The track becomes the release's only track. Its own artwork, if any, moves
-- to the release: the track shows it from there. The key is moved, never
-- shared, because replacing artwork deletes the old image. Its colour goes
-- with it.
-- name: MakeTrackSingle :exec
UPDATE tracks SET release_id = sqlc.arg(release_id), position = 1, artwork_key = NULL, artwork_color = NULL
WHERE id = sqlc.arg(id);

-- name: SetNewReleaseArtwork :exec
UPDATE releases SET artwork_key = sqlc.narg(artwork_key), artwork_color = sqlc.narg(artwork_color) WHERE id = sqlc.arg(id);

-- Search and genres ----------------------------------------------------------
--
-- Names are compared folded (radio_fold: lower case, no accents). A name
-- matches when it contains the words typed, or is close to them (trigram word
-- similarity, for typos). Exact names rank first, then names that start with
-- the words, then the closest. pattern is the query with LIKE's wildcards
-- escaped; q is the query as typed.

-- name: SearchArtists :many
SELECT a.id, a.slug, a.name, a.image_key
FROM artists a
WHERE a.suspended_at IS NULL
  AND EXISTS (SELECT 1 FROM tracks t WHERE t.artist_id = a.id AND t.status = 'live' AND t.deleted_at IS NULL
              AND radio_release_out(t.release_id))
  AND (radio_fold(a.name) LIKE '%' || radio_fold(sqlc.arg(pattern)::text) || '%'
       OR radio_fold(sqlc.arg(q)::text) <% radio_fold(a.name))
ORDER BY radio_fold(a.name) = radio_fold(sqlc.arg(q)::text) DESC,
         radio_fold(a.name) LIKE radio_fold(sqlc.arg(pattern)::text) || '%' DESC,
         word_similarity(radio_fold(sqlc.arg(q)::text), radio_fold(a.name)) DESC,
         lower(a.name), a.id
LIMIT sqlc.arg(max_rows);

-- name: SearchReleases :many
SELECT r.id
FROM releases r
JOIN artists a ON a.id = r.artist_id
WHERE r.deleted_at IS NULL AND a.suspended_at IS NULL AND (r.publish_at IS NULL OR r.publish_at <= now())
  AND EXISTS (SELECT 1 FROM tracks t WHERE t.release_id = r.id AND t.status = 'live' AND t.deleted_at IS NULL)
  AND (radio_fold(r.title) LIKE '%' || radio_fold(sqlc.arg(pattern)::text) || '%'
       OR radio_fold(sqlc.arg(q)::text) <% radio_fold(r.title))
ORDER BY radio_fold(r.title) = radio_fold(sqlc.arg(q)::text) DESC,
         radio_fold(r.title) LIKE radio_fold(sqlc.arg(pattern)::text) || '%' DESC,
         word_similarity(radio_fold(sqlc.arg(q)::text), radio_fold(r.title)) DESC,
         r.created_at DESC, r.id
LIMIT sqlc.arg(max_rows);

-- name: SearchTracks :many
SELECT t.id, t.artist_id, t.release_id, t.title, t.position, t.duration_ms, t.credits, t.status,
       t.preview_key,
       a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key,
       r.artwork_key, r.artwork_color, t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color, (t.lyrics IS NOT NULL)::boolean AS has_lyrics
FROM tracks t
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL
  AND radio_release_out(t.release_id)
  AND (radio_fold(t.title) LIKE '%' || radio_fold(sqlc.arg(pattern)::text) || '%'
       OR radio_fold(sqlc.arg(q)::text) <% radio_fold(t.title))
ORDER BY radio_fold(t.title) = radio_fold(sqlc.arg(q)::text) DESC,
         radio_fold(t.title) LIKE radio_fold(sqlc.arg(pattern)::text) || '%' DESC,
         word_similarity(radio_fold(sqlc.arg(q)::text), radio_fold(t.title)) DESC,
         t.created_at DESC, t.id
LIMIT sqlc.arg(max_rows);

-- How many releases the public can see in each genre.
-- name: GenreCounts :many
SELECT g::text AS genre, count(*)::int AS releases
FROM releases r
JOIN artists a ON a.id = r.artist_id
CROSS JOIN LATERAL unnest(r.genres) AS g
WHERE r.deleted_at IS NULL AND a.suspended_at IS NULL AND (r.publish_at IS NULL OR r.publish_at <= now())
  AND EXISTS (SELECT 1 FROM tracks t WHERE t.release_id = r.id AND t.status = 'live' AND t.deleted_at IS NULL)
GROUP BY g;

-- Scheduled releases ------------------------------------------------------------

-- Whether a release is public now: out (no future publish_at) with a live
-- track. A future publish_at may not be set on one that is.
-- name: ReleasePublicNow :one
SELECT ((r.publish_at IS NULL OR r.publish_at <= now())
        AND EXISTS (SELECT 1 FROM tracks t WHERE t.release_id = r.id AND t.status = 'live' AND t.deleted_at IS NULL))::boolean AS out
FROM releases r
WHERE r.id = sqlc.arg(id) AND r.artist_id = sqlc.arg(artist_id) AND r.deleted_at IS NULL;

-- An artist's releases that are scheduled, soonest first: shown on their page
-- as "coming soon", without tracks.
-- name: ListUpcomingReleases :many
SELECT r.id, r.title, r.kind, r.artwork_key, r.artwork_color, r.publish_at
FROM releases r
WHERE r.artist_id = sqlc.arg(artist_id) AND r.deleted_at IS NULL AND r.publish_at > now()
ORDER BY r.publish_at, r.id
LIMIT 10;
