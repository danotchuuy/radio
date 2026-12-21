# Monitoring

Every check prints one line and exits 0 (OK), 1 (WARNING), 2 (CRITICAL) or 3 (UNKNOWN), the
convention Nagios, Icinga, Uptime Kuma push monitors, Healthchecks-style wrappers and cron
mailers all understand. They are read-only. `checks.sql` has the same queries as plain SQL.

Database checks reach PostgreSQL through the command in `CHECK_PSQL`:

```
# Bristol (on the Docker host)
export CHECK_PSQL="docker exec -i radio-db psql -U radio -d radio"
# ranch
export CHECK_PSQL="kubectl -n radio exec -i radio-postgres-0 -c postgres -- psql -U radio -d radio"
```

| Alert in the design | Check | Run where, how often |
| --- | --- | --- |
| Health endpoint | `check-health.sh https://<site>/healthz` | From outside both sites (the existing uptime checks), every minute. Expects 200, `ok:true`, `active:true` |
| Two sites active | `check-health.sh https://<standby origin>/healthz --expect-down` | Same place. CRITICAL if the site that should be down answers as active |
| Replication lag | `../failover/check-replication.sh --role replica` against the standby, and `--role primary` against the primary | Every minute. The replica check catches a standby that stopped streaming even when the primary is idle; the primary check catches a missing standby, a slot that lost its WAL (`wal_status`), and byte lag |
| Failed Stripe webhooks | `check-db.sh stripe-webhooks` | Every 5 minutes, active site's database |
| Failed payout run | `check-db.sh payouts` | Hourly; it matters from `PAYOUT_DAY_OF_MONTH` onward |
| Conversion queue backing up | `check-db.sh conversion-queue` | Every 5 minutes |
| (extra) any job given up | `check-db.sh jobs` | Every 15 minutes |
| (extra) backup | exit status of `../backup/backup.sh` and `restore-test.sh` | Nightly / weekly |

## What each database check looks at

- **stripe-webhooks**: rows in `stripe_events` with `processed_at IS NULL` older than
  `WEBHOOK_STUCK_MINUTES` (CRITICAL); webhook jobs River gave up on (CRITICAL) or is retrying
  (WARNING). Stripe's own dashboard (Developers → Webhooks) shows deliveries that never
  reached the site at all; turn on Stripe's email for failing endpoints as the outside view.
- **payouts**: `payouts.status = 'failed'`; payouts pending for over a day; payout jobs given
  up; and last month having charges but no `monthly_closes` row once the payout day has
  passed (all CRITICAL); payout jobs being retried (WARNING).
- **conversion-queue**: conversion jobs waiting and the age of the oldest; WARNING at 20 jobs
  or 15 minutes, CRITICAL at 100 jobs or 60 minutes. The usual cause is no worker running at
  the active site.

## Job kinds

The job checks pick River jobs by `kind`: `WEBHOOK_KIND_PATTERN=billing_%` (reconcile, fee
backfill, receipts), `PAYOUT_KIND_PATTERN=payouts_%` (`payouts_run`, `payouts_notice`) and
`CONVERT_KIND_PATTERN=media_convert`. These match the kinds registered in the code when the
checks were written; if a job is renamed or added, list the kinds with query 5 in
`checks.sql` and adjust. The table-based parts (`stripe_events`, `payouts`,
`monthly_closes`, `tracks`) do not depend on them.

## Tested

Run against a throwaway PostgreSQL 17 with the application's first migration and River
v0.51.3's schema applied: each check returned OK on an empty database and CRITICAL after
inserting an unprocessed event, a failed payout, an unclosed month, old waiting conversion
jobs and a discarded job. The four checks also returned OK against a database migrated by
the built image itself. `check-health.sh` was run against a local stub. Not tested: wired
into the real monitoring system.
