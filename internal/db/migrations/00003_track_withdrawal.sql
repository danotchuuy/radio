-- +goose Up
-- An artist can withdraw a track that has been played. The row stays, because
-- play sessions, allocations and takedowns refer to it; it is hidden everywhere.
ALTER TABLE tracks ADD COLUMN deleted_at timestamptz;
ALTER TABLE releases ADD COLUMN deleted_at timestamptz;

-- +goose Down
ALTER TABLE releases DROP COLUMN deleted_at;
ALTER TABLE tracks DROP COLUMN deleted_at;
