-- +goose Up
-- Passwordless accounts: one verified email per account, signed in to by an
-- emailed one-time link or by Google / Discord.

ALTER TABLE sessions
    ADD COLUMN last_used_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN confirmed_at timestamptz;  -- last fresh email-link confirmation, for destructive actions

CREATE TABLE sign_in_identities (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id           uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider          text NOT NULL CHECK (provider IN ('email','google','discord')),
    provider_user_id  text NOT NULL,   -- for 'email' this is the address itself
    linked_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (provider, provider_user_id),
    UNIQUE (user_id, provider)
);

-- One-time emailed links. Only the hash of the token is stored.
CREATE TABLE sign_in_links (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    purpose     text NOT NULL DEFAULT 'sign_in'
                CHECK (purpose IN ('sign_in','confirm','email_change_old','email_change_new')),
    email       citext NOT NULL,           -- the address the link was sent to
    user_id     uuid REFERENCES users(id) ON DELETE CASCADE, -- null for a sign-in by a new address
    session_id  uuid REFERENCES sessions(id) ON DELETE CASCADE, -- the session a 'confirm' link refreshes
    payload     jsonb NOT NULL DEFAULT '{}', -- e.g. {"newEmail": "..."} or the pairing id of an email change
    token_hash  bytea NOT NULL UNIQUE,
    ip_hash     bytea,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    used_at     timestamptz
);
CREATE INDEX sign_in_links_email_idx ON sign_in_links(email, created_at);
CREATE INDEX sign_in_links_ip_idx ON sign_in_links(ip_hash, created_at);

-- Addresses that must not be mailed again (hard bounce or complaint from SES).
CREATE TABLE email_suppressions (
    email       citext PRIMARY KEY,
    reason      text NOT NULL CHECK (reason IN ('bounce','complaint')),
    details     jsonb NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- Every bounce and complaint notification, for the record.
CREATE TABLE email_events (
    id          bigserial PRIMARY KEY,
    email       citext NOT NULL,
    kind        text NOT NULL,            -- 'bounce', 'complaint', 'delivery'
    permanent   boolean NOT NULL DEFAULT false,
    message_id  text NOT NULL DEFAULT '',
    details     jsonb NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX email_events_email_idx ON email_events(email);

-- +goose Down
DROP TABLE email_events, email_suppressions, sign_in_links, sign_in_identities;
ALTER TABLE sessions DROP COLUMN confirmed_at, DROP COLUMN last_used_at;
