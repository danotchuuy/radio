-- +goose Up

-- Thumbs up (1) and down (-1) from listeners. They steer stations now, and
-- are the data a later "members who like this also like" source needs.
CREATE TABLE track_ratings (
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    track_id   uuid NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
    rating     smallint NOT NULL CHECK (rating IN (-1, 1)),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, track_id)
);
CREATE INDEX track_ratings_track ON track_ratings (track_id, rating);

-- +goose Down
DROP TABLE track_ratings;
