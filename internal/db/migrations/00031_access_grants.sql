-- +goose Up

-- Access an artist gives listeners whose support the site cannot check
-- (YouTube members, Kick subscribers and so on): to their music only, not
-- paid from memberships, like Twitch subscriber and Patreon access.

-- Codes an artist shares; a listener redeems one for access_days of access.
CREATE TABLE access_codes (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    artist_id   uuid NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    code        text NOT NULL UNIQUE,
    label       text NOT NULL DEFAULT '' CHECK (char_length(label) <= 60),
    max_uses    integer NOT NULL CHECK (max_uses BETWEEN 1 AND 1000),
    uses        integer NOT NULL DEFAULT 0,
    access_days integer NOT NULL CHECK (access_days BETWEEN 1 AND 365),
    expires_at  timestamptz NOT NULL, -- last moment it can be redeemed
    revoked_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX access_codes_artist ON access_codes (artist_id, created_at DESC);

-- A grant lets one listener play one artist's music until expires_at. A
-- manual grant names an email address (so granting never reveals whether an
-- account exists); a redeemed code names the account.
CREATE TABLE access_grants (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    artist_id  uuid NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
    email      text CHECK (email = lower(email)),
    user_id    uuid REFERENCES users(id) ON DELETE CASCADE,
    code_id    uuid REFERENCES access_codes(id) ON DELETE CASCADE,
    note       text NOT NULL DEFAULT '' CHECK (char_length(note) <= 60),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((email IS NULL) <> (user_id IS NULL))
);
CREATE INDEX access_grants_artist ON access_grants (artist_id, created_at DESC);
CREATE INDEX access_grants_user ON access_grants (user_id, artist_id) WHERE user_id IS NOT NULL;
CREATE INDEX access_grants_email ON access_grants (email, artist_id) WHERE email IS NOT NULL;
-- One redemption of a code per listener.
CREATE UNIQUE INDEX access_grants_code_user ON access_grants (code_id, user_id) WHERE code_id IS NOT NULL;

-- Failed code attempts, for the per-listener limit on guessing.
CREATE TABLE access_code_attempts (
    user_id      uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    attempted_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX access_code_attempts_user ON access_code_attempts (user_id, attempted_at);

ALTER TABLE play_sessions ADD COLUMN via_grant boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE play_sessions DROP COLUMN via_grant;
DROP TABLE access_code_attempts;
DROP TABLE access_grants;
DROP TABLE access_codes;
