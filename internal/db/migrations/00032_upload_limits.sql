-- +goose Up

-- What each track takes up in storage: the original file, and the converted
-- stream and preview. Measured when the file arrives and when it is
-- converted; NULL until then.
ALTER TABLE tracks ADD COLUMN original_bytes bigint;
ALTER TABLE tracks ADD COLUMN stream_bytes bigint;

-- Converted tracks from before this was measured: estimate from the length
-- (160 kb/s stream, 30-second 128 kb/s preview). Originals are measured by
-- the media sweep.
UPDATE tracks
SET stream_bytes = (duration_ms::bigint * 20) + 480000
WHERE hls_prefix IS NOT NULL AND duration_ms IS NOT NULL;

-- An admin's per-artist overrides of the site's upload limits. NULL keeps
-- the site setting.
CREATE TABLE artist_limits (
    artist_id      uuid PRIMARY KEY REFERENCES artists(id) ON DELETE CASCADE,
    max_file_mb    integer CHECK (max_file_mb BETWEEN 1 AND 2000),
    max_minutes    integer CHECK (max_minutes BETWEEN 1 AND 600),
    tracks_per_day integer CHECK (tracks_per_day BETWEEN 0 AND 1000),
    storage_mb     bigint  CHECK (storage_mb BETWEEN 0 AND 10000000),
    note           text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
    updated_by     uuid REFERENCES users(id) ON DELETE SET NULL,
    updated_at     timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE artist_limits;
ALTER TABLE tracks DROP COLUMN stream_bytes;
ALTER TABLE tracks DROP COLUMN original_bytes;
