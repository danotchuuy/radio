-- +goose Up

-- Lyrics found in an uploaded file's tags (Suno and many taggers write them).
-- They wait here, unpublished, until the artist confirms them by saving them
-- as the track's lyrics, or dismisses them. One row per track: a new upload
-- replaces it. lines is [{"text": s, "timeMs": n | null}], the shape of saved
-- lyrics.
CREATE TABLE track_tag_lyrics (
    track_id     uuid PRIMARY KEY REFERENCES tracks(id) ON DELETE CASCADE,
    artist_id    uuid NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    lines        jsonb NOT NULL,
    found_at     timestamptz NOT NULL,
    dismissed_at timestamptz
);
CREATE INDEX track_tag_lyrics_artist_idx ON track_tag_lyrics (artist_id, found_at DESC);

-- Who asked for an automatic sync: the artist, or the site for lyrics found
-- in the file's tags. Only the artist's requests count towards their daily
-- limit.
ALTER TABLE lyrics_autosyncs
    ADD COLUMN source text NOT NULL DEFAULT 'artist' CHECK (source IN ('artist', 'tags'));

-- +goose Down
ALTER TABLE lyrics_autosyncs DROP COLUMN source;
DROP TABLE track_tag_lyrics;
