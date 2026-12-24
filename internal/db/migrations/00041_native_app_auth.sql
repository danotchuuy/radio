-- +goose Up
-- Native apps: a sign-in finished in the system's auth sheet is handed to the
-- app as a one-time code, which the app exchanges (with its PKCE verifier)
-- for a session token. Only the code's sha256 is stored.
CREATE TABLE app_auth_codes (
    code_hash       bytea PRIMARY KEY,
    user_id         uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_challenge  text NOT NULL,          -- S256 PKCE challenge from the start request
    created_at      timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL
);
CREATE INDEX app_auth_codes_expires_idx ON app_auth_codes(expires_at);

-- A session made for an app carries the device name the app sent.
ALTER TABLE sessions ADD COLUMN device_name text NOT NULL DEFAULT '';

-- An emailed link asked for by an app also carries a short code, typed into
-- the app. The code is kept as an HMAC, lives shorter than the link, and is
-- dropped after a few wrong tries.
ALTER TABLE sign_in_links
    ADD COLUMN code_hash       bytea,
    ADD COLUMN code_expires_at timestamptz,
    ADD COLUMN code_attempts   integer NOT NULL DEFAULT 0;
CREATE INDEX sign_in_links_code_idx ON sign_in_links(email, purpose) WHERE code_hash IS NOT NULL AND used_at IS NULL;

-- Sign in with Apple. Its tokens are kept (sealed) so they can be revoked
-- when the account is deleted or Apple is unlinked; client_id is the Services
-- ID or bundle ID they were issued to, which revocation must name.
ALTER TABLE sign_in_identities DROP CONSTRAINT sign_in_identities_provider_check;
ALTER TABLE sign_in_identities ADD CONSTRAINT sign_in_identities_provider_check
    CHECK (provider IN ('email','google','discord','twitch','patreon','apple'));
ALTER TABLE provider_tokens DROP CONSTRAINT provider_tokens_provider_check;
ALTER TABLE provider_tokens ADD CONSTRAINT provider_tokens_provider_check
    CHECK (provider IN ('twitch','patreon','apple'));
ALTER TABLE provider_tokens ADD COLUMN client_id text NOT NULL DEFAULT '';

-- +goose Down
DELETE FROM provider_tokens WHERE provider = 'apple';
ALTER TABLE provider_tokens DROP COLUMN client_id;
ALTER TABLE provider_tokens DROP CONSTRAINT provider_tokens_provider_check;
ALTER TABLE provider_tokens ADD CONSTRAINT provider_tokens_provider_check
    CHECK (provider IN ('twitch','patreon'));
DELETE FROM sign_in_identities WHERE provider = 'apple';
ALTER TABLE sign_in_identities DROP CONSTRAINT sign_in_identities_provider_check;
ALTER TABLE sign_in_identities ADD CONSTRAINT sign_in_identities_provider_check
    CHECK (provider IN ('email','google','discord','twitch','patreon'));
DROP INDEX sign_in_links_code_idx;
ALTER TABLE sign_in_links DROP COLUMN code_hash, DROP COLUMN code_expires_at, DROP COLUMN code_attempts;
ALTER TABLE sessions DROP COLUMN device_name;
DROP TABLE app_auth_codes;
