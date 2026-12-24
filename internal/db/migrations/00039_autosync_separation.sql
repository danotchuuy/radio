-- +goose Up

-- What automatic lyric sync heard: the separated vocals, or the full mix when
-- separation was on but failed or timed out (separation_error says why).
-- NULL when separation was off, and for requests before this column.
ALTER TABLE lyrics_autosyncs
    ADD COLUMN separation text CHECK (separation IN ('vocals', 'full_mix')),
    ADD COLUMN separation_error text;

-- +goose Down
ALTER TABLE lyrics_autosyncs DROP COLUMN separation_error, DROP COLUMN separation;
