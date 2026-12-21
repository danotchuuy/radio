#!/usr/bin/env bash
# Nightly database dump with a ledger manifest.
#
#   backup.sh [--env-file PATH] [--dry-run]
#
# Writes to BACKUP_DIR:
#   radio-<UTC timestamp>.dump       pg_dump custom format (restore with pg_restore)
#   radio-<UTC timestamp>.manifest   row count and amount total of each ledger
#                                    table, taken in the SAME snapshot as the
#                                    dump, plus the dump's SHA-256
# then hands both files to BACKUP_UPLOAD_CMD (the existing backup target), and
# deletes local dumps older than BACKUP_RETENTION_DAYS.
#
# Run it against the primary (a standby cannot export a snapshot).
# restore-test.sh proves a dump restores and matches its manifest.
#
# Settings (environment or --env-file; see backup.env.example):
#   BACKUP_DIR              where dumps are written (required)
#   BACKUP_PSQL             command for psql on the live database   (default: psql)
#   BACKUP_PG_DUMP          command for pg_dump on the same server  (default: pg_dump)
#   BACKUP_UPLOAD_CMD       optional; run once per file, "{}" replaced by its path
#   BACKUP_RETENTION_DAYS   delete local radio-*.dump/.manifest older than this (0 = keep all)
#   LEDGER_TABLES           tables recorded in the manifest
set -euo pipefail

ENV_FILE=""
DRY_RUN=0
while [[ $# -gt 0 ]]; do
	case "$1" in
	--env-file) ENV_FILE="${2:-}"; shift ;;
	--dry-run) DRY_RUN=1 ;;
	-h | --help)
		sed -n '2,24p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	*)
		echo "unknown option $1" >&2
		exit 2
		;;
	esac
	shift
done
if [[ -n "$ENV_FILE" ]]; then
	[[ -f "$ENV_FILE" ]] || { echo "no env file at $ENV_FILE" >&2; exit 2; }
	set -a
	# shellcheck disable=SC1090
	. "$ENV_FILE"
	set +a
fi

BACKUP_PSQL="${BACKUP_PSQL:-psql}"
BACKUP_PG_DUMP="${BACKUP_PG_DUMP:-pg_dump}"
BACKUP_UPLOAD_CMD="${BACKUP_UPLOAD_CMD:-}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-14}"
LEDGER_TABLES="${LEDGER_TABLES:-monthly_allocations payouts membership_charges}"
: "${BACKUP_DIR:?set BACKUP_DIR}"
[[ "$BACKUP_RETENTION_DAYS" =~ ^[0-9]+$ ]] || { echo "BACKUP_RETENTION_DAYS must be a whole number" >&2; exit 2; }

log() { printf '%s backup: %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" >&2; }
fail() {
	log "FAILED: $*"
	exit 1
}

read -r -a PSQL_A <<<"$BACKUP_PSQL"
read -r -a DUMP_A <<<"$BACKUP_PG_DUMP"
read -r -a TABLES_A <<<"$LEDGER_TABLES"
for t in "${TABLES_A[@]}"; do
	[[ "$t" =~ ^[a-z_][a-z0-9_]*$ ]] || fail "bad table name in LEDGER_TABLES: $t"
done

stamp="$(date -u +%Y%m%dT%H%M%SZ)"
dump="${BACKUP_DIR%/}/radio-${stamp}.dump"
manifest="${BACKUP_DIR%/}/radio-${stamp}.manifest"

if ((DRY_RUN)); then
	log "dry run: would dump to ${dump} with manifest ${manifest} (tables: ${LEDGER_TABLES})"
	[[ -z "$BACKUP_UPLOAD_CMD" ]] || log "dry run: would run for each file: ${BACKUP_UPLOAD_CMD}"
	((BACKUP_RETENTION_DAYS == 0)) || log "dry run: would delete radio-*.dump and radio-*.manifest in ${BACKUP_DIR} older than ${BACKUP_RETENTION_DAYS} days"
	exit 0
fi

mkdir -p "$BACKUP_DIR"
umask 077
trap 'rm -f "${dump}.partial" "${manifest}.partial"' EXIT

# One session holds a snapshot open; the counts and pg_dump both read it, so
# the manifest describes exactly what is in the dump.
coproc SNAP { "${PSQL_A[@]}" -XAtq -v ON_ERROR_STOP=1 2>&1; }
ask() {
	local line
	printf '%s\n' "$1" >&"${SNAP[1]}"
	IFS= read -r -t 120 line <&"${SNAP[0]}" || fail "no answer from the database (is BACKUP_PSQL right?)"
	printf '%s\n' "$line"
}
printf '%s\n' 'BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY;' >&"${SNAP[1]}"
snapshot="$(ask 'SELECT pg_export_snapshot();')"
[[ "$snapshot" =~ ^[0-9A-F-]+$ ]] || fail "could not export a snapshot: ${snapshot} (run against the primary)"

{
	echo "# radio ledger manifest"
	echo "created_utc=${stamp}"
	echo "snapshot=${snapshot}"
	echo "server=$(ask "SELECT current_setting('server_version') || ' db=' || current_database();")"
	for t in "${TABLES_A[@]}"; do
		exists="$(ask "SELECT coalesce(to_regclass('public.${t}')::text, 'MISSING');")"
		[[ "$exists" != "MISSING" ]] || fail "ledger table ${t} does not exist in the source database"
		row="$(ask "SELECT count(*) || '|' || coalesce(sum(amount_cents), 0) FROM ${t};")"
		[[ "$row" =~ ^[0-9]+\|-?[0-9]+$ ]] || fail "unexpected answer counting ${t}: ${row}"
		echo "table|${t}|${row}"
	done
} >"${manifest}.partial"

log "dumping (snapshot ${snapshot})"
"${DUMP_A[@]}" --format=custom --no-owner --no-acl --snapshot="$snapshot" >"${dump}.partial" || fail "pg_dump failed"
printf '%s\n' 'COMMIT;' '\q' >&"${SNAP[1]}"
wait "$SNAP_PID" 2>/dev/null || true

[[ -s "${dump}.partial" ]] || fail "the dump is empty"
# A custom-format archive starts with the magic "PGDMP".
[[ "$(head -c 5 "${dump}.partial")" == "PGDMP" ]] || fail "the dump is not a pg_dump custom-format archive"
size="$(wc -c <"${dump}.partial" | tr -d ' ')"
sum="$(sha256sum "${dump}.partial" | cut -d' ' -f1)"
{
	echo "dump_file=$(basename "$dump")"
	echo "dump_bytes=${size}"
	echo "dump_sha256=${sum}"
} >>"${manifest}.partial"
mv "${dump}.partial" "$dump"
mv "${manifest}.partial" "$manifest"
log "wrote ${dump} (${size} bytes) and ${manifest}"

if [[ -n "$BACKUP_UPLOAD_CMD" ]]; then
	read -r -a UPLOAD_A <<<"$BACKUP_UPLOAD_CMD"
	for f in "$dump" "$manifest"; do
		cmd=()
		had=0
		for w in "${UPLOAD_A[@]}"; do
			if [[ "$w" == *"{}"* ]]; then
				cmd+=("${w//\{\}/$f}")
				had=1
			else
				cmd+=("$w")
			fi
		done
		((had)) || cmd+=("$f")
		"${cmd[@]}" || fail "upload failed for ${f}: the local copy is kept"
	done
	log "uploaded to the backup target"
else
	log "BACKUP_UPLOAD_CMD is not set: the dump exists only in ${BACKUP_DIR}"
fi

if ((BACKUP_RETENTION_DAYS > 0)); then
	removed="$(find "${BACKUP_DIR%/}" -maxdepth 1 -type f \( -name 'radio-*.dump' -o -name 'radio-*.manifest' \) -mtime "+${BACKUP_RETENTION_DAYS}" -print -delete | wc -l | tr -d ' ')"
	log "removed ${removed} local file(s) older than ${BACKUP_RETENTION_DAYS} days"
fi
log "OK"
