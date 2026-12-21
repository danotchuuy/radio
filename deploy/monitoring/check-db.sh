#!/usr/bin/env bash
# Application alerts read from the database. Read-only (every query is a
# SELECT inside a read-only transaction). Nagios-style: exit 0 OK, 1 WARNING,
# 2 CRITICAL, 3 UNKNOWN; one line on stdout with performance data.
#
#   check-db.sh stripe-webhooks    Stripe events received but not processed; failed webhook jobs
#   check-db.sh payouts            failed or stuck payouts, failed payout jobs, a month not closed
#   check-db.sh conversion-queue   upload conversion jobs waiting too long or piling up
#   check-db.sh jobs               any background job River gave up on in the last day
#
# Run them against the ACTIVE site's database (they also work on a standby,
# which sees the same rows). The database is reached with CHECK_PSQL, e.g.
#   CHECK_PSQL="docker exec -i radio-db psql -U radio -d radio"
#   CHECK_PSQL="kubectl -n radio exec -i radio-postgres-0 -c postgres -- psql -U radio -d radio"
# Default: plain `psql` with PGHOST/PGUSER/PGDATABASE/PGPASSWORD.
#
# Tunables (environment), with defaults:
#   WEBHOOK_STUCK_MINUTES=10        an event unprocessed for longer is a failure
#   WEBHOOK_KIND_PATTERN=billing_%   River job kinds of the billing jobs (SQL ILIKE)
#   PAYOUT_KIND_PATTERN=payouts_%    River job kinds of the payout run and transfers
#   PAYOUT_PENDING_HOURS=24         a payout still pending after this long is stuck
#   PAYOUT_DAY_OF_MONTH=5           same value as the application's setting
#   CONVERT_KIND_PATTERN=media_convert   River job kinds of upload conversion
#   CONVERT_WARN_JOBS=20  CONVERT_CRIT_JOBS=100      jobs waiting
#   CONVERT_WARN_MINUTES=15  CONVERT_CRIT_MINUTES=60 age of the oldest waiting job
#
# The kind patterns must match the job kinds the application registers; check
# them with:  SELECT kind, count(*) FROM river_job GROUP BY 1;
set -euo pipefail

CHECK_PSQL="${CHECK_PSQL:-psql}"
WEBHOOK_STUCK_MINUTES="${WEBHOOK_STUCK_MINUTES:-10}"
WEBHOOK_KIND_PATTERN="${WEBHOOK_KIND_PATTERN:-billing_%}"
PAYOUT_KIND_PATTERN="${PAYOUT_KIND_PATTERN:-payouts_%}"
PAYOUT_PENDING_HOURS="${PAYOUT_PENDING_HOURS:-24}"
PAYOUT_DAY_OF_MONTH="${PAYOUT_DAY_OF_MONTH:-5}"
CONVERT_KIND_PATTERN="${CONVERT_KIND_PATTERN:-media_convert}"
CONVERT_WARN_JOBS="${CONVERT_WARN_JOBS:-20}"
CONVERT_CRIT_JOBS="${CONVERT_CRIT_JOBS:-100}"
CONVERT_WARN_MINUTES="${CONVERT_WARN_MINUTES:-15}"
CONVERT_CRIT_MINUTES="${CONVERT_CRIT_MINUTES:-60}"

unknown() {
	echo "UNKNOWN: $*"
	exit 3
}

for n in "$WEBHOOK_STUCK_MINUTES" "$PAYOUT_PENDING_HOURS" "$PAYOUT_DAY_OF_MONTH" "$CONVERT_WARN_JOBS" "$CONVERT_CRIT_JOBS" "$CONVERT_WARN_MINUTES" "$CONVERT_CRIT_MINUTES"; do
	[[ "$n" =~ ^[0-9]+$ ]] || unknown "numeric settings must be whole numbers"
done
for p in "$WEBHOOK_KIND_PATTERN" "$PAYOUT_KIND_PATTERN" "$CONVERT_KIND_PATTERN"; do
	[[ "$p" =~ ^[A-Za-z0-9_.:%-]+$ ]] || unknown "kind patterns may hold letters, digits, _ . : - and % only"
done

read -r -a PSQL_A <<<"$CHECK_PSQL"
q() {
	printf 'BEGIN TRANSACTION READ ONLY;\n%s\nCOMMIT;\n' "$1" |
		"${PSQL_A[@]}" -XAtq -F '|' -v ON_ERROR_STOP=1 2>/dev/null
}

case "${1:-}" in
stripe-webhooks)
	row="$(q "SELECT
	  (SELECT count(*) FROM stripe_events WHERE processed_at IS NULL AND received_at < now() - interval '${WEBHOOK_STUCK_MINUTES} minutes'),
	  (SELECT coalesce(round(extract(epoch FROM now() - min(received_at)) / 60), 0) FROM stripe_events WHERE processed_at IS NULL),
	  (SELECT count(*) FROM river_job WHERE kind ILIKE '${WEBHOOK_KIND_PATTERN}' AND state = 'discarded' AND finalized_at > now() - interval '24 hours'),
	  (SELECT count(*) FROM river_job WHERE kind ILIKE '${WEBHOOK_KIND_PATTERN}' AND state = 'retryable'),
	  (SELECT coalesce(round(extract(epoch FROM now() - max(received_at)) / 3600), -1) FROM stripe_events);")" || unknown "cannot query the database"
	IFS='|' read -r stuck oldest_min discarded retrying last_event_hours <<<"$row"
	perf="unprocessed=${stuck} oldest_unprocessed_min=${oldest_min} discarded_24h=${discarded} retrying=${retrying} hours_since_last_event=${last_event_hours}"
	if ((stuck > 0 || discarded > 0)); then
		echo "CRITICAL: ${stuck} Stripe event(s) unprocessed for over ${WEBHOOK_STUCK_MINUTES} min (oldest ${oldest_min} min), ${discarded} webhook job(s) given up in 24h | $perf"
		exit 2
	fi
	if ((retrying > 0)); then
		echo "WARNING: ${retrying} webhook job(s) failing and being retried | $perf"
		exit 1
	fi
	echo "OK: no unprocessed Stripe events | $perf"
	;;
payouts)
	row="$(q "SELECT
	  (SELECT count(*) FROM payouts WHERE status = 'failed'),
	  (SELECT count(*) FROM payouts WHERE status = 'pending' AND created_at < now() - interval '${PAYOUT_PENDING_HOURS} hours'),
	  (SELECT count(*) FROM river_job WHERE kind ILIKE '${PAYOUT_KIND_PATTERN}' AND state = 'discarded' AND finalized_at > now() - interval '35 days'),
	  (SELECT count(*) FROM river_job WHERE kind ILIKE '${PAYOUT_KIND_PATTERN}' AND state = 'retryable'),
	  (SELECT (extract(day FROM now() AT TIME ZONE 'utc') > ${PAYOUT_DAY_OF_MONTH}
	           AND EXISTS (SELECT 1 FROM membership_charges WHERE month = (date_trunc('month', now() AT TIME ZONE 'utc') - interval '1 month')::date)
	           AND NOT EXISTS (SELECT 1 FROM monthly_closes WHERE month = (date_trunc('month', now() AT TIME ZONE 'utc') - interval '1 month')::date))::int);")" || unknown "cannot query the database"
	IFS='|' read -r failed stuck discarded retrying unclosed <<<"$row"
	perf="failed=${failed} pending_stuck=${stuck} jobs_discarded_35d=${discarded} jobs_retrying=${retrying} last_month_unclosed=${unclosed}"
	problems=()
	((failed == 0)) || problems+=("${failed} payout(s) failed")
	((stuck == 0)) || problems+=("${stuck} payout(s) pending for over ${PAYOUT_PENDING_HOURS}h")
	((discarded == 0)) || problems+=("${discarded} payout job(s) given up")
	((unclosed == 0)) || problems+=("last month is not closed although the payout day (${PAYOUT_DAY_OF_MONTH}) has passed")
	if ((${#problems[@]} > 0)); then
		IFS=';'
		echo "CRITICAL: ${problems[*]} | $perf"
		exit 2
	fi
	if ((retrying > 0)); then
		echo "WARNING: ${retrying} payout job(s) failing and being retried | $perf"
		exit 1
	fi
	echo "OK: no failed payouts or payout jobs | $perf"
	;;
conversion-queue)
	row="$(q "SELECT
	  (SELECT count(*) FROM river_job WHERE kind ILIKE '${CONVERT_KIND_PATTERN}' AND state IN ('available', 'retryable', 'pending')),
	  (SELECT coalesce(round(extract(epoch FROM now() - min(scheduled_at)) / 60), 0) FROM river_job WHERE kind ILIKE '${CONVERT_KIND_PATTERN}' AND state = 'available'),
	  (SELECT count(*) FROM river_job WHERE kind ILIKE '${CONVERT_KIND_PATTERN}' AND state = 'running'),
	  (SELECT count(*) FROM river_job WHERE kind ILIKE '${CONVERT_KIND_PATTERN}' AND state = 'discarded' AND finalized_at > now() - interval '24 hours'),
	  (SELECT count(*) FROM tracks WHERE status = 'processing'),
	  (SELECT count(*) FROM tracks WHERE status = 'failed');")" || unknown "cannot query the database"
	IFS='|' read -r waiting oldest_min running discarded processing failed_tracks <<<"$row"
	perf="waiting=${waiting};${CONVERT_WARN_JOBS};${CONVERT_CRIT_JOBS} oldest_waiting_min=${oldest_min};${CONVERT_WARN_MINUTES};${CONVERT_CRIT_MINUTES} running=${running} discarded_24h=${discarded} tracks_processing=${processing} tracks_failed=${failed_tracks}"
	if ((waiting >= CONVERT_CRIT_JOBS || oldest_min >= CONVERT_CRIT_MINUTES)); then
		echo "CRITICAL: conversion queue backing up: ${waiting} waiting, oldest ${oldest_min} min (is the worker running at the active site?) | $perf"
		exit 2
	fi
	if ((waiting >= CONVERT_WARN_JOBS || oldest_min >= CONVERT_WARN_MINUTES || discarded > 0)); then
		echo "WARNING: conversion queue: ${waiting} waiting, oldest ${oldest_min} min, ${discarded} given up in 24h | $perf"
		exit 1
	fi
	echo "OK: conversion queue: ${waiting} waiting, ${running} running | $perf"
	;;
jobs)
	row="$(q "SELECT
	  (SELECT count(*) FROM river_job WHERE state = 'discarded' AND finalized_at > now() - interval '24 hours'),
	  (SELECT coalesce(string_agg(DISTINCT kind, ','), '') FROM river_job WHERE state = 'discarded' AND finalized_at > now() - interval '24 hours'),
	  (SELECT count(*) FROM river_job WHERE state = 'retryable'),
	  (SELECT coalesce(round(extract(epoch FROM now() - min(scheduled_at)) / 60), 0) FROM river_job WHERE state = 'available');")" || unknown "cannot query the database"
	IFS='|' read -r discarded kinds retrying oldest_min <<<"$row"
	perf="discarded_24h=${discarded} retrying=${retrying} oldest_available_min=${oldest_min}"
	if ((discarded > 0)); then
		echo "CRITICAL: ${discarded} job(s) given up in 24h (${kinds}) | $perf"
		exit 2
	fi
	if ((retrying > 0 || oldest_min >= 30)); then
		echo "WARNING: ${retrying} job(s) retrying; oldest runnable job has waited ${oldest_min} min (no worker?) | $perf"
		exit 1
	fi
	echo "OK: no failed jobs | $perf"
	;;
-h | --help | "")
	sed -n '2,28p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
	[[ -n "${1:-}" ]] || exit 3
	;;
*) unknown "unknown check '$1' (stripe-webhooks, payouts, conversion-queue, jobs)" ;;
esac
