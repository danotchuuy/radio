# Backups

The ranch replica is the continuous off-site copy. These scripts add the nightly dump for
point-in-time recovery, and the restore test the design asks for before launch.

- `backup.sh`: `pg_dump` (custom format) of the live primary into `BACKUP_DIR`, with a
  `.manifest` holding the row count and `amount_cents` total of `monthly_allocations`,
  `payouts` and `membership_charges`, read in the same snapshot as the dump, plus the dump's
  SHA-256. Then hands both files to `BACKUP_UPLOAD_CMD` (your existing backup target) and
  prunes local copies older than `BACKUP_RETENTION_DAYS`.
- `restore-test.sh`: restores the newest dump (or `--dump FILE`) into a scratch database
  `radio_restore_test_<timestamp>` on a scratch server, checks the three ledger tables exist
  and match the manifest, and drops the scratch database. Exit 1 means the backup cannot be
  trusted.

Settings: copy `backup.env.example` to `backup.env`.

```
# nightly, on the Bristol Docker host (cron)
15 3 * * *  /opt/radio/deploy/backup/backup.sh --env-file /opt/radio/deploy/backup/backup.env
# weekly restore test against a scratch PostgreSQL 17 container
30 4 * * 0  /opt/radio/deploy/backup/restore-test.sh --env-file /opt/radio/deploy/backup/backup.env
```

Alert on a non-zero exit of either, and on the newest dump being older than 36 hours.

After a failover, run the backup against the ranch (`BACKUP_PSQL="kubectl -n radio exec -i
radio-postgres-0 -c postgres -- psql -U radio -d radio"`, same for `pg_dump`) until Bristol
is back: it must run against whichever database is the primary.

To restore for real: create an empty database, `pg_restore --no-owner -d <db> <file>`, then
start the application (migrations bring the schema forward if the dump is older).

**Tested** against throwaway PostgreSQL 17 containers: a backup, a successful restore test,
and a restore test that fails on a tampered manifest. **Not tested**: `BACKUP_UPLOAD_CMD`
against the real backup target, and running from cron.
