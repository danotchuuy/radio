-- +goose Up

-- The representative colour of an artist's photo, worked out like
-- releases.artwork_color (at upload, or by the backfill job), so the artist
-- page can be tinted by it.
ALTER TABLE artists ADD COLUMN image_color text CHECK (image_color ~ '^#[0-9a-f]{6}$');

-- +goose Down
ALTER TABLE artists DROP COLUMN image_color;
