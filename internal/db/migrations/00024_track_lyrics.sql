-- +goose Up
-- A track's lyrics: {"lines": [{"text": "...", "timeMs": 12345 | null}, ...]}.
-- Times, when every non-empty line has one, let the player highlight along.
ALTER TABLE tracks ADD COLUMN lyrics jsonb;

-- +goose Down
ALTER TABLE tracks DROP COLUMN lyrics;
