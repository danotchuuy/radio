-- +goose Up
-- A track may have artwork of its own; without it, it shows its release's.
ALTER TABLE tracks ADD COLUMN artwork_key text;

-- +goose Down
ALTER TABLE tracks DROP COLUMN artwork_key;
