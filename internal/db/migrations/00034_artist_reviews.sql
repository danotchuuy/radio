-- +goose Up

-- An admin's look at a new artist once their music is out: who looked, when,
-- and a note. An artist with live tracks and no row here is in the "new
-- artists" queue of the admin review page.
CREATE TABLE artist_reviews (
    artist_id   uuid PRIMARY KEY REFERENCES artists(id) ON DELETE CASCADE,
    reviewed_by uuid REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at timestamptz NOT NULL DEFAULT now(),
    note        text NOT NULL DEFAULT '' CHECK (char_length(note) <= 500)
);

-- Artists who were on the site before the queue existed have been seen.
INSERT INTO artist_reviews (artist_id, note)
SELECT id, 'On the site before new-artist review began' FROM artists;

-- +goose Down
DROP TABLE artist_reviews;
