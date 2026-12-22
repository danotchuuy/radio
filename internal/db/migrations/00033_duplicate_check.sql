-- +goose Up

-- 'held': converted, but kept back for an admin because its audio matches
-- another artist's track or a taken-down one.
ALTER TABLE tracks DROP CONSTRAINT tracks_status_check;
ALTER TABLE tracks ADD CONSTRAINT tracks_status_check
    CHECK (status IN ('pending_upload','processing','live','failed','taken_down','held'));

-- A Chromaprint fingerprint of each converted track's first two minutes.
-- keys are its distinct values, indexed to find tracks worth comparing.
CREATE TABLE track_fingerprints (
    track_id   uuid PRIMARY KEY REFERENCES tracks(id) ON DELETE CASCADE,
    artist_id  uuid NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    fp         integer[] NOT NULL,
    keys       integer[] NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX track_fingerprints_keys ON track_fingerprints USING gin (keys);

-- A held upload and what it matched, until an admin decides.
CREATE TABLE upload_matches (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    track_id         uuid NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
    matched_track_id uuid NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
    score            real NOT NULL,
    reason           text NOT NULL CHECK (reason IN ('other_artist', 'taken_down')),
    created_at       timestamptz NOT NULL DEFAULT now(),
    resolved_at      timestamptz,
    resolution       text CHECK (resolution IN ('released', 'rejected')),
    resolved_by      uuid REFERENCES users(id) ON DELETE SET NULL,
    note             text NOT NULL DEFAULT ''
);
CREATE INDEX upload_matches_open ON upload_matches (created_at) WHERE resolved_at IS NULL;
CREATE INDEX upload_matches_track ON upload_matches (track_id);

-- +goose Down
DROP TABLE upload_matches;
DROP TABLE track_fingerprints;
UPDATE tracks SET status = 'taken_down' WHERE status = 'held';
ALTER TABLE tracks DROP CONSTRAINT tracks_status_check;
ALTER TABLE tracks ADD CONSTRAINT tracks_status_check
    CHECK (status IN ('pending_upload','processing','live','failed','taken_down'));
