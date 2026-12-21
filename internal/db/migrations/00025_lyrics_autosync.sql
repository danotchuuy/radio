-- +goose Up
-- Requests to sync a track's lyrics automatically. The worker listens to the
-- track and suggests a start time for each line; the artist reviews them in
-- the editor before saving. One row per request; the newest for a track is
-- the one shown, and rows by artist and time enforce the daily limit.
CREATE TABLE lyrics_autosyncs (
    id            uuid PRIMARY KEY,
    track_id      uuid NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
    artist_id     uuid NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    status        text NOT NULL CHECK (status IN ('queued', 'running', 'done', 'failed', 'superseded')),
    lines         jsonb NOT NULL,   -- the lines sent, as strings; "" is a gap between verses
    result        jsonb,            -- per line: {"timeMs": n | null, "sure": bool}
    error         text,             -- shown to the artist when status is 'failed'
    requested_at  timestamptz NOT NULL,
    started_at    timestamptz,
    finished_at   timestamptz
);
CREATE INDEX lyrics_autosyncs_track_idx ON lyrics_autosyncs (track_id, requested_at DESC);
CREATE INDEX lyrics_autosyncs_artist_idx ON lyrics_autosyncs (artist_id, requested_at);

-- +goose Down
DROP TABLE lyrics_autosyncs;
