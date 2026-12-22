-- +goose Up
-- Twitch subscriber access: an artist lets people who subscribe to their
-- Twitch channel play their music without a site membership.

-- The artist's channel is the Twitch account linked to the artist's own
-- account, copied here when access is turned on. Access is on when both are set.
ALTER TABLE artists
    ADD COLUMN twitch_broadcaster_id text,
    ADD COLUMN twitch_default_tier   smallint CHECK (twitch_default_tier BETWEEN 1 AND 3),
    ADD CONSTRAINT artists_twitch_access_check
        CHECK ((twitch_broadcaster_id IS NULL) = (twitch_default_tier IS NULL));
CREATE UNIQUE INDEX artists_twitch_broadcaster_id_key ON artists (twitch_broadcaster_id)
    WHERE twitch_broadcaster_id IS NOT NULL;

-- A release's own rule: NULL uses the artist's default tier, 0 is members
-- only, 1-3 the lowest tier that unlocks it.
ALTER TABLE releases
    ADD COLUMN twitch_tier smallint CHECK (twitch_tier BETWEEN 0 AND 3);

-- A listener's Twitch tokens, sealed with AES-GCM by internal/accounts. They
-- let the site ask Twitch which channels the listener subscribes to.
CREATE TABLE twitch_tokens (
    user_id        uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    access_token   bytea NOT NULL,
    refresh_token  bytea NOT NULL,
    scopes         text[] NOT NULL DEFAULT '{}',
    expires_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL DEFAULT now()
);

-- What Twitch last said about one listener and one artist's channel. tier 0:
-- not subscribed. A row checked against a different channel than the
-- artist's current one is stale.
CREATE TABLE twitch_subscriptions (
    user_id         uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    artist_id       uuid NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    broadcaster_id  text NOT NULL,
    tier            smallint NOT NULL CHECK (tier BETWEEN 0 AND 3),
    checked_at      timestamptz NOT NULL,
    PRIMARY KEY (user_id, artist_id)
);

-- When the listener's subscriptions were last checked as a whole.
ALTER TABLE users ADD COLUMN twitch_checked_at timestamptz;

-- A session the listener got through a Twitch subscription, not a
-- membership. It never earns credit.
ALTER TABLE play_sessions ADD COLUMN via_twitch boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE play_sessions DROP COLUMN via_twitch;
ALTER TABLE users DROP COLUMN twitch_checked_at;
DROP TABLE twitch_subscriptions;
DROP TABLE twitch_tokens;
ALTER TABLE releases DROP COLUMN twitch_tier;
DROP INDEX artists_twitch_broadcaster_id_key;
ALTER TABLE artists
    DROP CONSTRAINT artists_twitch_access_check,
    DROP COLUMN twitch_default_tier,
    DROP COLUMN twitch_broadcaster_id;
