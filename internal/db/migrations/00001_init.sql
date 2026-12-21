-- +goose Up
CREATE EXTENSION IF NOT EXISTS citext;

-- Accounts ------------------------------------------------------------------
CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email         citext NOT NULL UNIQUE,
    display_name  text NOT NULL DEFAULT '',
    is_admin      boolean NOT NULL DEFAULT false,
    created_at    timestamptz NOT NULL DEFAULT now(),
    deleted_at    timestamptz
);

CREATE TABLE sessions (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    token_hash  bytea NOT NULL UNIQUE,          -- sha256 of the cookie value
    user_id     uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    user_agent  text NOT NULL DEFAULT '',
    ip_hash     bytea,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL
);
CREATE INDEX sessions_user_id_idx ON sessions(user_id);

-- One user can be both listener and artist: an artist row marks the artist role.
CREATE TABLE artists (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id            uuid NOT NULL UNIQUE REFERENCES users(id),
    slug               citext NOT NULL UNIQUE,
    name               text NOT NULL,
    bio                text NOT NULL DEFAULT '',
    links              jsonb NOT NULL DEFAULT '[]',
    image_key          text,
    terms_version      text,
    terms_accepted_at  timestamptz,
    stripe_account_id  text UNIQUE,
    payouts_enabled    boolean NOT NULL DEFAULT false, -- Stripe verification complete
    payouts_paused     boolean NOT NULL DEFAULT false, -- set by abuse / chargeback rules
    strikes            integer NOT NULL DEFAULT 0,     -- repeat-infringer counter
    suspended_at       timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now()
);

-- Catalog -------------------------------------------------------------------
CREATE TABLE releases (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    artist_id     uuid NOT NULL REFERENCES artists(id),
    title         text NOT NULL,
    kind          text NOT NULL DEFAULT 'single' CHECK (kind IN ('album','ep','single')),
    artwork_key   text,
    release_date  date,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX releases_artist_id_idx ON releases(artist_id);

CREATE TABLE tracks (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    artist_id     uuid NOT NULL REFERENCES artists(id),
    release_id    uuid REFERENCES releases(id),
    title         text NOT NULL,
    position      integer NOT NULL DEFAULT 1,
    duration_ms   integer NOT NULL DEFAULT 0,
    credits       jsonb NOT NULL DEFAULT '[]',
    status        text NOT NULL DEFAULT 'pending_upload'
                  CHECK (status IN ('pending_upload','processing','live','failed','taken_down')),
    original_key  text,   -- private R2 key of the uploaded master
    hls_prefix    text,   -- R2 prefix holding playlist + encrypted segments
    preview_key   text,   -- R2 key of the public 30-second preview clip
    enc_key       bytea,  -- per-track AES-128 key for the HLS segments
    created_at    timestamptz NOT NULL DEFAULT now(),
    published_at  timestamptz
);
CREATE INDEX tracks_artist_id_idx ON tracks(artist_id);
CREATE INDEX tracks_release_id_idx ON tracks(release_id);

-- Billing -------------------------------------------------------------------
-- Rows here change only in response to Stripe webhooks (or the reconcile job).
CREATE TABLE memberships (
    id                      uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id                 uuid NOT NULL UNIQUE REFERENCES users(id),
    stripe_customer_id      text NOT NULL UNIQUE,
    stripe_subscription_id  text UNIQUE,
    status                  text NOT NULL DEFAULT 'incomplete'
                            CHECK (status IN ('incomplete','active','past_due','canceled')),
    current_period_start    timestamptz,
    current_period_end      timestamptz,
    grace_until             timestamptz,   -- streaming allowed until here while past_due
    cancel_at_period_end    boolean NOT NULL DEFAULT false,
    updated_at              timestamptz NOT NULL DEFAULT now()
);

-- One row per successful membership charge. The payout run allocates each row once.
CREATE TABLE membership_charges (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id               uuid NOT NULL REFERENCES users(id),
    stripe_invoice_id     text NOT NULL UNIQUE,
    stripe_charge_id      text,
    amount_cents          bigint NOT NULL,          -- what the member paid, excluding tax
    processing_fee_cents  bigint NOT NULL DEFAULT 0, -- Stripe's fee for this charge
    charged_at            timestamptz NOT NULL,
    month                 date NOT NULL,            -- first day of the UTC month charged
    refunded_cents        bigint NOT NULL DEFAULT 0,
    refunded_at           timestamptz,
    disputed              boolean NOT NULL DEFAULT false,
    reversed_in_month     date                      -- month whose run wrote the reversal
);
CREATE INDEX membership_charges_month_idx ON membership_charges(month);
CREATE INDEX membership_charges_user_idx ON membership_charges(user_id);

CREATE TABLE stripe_events (
    id            text PRIMARY KEY,   -- Stripe event id; makes webhooks idempotent
    type          text NOT NULL,
    received_at   timestamptz NOT NULL DEFAULT now(),
    processed_at  timestamptz
);

-- Listening -----------------------------------------------------------------
-- Written by the server from player heartbeats, never from a browser-reported total.
CREATE TABLE play_sessions (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id            uuid NOT NULL REFERENCES users(id),
    track_id           uuid NOT NULL REFERENCES tracks(id),
    artist_id          uuid NOT NULL REFERENCES artists(id),
    started_at         timestamptz NOT NULL DEFAULT now(),
    last_heartbeat_at  timestamptz NOT NULL DEFAULT now(),
    seconds_listened   integer NOT NULL DEFAULT 0,
    credited_seconds   integer NOT NULL DEFAULT 0,  -- after 30s minimum, daily cap, repeat limit
    device             text NOT NULL DEFAULT '',
    ip_hash            bytea
);
CREATE INDEX play_sessions_user_started_idx ON play_sessions(user_id, started_at);
CREATE INDEX play_sessions_artist_started_idx ON play_sessions(artist_id, started_at);
CREATE INDEX play_sessions_track_idx ON play_sessions(track_id);

-- Ledger --------------------------------------------------------------------
CREATE TABLE monthly_closes (
    month      date PRIMARY KEY,       -- first day of the UTC month
    closed_at  timestamptz NOT NULL DEFAULT now(),
    summary    jsonb NOT NULL DEFAULT '{}'
);

-- Never edited after the month closes, except status moving held -> released/returned.
CREATE TABLE monthly_allocations (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    month         date NOT NULL,
    user_id       uuid NOT NULL REFERENCES users(id),
    artist_id     uuid NOT NULL REFERENCES artists(id),
    charge_id     uuid NOT NULL REFERENCES membership_charges(id),
    kind          text NOT NULL CHECK (kind IN ('listening','inactive_split','reversal','returned')),
    seconds       bigint NOT NULL DEFAULT 0,
    amount_cents  bigint NOT NULL,    -- negative for reversals
    status        text NOT NULL DEFAULT 'final' CHECK (status IN ('final','held','released','returned')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (month, charge_id, artist_id, kind)
);
CREATE INDEX monthly_allocations_artist_idx ON monthly_allocations(artist_id, month);
CREATE INDEX monthly_allocations_user_idx ON monthly_allocations(user_id, month);

CREATE TABLE payouts (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    month               date NOT NULL,
    artist_id           uuid NOT NULL REFERENCES artists(id),
    amount_cents        bigint NOT NULL,
    status              text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','paid','failed')),
    idempotency_key     text NOT NULL UNIQUE,
    stripe_transfer_id  text,
    failure_reason      text,
    created_at          timestamptz NOT NULL DEFAULT now(),
    paid_at             timestamptz,
    UNIQUE (month, artist_id)
);

CREATE TABLE fraud_flags (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    month        date NOT NULL,
    user_id      uuid REFERENCES users(id),
    artist_id    uuid REFERENCES artists(id),
    reason       text NOT NULL,
    details      jsonb NOT NULL DEFAULT '{}',
    status       text NOT NULL DEFAULT 'open' CHECK (status IN ('open','cleared','confirmed')),
    reviewed_by  uuid REFERENCES users(id),
    reviewed_at  timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX fraud_flags_status_idx ON fraud_flags(status, month);

-- Moderation ----------------------------------------------------------------
CREATE TABLE takedowns (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    track_id           uuid NOT NULL REFERENCES tracks(id),
    claimant_name      text NOT NULL,
    claimant_email     text NOT NULL,
    notice_text        text NOT NULL,
    received_at        timestamptz NOT NULL DEFAULT now(),
    status             text NOT NULL DEFAULT 'received'
                       CHECK (status IN ('received','removed','rejected','counter_noticed','restored')),
    action_note        text NOT NULL DEFAULT '',
    action_at          timestamptz,
    action_by          uuid REFERENCES users(id),
    counter_notice     text,
    counter_notice_at  timestamptz
);
CREATE INDEX takedowns_track_idx ON takedowns(track_id);

CREATE TABLE audit_entries (
    id             bigserial PRIMARY KEY,
    actor_user_id  uuid REFERENCES users(id),
    actor          text NOT NULL,      -- 'user', 'system', 'stripe', 'payout-run', ...
    action         text NOT NULL,
    subject_type   text NOT NULL DEFAULT '',
    subject_id     text NOT NULL DEFAULT '',
    details        jsonb NOT NULL DEFAULT '{}',
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_entries_subject_idx ON audit_entries(subject_type, subject_id);

-- +goose Down
DROP TABLE audit_entries, takedowns, fraud_flags, payouts, monthly_allocations, monthly_closes,
    play_sessions, stripe_events, membership_charges, memberships, tracks, releases, artists,
    sessions, users;
