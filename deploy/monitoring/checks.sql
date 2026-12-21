-- The queries behind check-db.sh and check-replication.sh, for dashboards or
-- for wiring into a different monitoring system. All read-only.
-- River's table and columns (river_job: state, kind, queue, attempt,
-- max_attempts, scheduled_at, attempted_at, finalized_at, errors) were checked
-- against River v0.51.3's migrations; states are available, cancelled,
-- completed, discarded, pending, retryable, running, scheduled.
-- "discarded" means River gave up after max_attempts.

-- 1. Failed Stripe webhooks: events received but not processed.
SELECT id, type, received_at, now() - received_at AS waiting
FROM stripe_events
WHERE processed_at IS NULL AND received_at < now() - interval '10 minutes'
ORDER BY received_at;

-- 2. Failed payout run.
-- 2a. Transfers that failed, or are still pending a day later.
SELECT month, artist_id, amount_cents, status, failure_reason, created_at
FROM payouts
WHERE status = 'failed' OR (status = 'pending' AND created_at < now() - interval '24 hours')
ORDER BY created_at;
-- 2b. Last month has charges but is not closed although the payout day has passed
--     (replace 5 with PAYOUT_DAY_OF_MONTH).
SELECT extract(day FROM now() AT TIME ZONE 'utc') > 5
   AND EXISTS (SELECT 1 FROM membership_charges
               WHERE month = (date_trunc('month', now() AT TIME ZONE 'utc') - interval '1 month')::date)
   AND NOT EXISTS (SELECT 1 FROM monthly_closes
                   WHERE month = (date_trunc('month', now() AT TIME ZONE 'utc') - interval '1 month')::date)
       AS last_month_unclosed;
-- 2c. Payout jobs River gave up on or is retrying (adjust the pattern to the job kinds).
SELECT id, kind, state, attempt, max_attempts, finalized_at, errors[array_upper(errors, 1)] ->> 'error' AS last_error
FROM river_job
WHERE kind ILIKE 'payouts_%' AND state IN ('discarded', 'retryable')
ORDER BY id DESC;

-- 3. Conversion queue backing up.
SELECT count(*) FILTER (WHERE state IN ('available', 'retryable', 'pending')) AS waiting,
       count(*) FILTER (WHERE state = 'running')                              AS running,
       max(now() - scheduled_at) FILTER (WHERE state = 'available')           AS oldest_waiting
FROM river_job
WHERE kind ILIKE 'media_convert';
-- Tracks stuck in conversion, from the application's side.
SELECT status, count(*) FROM tracks WHERE status IN ('processing', 'failed') GROUP BY status;

-- 4. Any job River gave up on in the last day.
SELECT kind, count(*), max(finalized_at) AS latest
FROM river_job
WHERE state = 'discarded' AND finalized_at > now() - interval '24 hours'
GROUP BY kind;

-- 5. Job kinds present (use this to set the *_KIND_PATTERN settings).
SELECT kind, queue, state, count(*) FROM river_job GROUP BY 1, 2, 3 ORDER BY 1, 3;

-- 6. Replication, on the primary: attached standbys and their slots.
SELECT application_name, state, pg_wal_lsn_diff(pg_current_wal_lsn(), replay_lsn) AS bytes_behind
FROM pg_stat_replication;
SELECT slot_name, active, wal_status, pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn) AS retained_bytes
FROM pg_replication_slots;
-- Replication, on the standby.
SELECT pg_is_in_recovery() AS is_standby,
       (SELECT status FROM pg_stat_wal_receiver) AS receiver,
       (SELECT now() - last_msg_receipt_time FROM pg_stat_wal_receiver) AS since_last_contact,
       now() - pg_last_xact_replay_timestamp() AS since_last_replayed_change;
