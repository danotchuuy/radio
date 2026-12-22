-- +goose Up
-- Access for Patreon supporters: an artist lets their active patrons play
-- their music without a site membership.

-- Patreon can be linked to an account (never used to sign in).
ALTER TABLE sign_in_identities DROP CONSTRAINT sign_in_identities_provider_check;
ALTER TABLE sign_in_identities ADD CONSTRAINT sign_in_identities_provider_check
    CHECK (provider IN ('email','google','discord','twitch','patreon'));

-- One table for every provider's sealed tokens; Twitch's move here.
CREATE TABLE provider_tokens (
    user_id        uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider       text NOT NULL CHECK (provider IN ('twitch','patreon')),
    access_token   bytea NOT NULL,
    refresh_token  bytea NOT NULL,
    scopes         text[] NOT NULL DEFAULT '{}',
    expires_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, provider)
);
INSERT INTO provider_tokens (user_id, provider, access_token, refresh_token, scopes, expires_at, updated_at)
SELECT user_id, 'twitch', access_token, refresh_token, scopes, expires_at, updated_at FROM twitch_tokens;
DROP TABLE twitch_tokens;

-- The artist's Patreon page (campaign), copied when access is turned on, and
-- the lowest pledge in cents that unlocks their music (1: any paying patron).
ALTER TABLE artists
    ADD COLUMN patreon_campaign_id text,
    ADD COLUMN patreon_min_cents   integer CHECK (patreon_min_cents >= 1),
    ADD CONSTRAINT artists_patreon_access_check
        CHECK ((patreon_campaign_id IS NULL) = (patreon_min_cents IS NULL));
CREATE UNIQUE INDEX artists_patreon_campaign_id_key ON artists (patreon_campaign_id)
    WHERE patreon_campaign_id IS NOT NULL;

-- A release's own rule: NULL the artist's, 0 members only, else the lowest pledge.
ALTER TABLE releases
    ADD COLUMN patreon_min_cents integer CHECK (patreon_min_cents >= 0);

-- What Patreon last said about one listener and one artist's page:
-- amount_cents is what their active, paid membership covers (0: none).
CREATE TABLE patreon_memberships (
    user_id       uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    artist_id     uuid NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    campaign_id   text NOT NULL,
    amount_cents  integer NOT NULL CHECK (amount_cents >= 0),
    checked_at    timestamptz NOT NULL,
    PRIMARY KEY (user_id, artist_id)
);

ALTER TABLE users ADD COLUMN patreon_checked_at timestamptz;

ALTER TABLE play_sessions ADD COLUMN via_patreon boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE play_sessions DROP COLUMN via_patreon;
ALTER TABLE users DROP COLUMN patreon_checked_at;
DROP TABLE patreon_memberships;
ALTER TABLE releases DROP COLUMN patreon_min_cents;
DROP INDEX artists_patreon_campaign_id_key;
ALTER TABLE artists
    DROP CONSTRAINT artists_patreon_access_check,
    DROP COLUMN patreon_min_cents,
    DROP COLUMN patreon_campaign_id;
CREATE TABLE twitch_tokens (
    user_id        uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    access_token   bytea NOT NULL,
    refresh_token  bytea NOT NULL,
    scopes         text[] NOT NULL DEFAULT '{}',
    expires_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL DEFAULT now()
);
INSERT INTO twitch_tokens (user_id, access_token, refresh_token, scopes, expires_at, updated_at)
SELECT user_id, access_token, refresh_token, scopes, expires_at, updated_at
FROM provider_tokens WHERE provider = 'twitch';
DROP TABLE provider_tokens;
DELETE FROM sign_in_identities WHERE provider = 'patreon';
ALTER TABLE sign_in_identities DROP CONSTRAINT sign_in_identities_provider_check;
ALTER TABLE sign_in_identities ADD CONSTRAINT sign_in_identities_provider_check
    CHECK (provider IN ('email','google','discord','twitch'));
