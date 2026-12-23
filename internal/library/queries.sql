-- Library: favorites and playlists. A track is shown only when the public can
-- see it: live, not withdrawn, its artist not suspended and its release out.

-- Favorites ------------------------------------------------------------------

-- name: TrackVisible :one
SELECT EXISTS (
    SELECT 1 FROM tracks t JOIN artists a ON a.id = t.artist_id
    WHERE t.id = sqlc.arg(id) AND t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL AND radio_release_out(t.release_id)
);

-- name: CountVisibleTracks :one
SELECT count(*) FROM tracks t JOIN artists a ON a.id = t.artist_id
WHERE t.id = ANY(sqlc.arg(ids)::uuid[]) AND t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL AND radio_release_out(t.release_id);

-- name: LockUser :exec
SELECT id FROM users WHERE id = sqlc.arg(id) FOR UPDATE;

-- name: CountFavorites :one
SELECT count(*) FROM favorites WHERE user_id = sqlc.arg(user_id);

-- name: AddFavorite :exec
INSERT INTO favorites (user_id, track_id) VALUES (sqlc.arg(user_id), sqlc.arg(track_id))
ON CONFLICT DO NOTHING;

-- name: RemoveFavorite :exec
DELETE FROM favorites WHERE user_id = sqlc.arg(user_id) AND track_id = sqlc.arg(track_id);

-- name: FavoriteIDs :many
SELECT f.track_id FROM favorites f
JOIN tracks t ON t.id = f.track_id JOIN artists a ON a.id = t.artist_id
WHERE f.user_id = sqlc.arg(user_id) AND t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL AND radio_release_out(t.release_id)
ORDER BY f.created_at DESC, f.track_id DESC;

-- name: ListFavorites :many
SELECT f.created_at AS favorited_at,
       t.id, t.release_id, t.title, t.position, t.duration_ms, t.credits, t.status, t.preview_key,
       t.artist_id, a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key,
       r.artwork_key, r.artwork_color, t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color, (t.lyrics IS NOT NULL)::boolean AS has_lyrics
FROM favorites f
JOIN tracks t ON t.id = f.track_id
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE f.user_id = sqlc.arg(user_id)
  AND t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL AND radio_release_out(t.release_id)
  AND (NOT sqlc.arg(has_cursor)::bool
       OR (f.created_at, f.track_id) < (sqlc.arg(before_time)::timestamptz, sqlc.arg(before_id)::uuid))
ORDER BY f.created_at DESC, f.track_id DESC
LIMIT sqlc.arg(max_rows);

-- Playlists ------------------------------------------------------------------

-- name: CountPlaylists :one
SELECT count(*) FROM playlists WHERE user_id = sqlc.arg(user_id);

-- name: InsertPlaylist :one
INSERT INTO playlists (user_id, name) VALUES (sqlc.arg(user_id), sqlc.arg(name)) RETURNING id;

-- name: LockPlaylist :one
SELECT id FROM playlists WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) FOR UPDATE;

-- name: GetPlaylist :one
SELECT id, name, created_at, updated_at FROM playlists
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: RenamePlaylist :exec
UPDATE playlists SET name = sqlc.arg(name), updated_at = now() WHERE id = sqlc.arg(id);

-- name: TouchPlaylist :exec
UPDATE playlists SET updated_at = now() WHERE id = sqlc.arg(id);

-- name: DeletePlaylist :execrows
DELETE FROM playlists WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: ListPlaylists :many
SELECT p.id, p.name, p.created_at, p.updated_at FROM playlists p
WHERE p.user_id = sqlc.arg(user_id)
  AND (NOT sqlc.arg(has_cursor)::bool
       OR (p.updated_at, p.id) < (sqlc.arg(before_time)::timestamptz, sqlc.arg(before_id)::uuid))
ORDER BY p.updated_at DESC, p.id DESC
LIMIT sqlc.arg(max_rows);

-- Counts, durations and the first covers of the playlists' shown tracks.
-- name: PlaylistStats :many
SELECT i.playlist_id, count(*)::int AS track_count, COALESCE(sum(t.duration_ms), 0)::bigint AS duration_ms,
       (array_agg(COALESCE(t.artwork_key, r.artwork_key) ORDER BY i.position, i.id)
          FILTER (WHERE COALESCE(t.artwork_key, r.artwork_key) IS NOT NULL))::text[] AS artwork_keys
FROM playlist_items i
JOIN tracks t ON t.id = i.track_id
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE i.playlist_id = ANY(sqlc.arg(ids)::uuid[])
  AND t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL AND radio_release_out(t.release_id)
GROUP BY i.playlist_id;

-- name: CountItems :one
SELECT count(*) FROM playlist_items WHERE playlist_id = sqlc.arg(playlist_id);

-- name: NextItemPosition :one
SELECT COALESCE(max(position), 0)::int + 1 FROM playlist_items WHERE playlist_id = sqlc.arg(playlist_id);

-- name: InsertItem :exec
INSERT INTO playlist_items (playlist_id, track_id, position)
VALUES (sqlc.arg(playlist_id), sqlc.arg(track_id), sqlc.arg(position));

-- name: DeleteItem :execrows
DELETE FROM playlist_items WHERE id = sqlc.arg(id) AND playlist_id = sqlc.arg(playlist_id);

-- Every item, shown or not, in order, with whether it is shown.
-- name: ItemOrder :many
SELECT i.id, (t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL AND radio_release_out(t.release_id))::boolean AS shown
FROM playlist_items i
JOIN tracks t ON t.id = i.track_id
JOIN artists a ON a.id = t.artist_id
WHERE i.playlist_id = sqlc.arg(playlist_id)
ORDER BY i.position, i.id;

-- name: SetItemPositions :exec
UPDATE playlist_items i SET position = o.pos
FROM unnest(sqlc.arg(ids)::uuid[]) WITH ORDINALITY AS o(id, pos)
WHERE i.id = o.id AND i.playlist_id = sqlc.arg(playlist_id);

-- name: ListItems :many
SELECT i.id AS item_id,
       t.id, t.release_id, t.title, t.position, t.duration_ms, t.credits, t.status, t.preview_key,
       t.artist_id, a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key,
       r.artwork_key, r.artwork_color, t.artwork_key AS track_artwork_key, t.artwork_color AS track_artwork_color, (t.lyrics IS NOT NULL)::boolean AS has_lyrics
FROM playlist_items i
JOIN tracks t ON t.id = i.track_id
JOIN artists a ON a.id = t.artist_id
LEFT JOIN releases r ON r.id = t.release_id
WHERE i.playlist_id = sqlc.arg(playlist_id)
  AND t.status = 'live' AND t.deleted_at IS NULL AND a.suspended_at IS NULL AND radio_release_out(t.release_id)
ORDER BY i.position, i.id;

-- Account deletion ------------------------------------------------------------

-- name: DeleteUserFavorites :exec
DELETE FROM favorites WHERE user_id = sqlc.arg(user_id);

-- name: DeleteUserPlaylists :exec
DELETE FROM playlists WHERE user_id = sqlc.arg(user_id);
