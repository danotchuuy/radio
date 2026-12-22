-- +goose Up

-- Each user's favorite tracks and playlists (internal/library). Private to
-- their owner. Rows for tracks that are later hidden are kept and filtered
-- out when read, so they come back if the track does.

CREATE TABLE favorites (
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    track_id   uuid NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, track_id)
);
CREATE INDEX favorites_by_time ON favorites (user_id, created_at DESC, track_id DESC);

CREATE TABLE playlists (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX playlists_by_update ON playlists (user_id, updated_at DESC, id DESC);

-- position orders the items; it is rewritten whole on reorder.
CREATE TABLE playlist_items (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    playlist_id uuid NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
    track_id    uuid NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
    position    integer NOT NULL,
    added_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX playlist_items_order ON playlist_items (playlist_id, position);
CREATE INDEX playlist_items_track ON playlist_items (track_id);

-- +goose Down
DROP TABLE playlist_items;
DROP TABLE playlists;
DROP TABLE favorites;
