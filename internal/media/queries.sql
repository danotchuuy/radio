-- Queries owned by internal/media: upload state on tracks, artwork keys, and
-- play sessions.

-- name: LockTrackForArtist :one
SELECT id, artist_id, status, original_key
FROM tracks
WHERE id = $1 AND artist_id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: GetTrackStatusForArtist :one
SELECT id, status FROM tracks WHERE id = $1 AND artist_id = $2 AND deleted_at IS NULL;

-- name: MarkTrackProcessing :exec
UPDATE tracks SET status = 'processing', original_key = $2 WHERE id = $1;

-- name: GetTrackForConversion :one
SELECT id, artist_id, status, original_key, deleted_at FROM tracks WHERE id = $1;

-- Only a track still in 'processing' and not withdrawn can go live, so a
-- takedown or withdrawal that happened while it was converting is never
-- overwritten.
-- name: MarkTrackLive :execrows
UPDATE tracks
SET status = 'live', hls_prefix = $2, preview_key = $3, enc_key = $4, duration_ms = $5,
    published_at = COALESCE(published_at, sqlc.arg(now)::timestamptz)
WHERE id = $1 AND status = 'processing' AND deleted_at IS NULL;

-- name: MarkTrackFailed :execrows
UPDATE tracks SET status = 'failed' WHERE id = $1 AND status = 'processing';

-- name: GetTrackView :one
SELECT t.id, t.release_id, t.title, t.position, t.duration_ms, t.credits, t.status, t.preview_key,
       a.id AS artist_id, a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key,
       r.artwork_key AS release_artwork_key, r.artwork_color AS release_artwork_color,
       t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color,
       (t.lyrics IS NOT NULL)::boolean AS has_lyrics
FROM tracks t
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE t.id = $1;

-- name: GetTrackViews :many
SELECT t.id, t.release_id, t.title, t.position, t.duration_ms, t.credits, t.status, t.preview_key,
       a.id AS artist_id, a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key,
       r.artwork_key AS release_artwork_key, r.artwork_color AS release_artwork_color,
       t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color,
       (t.lyrics IS NOT NULL)::boolean AS has_lyrics
FROM tracks t
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE t.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: LockReleaseForArtist :one
SELECT id, artwork_key FROM releases WHERE id = $1 AND artist_id = $2 AND deleted_at IS NULL FOR UPDATE;

-- The colour belongs to the key: both change together.
-- name: SetReleaseArtwork :exec
UPDATE releases SET artwork_key = sqlc.narg(artwork_key), artwork_color = sqlc.narg(artwork_color)
WHERE id = sqlc.arg(id);

-- name: LockTrackArtwork :one
SELECT id, artwork_key FROM tracks WHERE id = $1 AND artist_id = $2 AND deleted_at IS NULL FOR UPDATE;

-- name: SetTrackArtwork :exec
UPDATE tracks SET artwork_key = sqlc.narg(artwork_key), artwork_color = sqlc.narg(artwork_color)
WHERE id = sqlc.arg(id);

-- name: TrackOwnedByArtist :one
SELECT EXISTS (SELECT 1 FROM tracks WHERE id = $1 AND artist_id = $2 AND deleted_at IS NULL);

-- name: LockArtist :one
SELECT id, image_key FROM artists WHERE id = $1 FOR UPDATE;

-- name: SetArtistImage :exec
UPDATE artists SET image_key = sqlc.narg(image_key), image_color = sqlc.narg(image_color) WHERE id = sqlc.arg(id);

-- name: GetPlayableTrack :one
-- Playable: live, not withdrawn, converted, and the artist is not suspended.
-- twitch_tier is the Twitch subscription tier that unlocks the track without
-- a membership: the release's own rule, else the artist's default; 0 when
-- subscriber access is off or the release is for members only.
SELECT t.id, t.artist_id, t.hls_prefix, t.duration_ms,
       a.twitch_broadcaster_id,
       (CASE WHEN a.twitch_broadcaster_id IS NULL THEN 0
             ELSE COALESCE(r.twitch_tier, a.twitch_default_tier, 0) END)::smallint AS twitch_tier,
       a.patreon_campaign_id,
       -- The same for patrons: the lowest pledge in cents, 0 for no access.
       (CASE WHEN a.patreon_campaign_id IS NULL THEN 0
             ELSE COALESCE(r.patreon_min_cents, a.patreon_min_cents, 0) END)::integer AS patreon_min_cents,
       -- A scheduled release's tracks play only for their artist until it is out.
       radio_release_out(t.release_id) AS released
FROM tracks t
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE t.id = $1 AND t.status = 'live' AND t.deleted_at IS NULL AND t.hls_prefix IS NOT NULL
  AND a.suspended_at IS NULL;

-- A session is live while it has not been ended (ended_at IS NULL) and has
-- had a heartbeat (or was started) after the cutoff.
-- name: CountLiveSessions :one
SELECT count(*) FROM play_sessions
WHERE user_id = $1 AND ended_at IS NULL AND last_heartbeat_at > sqlc.arg(cutoff)::timestamptz;

-- name: CountNewerLiveSessions :one
SELECT count(*) FROM play_sessions p
WHERE p.user_id = $1 AND p.ended_at IS NULL
  AND p.last_heartbeat_at > sqlc.arg(cutoff)::timestamptz
  AND (p.started_at, p.id) > (sqlc.arg(started_at)::timestamptz, sqlc.arg(id)::uuid);

-- name: InsertPlaySession :one
INSERT INTO play_sessions (user_id, track_id, artist_id, started_at, last_heartbeat_at, device, ip_hash, via_twitch, via_patreon, via_grant)
VALUES ($1, $2, $3, sqlc.arg(now)::timestamptz, sqlc.arg(now)::timestamptz, $4, $5, $6, $7, $8)
RETURNING id;

-- name: LockPlaySession :one
SELECT p.id, p.user_id, p.track_id, p.started_at, p.last_heartbeat_at, p.ended_at, p.seconds_listened,
       p.credited_seconds, t.duration_ms, p.via_twitch, p.via_patreon, p.via_grant,
       (t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL
        AND (radio_release_out(t.release_id) OR a.user_id = p.user_id))::boolean AS playable,
       -- An artist listening to their own music: allowed without a membership, never credited.
       (a.user_id = p.user_id)::boolean AS own_music
FROM play_sessions p
JOIN tracks t ON t.id = p.track_id
JOIN artists a ON a.id = t.artist_id
WHERE p.id = $1
FOR UPDATE OF p;

-- name: UpdatePlaySession :exec
UPDATE play_sessions
SET last_heartbeat_at = $2, seconds_listened = $3, credited_seconds = $4
WHERE id = $1;

-- Ending a session records when, and its final totals. last_heartbeat_at is
-- left alone: it only ever means the time of the last heartbeat.
-- name: EndPlaySession :exec
UPDATE play_sessions
SET ended_at = sqlc.arg(ended_at)::timestamptz, seconds_listened = $2, credited_seconds = $3
WHERE id = $1 AND ended_at IS NULL;

-- Sessions the player never ended (tab closed, connection lost) are closed
-- at their last heartbeat once they have been silent for a long time.
-- name: CloseAbandonedSessions :execrows
UPDATE play_sessions SET ended_at = last_heartbeat_at
WHERE ended_at IS NULL AND last_heartbeat_at < sqlc.arg(cutoff)::timestamptz;

-- Counted plays (30 seconds or more) of one track by one member that started
-- earlier on the same UTC day.
-- name: CountEarlierPlaysOfTrack :one
SELECT count(*) FROM play_sessions p
WHERE p.user_id = $1 AND p.track_id = $2
  AND p.started_at >= sqlc.arg(day_start)::timestamptz AND p.started_at < sqlc.arg(day_end)::timestamptz
  AND p.seconds_listened >= sqlc.arg(min_seconds)::int
  AND (p.started_at, p.id) < (sqlc.arg(started_at)::timestamptz, sqlc.arg(id)::uuid);

-- name: SumOtherCreditedSeconds :one
SELECT COALESCE(sum(credited_seconds), 0)::bigint FROM play_sessions
WHERE user_id = $1 AND id <> $2
  AND started_at >= sqlc.arg(day_start)::timestamptz AND started_at < sqlc.arg(day_end)::timestamptz;

-- name: ReleaseOwnedByArtist :one
SELECT EXISTS (SELECT 1 FROM releases WHERE id = $1 AND artist_id = $2 AND deleted_at IS NULL);

-- Serialises the play-session accounting of one member, so two requests
-- cannot both pass the simultaneous-session check or both claim the last of
-- the daily allowance.
-- name: LockMemberListening :exec
SELECT pg_advisory_xact_lock(hashtextextended('media.listening:' || sqlc.arg(user_id)::uuid::text, 0));

-- Stream cleanup ---------------------------------------------------------------
-- A track that is withdrawn or taken down must not keep playable objects.
-- hls_prefix doubles as "stream objects exist": the purge clears it.

-- name: LockTrackForPurge :one
SELECT id, (status = 'taken_down' OR deleted_at IS NOT NULL)::boolean AS unplayable
FROM tracks WHERE id = $1 FOR UPDATE;

-- name: ClearTrackStreams :exec
UPDATE tracks SET hls_prefix = NULL, preview_key = NULL, enc_key = NULL WHERE id = $1;

-- name: ListTracksToPurge :many
SELECT id FROM tracks
WHERE (status = 'taken_down' OR deleted_at IS NOT NULL)
  AND (hls_prefix IS NOT NULL OR preview_key IS NOT NULL)
ORDER BY id LIMIT $1;

-- A track that is 'live' again after its streams were purged (a reversed
-- takedown) has to be converted again from the private master.
-- name: ListTracksToReconvert :many
SELECT id FROM tracks
WHERE status = 'live' AND deleted_at IS NULL AND hls_prefix IS NULL AND original_key IS NOT NULL
ORDER BY id LIMIT $1;

-- name: MarkTrackForReconversion :execrows
UPDATE tracks SET status = 'processing'
WHERE id = $1 AND status IN ('live', 'failed') AND deleted_at IS NULL AND hls_prefix IS NULL
  AND original_key IS NOT NULL;

-- name: LockProcessingTrack :one
SELECT id FROM tracks
WHERE id = $1 AND status = 'processing' AND deleted_at IS NULL AND original_key IS NOT NULL
FOR UPDATE;

-- Automatic lyric sync ------------------------------------------------------

-- name: GetTrackForAutosync :one
SELECT id, artist_id, status, duration_ms, original_key, deleted_at
FROM tracks WHERE id = $1;

-- Only the artist's own requests count towards their daily limit, not those
-- the site makes for lyrics found in an upload's tags.
-- name: CountAutosyncsSince :one
SELECT count(*) FROM lyrics_autosyncs
WHERE artist_id = $1 AND source = 'artist' AND requested_at > sqlc.arg(since)::timestamptz;

-- name: SupersedeAutosyncs :exec
UPDATE lyrics_autosyncs SET status = 'superseded', finished_at = sqlc.arg(now)::timestamptz
WHERE track_id = $1 AND status IN ('queued', 'running');

-- name: InsertAutosync :exec
INSERT INTO lyrics_autosyncs (id, track_id, artist_id, status, lines, requested_at, source)
VALUES ($1, $2, $3, 'queued', $4, $5, sqlc.arg(source));

-- The newest request of each of these tracks.
-- name: LatestAutosyncs :many
SELECT DISTINCT ON (track_id) * FROM lyrics_autosyncs
WHERE track_id = ANY(sqlc.arg(track_ids)::uuid[]) AND status <> 'superseded'
ORDER BY track_id, requested_at DESC;

-- Lyrics from upload tags --------------------------------------------------------

-- Stored only while the track has no lyrics of its own. A new upload replaces
-- what an earlier one found, and offers it again even if that was dismissed.
-- name: UpsertTagLyrics :execrows
INSERT INTO track_tag_lyrics (track_id, artist_id, lines, found_at)
SELECT t.id, t.artist_id, sqlc.arg(lines)::jsonb, sqlc.arg(now)::timestamptz
FROM tracks t WHERE t.id = sqlc.arg(track_id) AND t.lyrics IS NULL
ON CONFLICT (track_id) DO UPDATE
SET lines = EXCLUDED.lines, artist_id = EXCLUDED.artist_id, found_at = EXCLUDED.found_at, dismissed_at = NULL;

-- name: DeleteTagLyrics :exec
DELETE FROM track_tag_lyrics WHERE track_id = $1;

-- Tag lyrics still waiting for the artist: not dismissed, and the track has
-- no lyrics of its own.
-- name: GetPendingTagLyrics :one
SELECT g.track_id, g.artist_id, g.lines, g.found_at, t.duration_ms
FROM track_tag_lyrics g
JOIN tracks t ON t.id = g.track_id
WHERE g.track_id = $1 AND g.dismissed_at IS NULL AND t.lyrics IS NULL AND t.deleted_at IS NULL;

-- name: DismissTagLyrics :execrows
UPDATE track_tag_lyrics SET dismissed_at = sqlc.arg(now)::timestamptz
WHERE track_id = sqlc.arg(track_id) AND artist_id = sqlc.arg(artist_id) AND dismissed_at IS NULL;

-- name: ListLyricsToConfirm :many
SELECT g.track_id, g.lines, g.found_at
FROM track_tag_lyrics g
JOIN tracks t ON t.id = g.track_id
WHERE g.artist_id = $1 AND g.dismissed_at IS NULL AND t.lyrics IS NULL
  AND t.deleted_at IS NULL AND t.status <> 'taken_down'
ORDER BY g.found_at DESC, g.track_id
LIMIT 200;

-- name: LatestAutosync :one
SELECT * FROM lyrics_autosyncs
WHERE track_id = $1 AND status <> 'superseded'
ORDER BY requested_at DESC LIMIT 1;

-- name: GetAutosync :one
SELECT * FROM lyrics_autosyncs WHERE id = $1;

-- name: StartAutosync :execrows
UPDATE lyrics_autosyncs SET status = 'running', started_at = sqlc.arg(now)::timestamptz
WHERE id = $1 AND status IN ('queued', 'running');

-- name: FinishAutosync :execrows
UPDATE lyrics_autosyncs
SET status = sqlc.arg(status), result = sqlc.narg(result), error = sqlc.narg(error),
    separation = sqlc.narg(separation), separation_error = sqlc.narg(separation_error),
    finished_at = sqlc.arg(now)::timestamptz
WHERE id = $1 AND status = 'running';

-- Upload limits ---------------------------------------------------------------

-- name: GetArtistLimits :one
SELECT * FROM artist_limits WHERE artist_id = $1;

-- name: UpsertArtistLimits :one
INSERT INTO artist_limits (artist_id, max_file_mb, max_minutes, tracks_per_day, storage_mb, note, updated_by, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now())
ON CONFLICT (artist_id) DO UPDATE
SET max_file_mb = EXCLUDED.max_file_mb, max_minutes = EXCLUDED.max_minutes,
    tracks_per_day = EXCLUDED.tracks_per_day, storage_mb = EXCLUDED.storage_mb,
    note = EXCLUDED.note, updated_by = EXCLUDED.updated_by, updated_at = now()
RETURNING *;

-- What an artist's tracks take up. A withdrawn (deleted) track stops counting
-- at once; a taken-down one keeps counting, since its original is kept.
-- name: ArtistStorageUsed :one
SELECT COALESCE(SUM(COALESCE(original_bytes, 0) + CASE WHEN hls_prefix IS NOT NULL THEN COALESCE(stream_bytes, 0) ELSE 0 END), 0)::bigint AS used,
       count(*) FILTER (WHERE original_key IS NOT NULL AND original_bytes IS NULL)::bigint AS unmeasured
FROM tracks
WHERE artist_id = sqlc.arg(artist_id) AND deleted_at IS NULL
  -- A track being uploaded again no longer counts its old file.
  AND (sqlc.narg(except_id)::uuid IS NULL OR id <> sqlc.narg(except_id)::uuid);

-- Counted plays by paying members, which raise the storage allowance.
-- name: ArtistCountedPlays :one
SELECT count(*)::bigint FROM play_sessions WHERE artist_id = $1 AND credited_seconds > 0;

-- name: SetOriginalBytes :exec
UPDATE tracks SET original_bytes = $2 WHERE id = $1;

-- name: SetStreamBytes :exec
UPDATE tracks SET stream_bytes = $2 WHERE id = $1;

-- Originals from before sizes were recorded, measured a few at a time.
-- name: ListUnmeasuredOriginals :many
SELECT id, original_key FROM tracks
WHERE original_key IS NOT NULL AND original_bytes IS NULL AND deleted_at IS NULL
ORDER BY created_at
LIMIT 50;

-- name: GetArtistIDBySlug :one
SELECT id, name FROM artists WHERE slug = $1;

-- name: GetTrackArtistID :one
SELECT artist_id FROM tracks WHERE id = $1;

-- name: CountTracksCreatedSince :one
SELECT count(*)::bigint FROM tracks WHERE artist_id = $1 AND created_at >= sqlc.arg(since)::timestamptz;

-- Duplicate check --------------------------------------------------------------

-- Fingerprints worth comparing with a new one: those sharing the most exact
-- values. Withdrawn tracks are left out; taken-down ones are kept.
-- name: FingerprintCandidates :many
SELECT f.track_id, f.artist_id, f.fp, t.status
FROM track_fingerprints f
JOIN tracks t ON t.id = f.track_id
WHERE f.keys && sqlc.arg(keys)::int[] AND f.track_id <> sqlc.arg(track_id) AND t.deleted_at IS NULL
ORDER BY cardinality(ARRAY(SELECT unnest(f.keys) INTERSECT SELECT unnest(sqlc.arg(keys)::int[]))) DESC
LIMIT 25;

-- name: UpsertFingerprint :exec
INSERT INTO track_fingerprints (track_id, artist_id, fp, keys) VALUES ($1, $2, $3, $4)
ON CONFLICT (track_id) DO UPDATE SET fp = EXCLUDED.fp, keys = EXCLUDED.keys, created_at = now();

-- name: InsertUploadMatch :exec
INSERT INTO upload_matches (track_id, matched_track_id, score, reason) VALUES ($1, $2, $3, $4);

-- name: MarkTrackHeld :execrows
UPDATE tracks SET status = 'held', hls_prefix = $2, preview_key = $3, enc_key = $4, duration_ms = $5
WHERE id = $1 AND status = 'processing' AND deleted_at IS NULL;

-- name: ListOpenMatches :many
SELECT m.id, m.track_id, m.matched_track_id, m.score, m.reason, m.created_at,
       t.title AS track_title, t.preview_key AS track_preview, a.id AS artist_id, a.slug AS artist_slug, a.name AS artist_name,
       mt.title AS matched_title, mt.status AS matched_status, mt.preview_key AS matched_preview,
       ma.id AS matched_artist_id, ma.slug AS matched_artist_slug, ma.name AS matched_artist_name
FROM upload_matches m
JOIN tracks t ON t.id = m.track_id
JOIN artists a ON a.id = t.artist_id
JOIN tracks mt ON mt.id = m.matched_track_id
JOIN artists ma ON ma.id = mt.artist_id
WHERE m.resolved_at IS NULL
ORDER BY m.created_at, m.id
LIMIT 200;

-- name: LockMatch :one
SELECT m.id, m.track_id, m.resolved_at, t.status AS track_status, t.artist_id
FROM upload_matches m JOIN tracks t ON t.id = m.track_id
WHERE m.id = $1
FOR UPDATE OF m, t;

-- name: ResolveMatches :exec
-- Resolves every open match of the track: one decision covers them all.
UPDATE upload_matches SET resolved_at = now(), resolution = sqlc.arg(resolution), resolved_by = sqlc.arg(resolved_by), note = sqlc.arg(note)
WHERE track_id = sqlc.arg(track_id) AND resolved_at IS NULL;

-- name: ReleaseHeldTrack :execrows
UPDATE tracks SET status = 'live', published_at = COALESCE(published_at, now())
WHERE id = $1 AND status = 'held';

-- name: CountHeldUploads :one
SELECT count(DISTINCT track_id) FROM upload_matches WHERE resolved_at IS NULL;

-- Artwork colours ---------------------------------------------------------------
-- Artwork stored before colours were worked out, a batch at a time. Keys in
-- skip_keys failed earlier in this process and are left out.

-- name: ListReleasesWithoutArtworkColor :many
SELECT id, artwork_key::text AS artwork_key FROM releases
WHERE artwork_key IS NOT NULL AND artwork_color IS NULL AND deleted_at IS NULL
  AND NOT (artwork_key = ANY(COALESCE(sqlc.arg(skip_keys)::text[], '{}')))
ORDER BY id
LIMIT sqlc.arg(max_rows);

-- name: ListTracksWithoutArtworkColor :many
SELECT id, artwork_key::text AS artwork_key FROM tracks
WHERE artwork_key IS NOT NULL AND artwork_color IS NULL AND deleted_at IS NULL
  AND NOT (artwork_key = ANY(COALESCE(sqlc.arg(skip_keys)::text[], '{}')))
ORDER BY id
LIMIT sqlc.arg(max_rows);

-- Only while the artwork is still the one the colour was worked out from.
-- name: SetReleaseArtworkColor :exec
UPDATE releases SET artwork_color = sqlc.arg(artwork_color)
WHERE id = sqlc.arg(id) AND artwork_key = sqlc.arg(artwork_key) AND artwork_color IS NULL;

-- name: SetTrackArtworkColor :exec
UPDATE tracks SET artwork_color = sqlc.arg(artwork_color)
WHERE id = sqlc.arg(id) AND artwork_key = sqlc.arg(artwork_key) AND artwork_color IS NULL;

-- name: ListArtistsWithoutImageColor :many
SELECT id, image_key::text AS image_key FROM artists
WHERE image_key IS NOT NULL AND image_color IS NULL
  AND NOT (image_key = ANY(COALESCE(sqlc.arg(skip_keys)::text[], '{}')))
ORDER BY id
LIMIT sqlc.arg(max_rows);

-- name: SetArtistImageColor :exec
UPDATE artists SET image_color = sqlc.arg(image_color)
WHERE id = sqlc.arg(id) AND image_key = sqlc.arg(image_key) AND image_color IS NULL;
