-- Close ---------------------------------------------------------------------

-- name: IsMonthClosed :one
SELECT EXISTS (SELECT 1 FROM monthly_closes WHERE month = $1);

-- name: InsertClose :exec
INSERT INTO monthly_closes (month, closed_at, summary) VALUES ($1, $2, $3);

-- name: ListCloses :many
SELECT month, closed_at, summary FROM monthly_closes
ORDER BY month DESC
LIMIT $1 OFFSET $2;

-- name: ChargesToAllocate :many
-- The closing month's own charges, plus late ones: charges recorded for some
-- other month after that month had already closed.
SELECT c.id, c.user_id, c.month, c.amount_cents, c.processing_fee_cents, c.processing_fee_estimated,
       c.refunded_cents, c.disputed
FROM membership_charges c
WHERE c.allocated_in_month IS NULL
  AND (c.month = sqlc.arg(month)
       OR EXISTS (SELECT 1 FROM monthly_closes mc WHERE mc.month = c.month))
ORDER BY c.month, c.id
FOR UPDATE OF c;

-- name: MarkChargesAllocated :exec
UPDATE membership_charges
SET allocated_in_month = sqlc.arg(month)
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND allocated_in_month IS NULL;

-- name: MarkChargesReversed :exec
UPDATE membership_charges
SET reversed_in_month = sqlc.arg(month)
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND reversed_in_month IS NULL;

-- name: MonthListening :many
SELECT user_id, artist_id, SUM(credited_seconds)::bigint AS seconds
FROM play_sessions
WHERE started_at >= sqlc.arg(month_start)::timestamptz
  AND started_at < sqlc.arg(month_end)::timestamptz
  AND credited_seconds > 0
GROUP BY user_id, artist_id
ORDER BY user_id, artist_id;

-- name: InsertAllocations :copyfrom
INSERT INTO monthly_allocations (month, user_id, artist_id, charge_id, kind, seconds, amount_cents, status)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- Reversals -----------------------------------------------------------------

-- name: ReversalCandidates :many
SELECT c.id
FROM membership_charges c
WHERE c.allocated_in_month IS NOT NULL
  AND c.allocated_in_month <> sqlc.arg(month)
  AND c.reversed_in_month IS NULL
  AND (c.disputed OR c.refunded_cents >= c.amount_cents)
ORDER BY c.id
FOR UPDATE OF c;

-- name: ChargeTotalsForReversal :many
SELECT charge_id, user_id, artist_id, SUM(amount_cents)::bigint AS amount_cents
FROM monthly_allocations
WHERE charge_id = ANY(sqlc.arg(charge_ids)::uuid[])
  AND kind IN ('listening', 'inactive_split', 'returned')
  AND status IN ('final', 'released')
GROUP BY charge_id, user_id, artist_id
ORDER BY charge_id, artist_id;

-- name: VoidHeldForCharges :one
WITH voided AS (
    UPDATE monthly_allocations SET status = 'returned'
    WHERE charge_id = ANY(sqlc.arg(charge_ids)::uuid[]) AND status = 'held'
    RETURNING amount_cents
)
SELECT COUNT(*)::bigint AS rows, COALESCE(SUM(amount_cents), 0)::bigint AS amount_cents FROM voided;

-- Fraud review --------------------------------------------------------------

-- name: MonthListeningAllocations :many
-- Late charges are left out: their split came from another month's listening.
SELECT ma.id, ma.user_id, ma.artist_id, ma.amount_cents
FROM monthly_allocations ma
JOIN membership_charges c ON c.id = ma.charge_id
WHERE ma.month = $1 AND c.month = ma.month
  AND ma.kind = 'listening' AND ma.status = 'final' AND ma.amount_cents > 0
ORDER BY ma.id;

-- name: MonthIncomeByArtist :many
SELECT artist_id, SUM(amount_cents)::bigint AS amount_cents
FROM monthly_allocations
WHERE month = $1 AND kind IN ('listening', 'inactive_split')
GROUP BY artist_id;

-- name: MonthAddressListening :many
SELECT ip_hash, artist_id, user_id
FROM play_sessions
WHERE started_at >= sqlc.arg(month_start)::timestamptz
  AND started_at < sqlc.arg(month_end)::timestamptz
  AND credited_seconds > 0
  AND ip_hash IS NOT NULL
GROUP BY ip_hash, artist_id, user_id
ORDER BY ip_hash, artist_id, user_id;

-- name: UsersCreatedSince :many
SELECT id FROM users
WHERE created_at >= sqlc.arg(since)::timestamptz AND id = ANY(sqlc.arg(ids)::uuid[]);

-- name: HoldAllocations :execrows
UPDATE monthly_allocations SET status = 'held'
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND status = 'final';

-- name: InsertFlag :one
INSERT INTO fraud_flags (month, user_id, artist_id, reason, details)
VALUES ($1, $2, $3, $4, $5)
RETURNING id;

-- Flag resolution -----------------------------------------------------------

-- name: GetFlagForUpdate :one
SELECT id, month, user_id, artist_id, reason, details, status
FROM fraud_flags WHERE id = $1 FOR UPDATE;

-- name: ReleaseHeld :one
-- An allocation named by another flag that is still open stays held.
WITH released AS (
    UPDATE monthly_allocations ma SET status = 'released'
    WHERE ma.id = ANY(sqlc.arg(ids)::uuid[]) AND ma.status = 'held'
      AND NOT EXISTS (
          SELECT 1 FROM fraud_flags f
          WHERE f.status = 'open' AND f.id <> sqlc.arg(flag_id)
            AND f.details -> 'allocation_ids' ? ma.id::text)
    RETURNING ma.amount_cents
)
SELECT COUNT(*)::bigint AS rows, COALESCE(SUM(amount_cents), 0)::bigint AS amount_cents FROM released;

-- name: ReturnHeld :many
UPDATE monthly_allocations SET status = 'returned'
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND status = 'held'
RETURNING id, month, user_id, artist_id, charge_id, amount_cents;

-- name: ReturnedRowExists :one
SELECT EXISTS (
    SELECT 1 FROM monthly_allocations
    WHERE month = $1 AND charge_id = $2 AND kind = 'returned');

-- name: ChargeOtherListening :many
SELECT artist_id, seconds
FROM monthly_allocations
WHERE month = sqlc.arg(month) AND charge_id = sqlc.arg(charge_id) AND kind = 'listening'
  AND status IN ('final', 'released')
  AND artist_id <> sqlc.arg(artist_id)
  AND seconds > 0
ORDER BY artist_id;

-- name: ResolveFlag :exec
UPDATE fraud_flags
SET status = sqlc.arg(status), reviewed_by = sqlc.arg(reviewed_by), reviewed_at = sqlc.arg(reviewed_at),
    details = details || sqlc.arg(resolution)::jsonb
WHERE id = sqlc.arg(id);

-- name: GetFlag :one
SELECT f.id, f.month, f.user_id, f.reason, f.details, f.status, f.created_at,
       a.id AS artist_id, a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key
FROM fraud_flags f
LEFT JOIN artists a ON a.id = f.artist_id
WHERE f.id = $1;

-- name: ListFlags :many
SELECT f.id, f.month, f.user_id, f.reason, f.details, f.status, f.created_at,
       a.id AS artist_id, a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key
FROM fraud_flags f
LEFT JOIN artists a ON a.id = f.artist_id
WHERE (sqlc.arg(status)::text = '' OR f.status = sqlc.arg(status)::text)
ORDER BY f.created_at DESC, f.id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- Payouts -------------------------------------------------------------------

-- name: PayableArtists :many
-- Artists who may be paid, with what they are owed: allocations that are final
-- or released, less payouts already paid or in flight.
SELECT a.id, a.stripe_account_id,
       (COALESCE((SELECT SUM(ma.amount_cents) FROM monthly_allocations ma
                  WHERE ma.artist_id = a.id AND ma.status IN ('final', 'released')), 0)
      - COALESCE((SELECT SUM(p.amount_cents) FROM payouts p
                  WHERE p.artist_id = a.id AND p.status IN ('paid', 'pending')), 0))::bigint AS balance_cents
FROM artists a
WHERE a.payouts_enabled AND NOT a.payouts_paused AND a.suspended_at IS NULL
  AND a.stripe_account_id IS NOT NULL AND a.stripe_account_id <> ''
  AND NOT EXISTS (SELECT 1 FROM payouts p WHERE p.artist_id = a.id AND p.month = sqlc.arg(month))
ORDER BY a.id;

-- name: ArtistBalance :one
SELECT (COALESCE((SELECT SUM(ma.amount_cents) FROM monthly_allocations ma
                  WHERE ma.artist_id = sqlc.arg(artist_id) AND ma.status IN ('final', 'released')), 0)
      - COALESCE((SELECT SUM(p.amount_cents) FROM payouts p
                  WHERE p.artist_id = sqlc.arg(artist_id) AND p.status IN ('paid', 'pending')), 0))::bigint AS balance_cents;

-- name: InsertPayout :one
INSERT INTO payouts (month, artist_id, amount_cents, status, idempotency_key, created_at)
VALUES ($1, $2, $3, 'pending', $4, $5)
ON CONFLICT (month, artist_id) DO NOTHING
RETURNING id;

-- name: OpenPayouts :many
SELECT p.id, p.month, p.artist_id, p.amount_cents, p.status, p.idempotency_key, p.created_at,
       a.stripe_account_id, a.payouts_enabled, a.payouts_paused, a.suspended_at
FROM payouts p
JOIN artists a ON a.id = p.artist_id
WHERE p.status = sqlc.arg(status) AND p.month <= sqlc.arg(month)
ORDER BY p.month, p.artist_id;

-- name: ReclaimFailedPayout :execrows
UPDATE payouts SET status = 'pending', failure_reason = NULL
WHERE id = $1 AND status = 'failed';

-- name: MarkPayoutPaid :execrows
UPDATE payouts SET status = 'paid', stripe_transfer_id = sqlc.arg(transfer_id), paid_at = sqlc.arg(paid_at),
    failure_reason = NULL
WHERE id = sqlc.arg(id) AND status = 'pending';

-- name: MarkPayoutFailed :execrows
UPDATE payouts SET status = 'failed', failure_reason = sqlc.arg(reason)
WHERE id = sqlc.arg(id) AND status = 'pending';

-- name: FlagPayoutForReview :execrows
-- A pending payout too old to retry safely. The note marks it as raised once.
UPDATE payouts SET failure_reason = sqlc.arg(note)
WHERE id = sqlc.arg(id) AND status = 'pending' AND failure_reason IS NULL;

-- name: GetPayoutForUpdate :one
SELECT id, month, artist_id, amount_cents, status, idempotency_key, stripe_transfer_id, paid_at
FROM payouts WHERE id = $1 FOR UPDATE;

-- name: ListArtistPayouts :many
SELECT id, month, amount_cents, status, paid_at
FROM payouts
WHERE artist_id = $1
ORDER BY month DESC, id
LIMIT $2 OFFSET $3;

-- Reports -------------------------------------------------------------------

-- name: LatestClosedMonth :one
SELECT month FROM monthly_closes ORDER BY month DESC LIMIT 1;

-- name: MemberMonthCharges :one
-- What the member paid in the month and kept paying: reversed charges are left out.
SELECT COALESCE(SUM(amount_cents - refunded_cents), 0)::bigint AS fee_cents,
       COALESCE(SUM(LEAST(processing_fee_cents, amount_cents - refunded_cents)), 0)::bigint AS processing_cents
FROM membership_charges
WHERE user_id = sqlc.arg(user_id) AND month = sqlc.arg(month)
  AND reversed_in_month IS NULL AND NOT disputed AND refunded_cents < amount_cents
  AND (allocated_in_month IS NOT NULL OR NOT sqlc.arg(allocated_only)::boolean);

-- name: MemberMonthAllocations :many
SELECT a.id, a.slug, a.name, a.image_key,
       SUM(ma.seconds)::bigint AS total_seconds, SUM(ma.amount_cents)::bigint AS total_cents
FROM monthly_allocations ma
JOIN artists a ON a.id = ma.artist_id
JOIN membership_charges c ON c.id = ma.charge_id
WHERE ma.user_id = sqlc.arg(user_id) AND c.month = sqlc.arg(month)
  AND ma.kind IN ('listening', 'inactive_split', 'returned')
  AND ma.status <> 'returned'
  AND c.reversed_in_month IS NULL
GROUP BY a.id
ORDER BY total_cents DESC, total_seconds DESC, a.id;

-- name: MemberLiveListening :many
SELECT a.id, a.slug, a.name, a.image_key, SUM(ps.credited_seconds)::bigint AS total_seconds
FROM play_sessions ps
JOIN artists a ON a.id = ps.artist_id
WHERE ps.user_id = sqlc.arg(user_id)
  AND ps.started_at >= sqlc.arg(month_start)::timestamptz
  AND ps.started_at < sqlc.arg(month_end)::timestamptz
  AND ps.credited_seconds > 0
GROUP BY a.id
ORDER BY total_seconds DESC, a.id;

-- name: ArtistMonthListening :one
SELECT COUNT(*)::bigint AS plays, COUNT(DISTINCT user_id)::bigint AS listeners,
       COALESCE(SUM(credited_seconds), 0)::bigint AS seconds
FROM play_sessions
WHERE artist_id = sqlc.arg(artist_id)
  AND started_at >= sqlc.arg(month_start)::timestamptz
  AND started_at < sqlc.arg(month_end)::timestamptz
  AND credited_seconds > 0;

-- Plays of 30 seconds or more by listeners let in by a Twitch subscription.
-- They are not paid from memberships, so they are counted on their own.
-- name: ArtistMonthSubscriberPlays :one
SELECT COUNT(*)::bigint FROM play_sessions
WHERE artist_id = sqlc.arg(artist_id)
  AND started_at >= sqlc.arg(month_start)::timestamptz
  AND started_at < sqlc.arg(month_end)::timestamptz
  AND via_twitch AND seconds_listened >= 30;

-- name: ArtistMonthPatronPlays :one
SELECT COUNT(*)::bigint FROM play_sessions
WHERE artist_id = sqlc.arg(artist_id)
  AND started_at >= sqlc.arg(month_start)::timestamptz
  AND started_at < sqlc.arg(month_end)::timestamptz
  AND via_patreon AND seconds_listened >= 30;

-- name: ArtistMonthInvitedPlays :one
SELECT COUNT(*)::bigint FROM play_sessions
WHERE artist_id = sqlc.arg(artist_id)
  AND started_at >= sqlc.arg(month_start)::timestamptz
  AND started_at < sqlc.arg(month_end)::timestamptz
  AND via_grant AND seconds_listened >= 30;

-- name: ArtistMonthTracks :many
SELECT t.id, t.title, COUNT(*)::bigint AS plays, SUM(ps.credited_seconds)::bigint AS total_seconds
FROM play_sessions ps
JOIN tracks t ON t.id = ps.track_id
WHERE ps.artist_id = sqlc.arg(artist_id)
  AND ps.started_at >= sqlc.arg(month_start)::timestamptz
  AND ps.started_at < sqlc.arg(month_end)::timestamptz
  AND ps.credited_seconds > 0
GROUP BY t.id
ORDER BY total_seconds DESC, t.id;

-- name: ArtistMonthMoney :one
SELECT COALESCE(SUM(amount_cents) FILTER (WHERE status IN ('final', 'released')), 0)::bigint AS earned_cents,
       COALESCE(SUM(amount_cents) FILTER (WHERE status = 'held'), 0)::bigint AS held_cents
FROM monthly_allocations
WHERE artist_id = $1 AND month = $2;

-- name: ArtistHistory :many
SELECT mc.month,
       COALESCE((SELECT SUM(ma.amount_cents) FROM monthly_allocations ma
                 WHERE ma.artist_id = sqlc.arg(artist_id) AND ma.month = mc.month
                   AND ma.status IN ('final', 'released')), 0)::bigint AS earned_cents,
       (SELECT COUNT(DISTINCT ps.user_id) FROM play_sessions ps
        WHERE ps.artist_id = sqlc.arg(artist_id) AND ps.credited_seconds > 0
          AND ps.started_at >= (mc.month::timestamp AT TIME ZONE 'UTC')
          AND ps.started_at < ((mc.month + interval '1 month') AT TIME ZONE 'UTC'))::bigint AS listeners
FROM monthly_closes mc
ORDER BY mc.month DESC
LIMIT 12;

-- name: ListAdminPayouts :many
SELECT p.id, p.month, p.amount_cents, p.status, p.paid_at, p.failure_reason, p.stripe_transfer_id, p.created_at,
       a.id AS artist_id, a.slug AS artist_slug, a.name AS artist_name, a.image_key AS artist_image_key
FROM payouts p
JOIN artists a ON a.id = p.artist_id
WHERE (sqlc.arg(status)::text = '' OR p.status = sqlc.arg(status)::text)
  AND (sqlc.narg(month)::date IS NULL OR p.month = sqlc.narg(month)::date)
ORDER BY p.created_at DESC, p.id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- For the admin review page.
-- name: CountOpenFlags :one
SELECT count(*) FROM fraud_flags WHERE status = 'open';

-- name: CountStalePayouts :one
SELECT count(*) FROM payouts WHERE status = 'pending' AND created_at < sqlc.arg(before)::timestamptz;
