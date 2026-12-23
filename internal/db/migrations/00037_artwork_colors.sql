-- +goose Up

-- One representative colour per piece of cover art, worked out on the server
-- when the artwork is uploaded (or by the backfill job), so the front end can
-- tint pages by the cover. tracks.artwork_color belongs to the track's own
-- artwork; a track without its own artwork shows its release's colour.
ALTER TABLE releases ADD COLUMN artwork_color text CHECK (artwork_color ~ '^#[0-9a-f]{6}$');
ALTER TABLE tracks ADD COLUMN artwork_color text CHECK (artwork_color ~ '^#[0-9a-f]{6}$');

-- +goose Down
ALTER TABLE tracks DROP COLUMN artwork_color;
ALTER TABLE releases DROP COLUMN artwork_color;
