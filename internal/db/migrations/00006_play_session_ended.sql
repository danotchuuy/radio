-- +goose Up
ALTER TABLE play_sessions ADD COLUMN ended_at timestamptz;

-- +goose Down
ALTER TABLE play_sessions DROP COLUMN ended_at;
