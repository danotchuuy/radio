#!/usr/bin/env bash
# Restore test: proves a dump made by backup.sh can be restored and that the
# ledger tables in it match the manifest written with it.
#
#   restore-test.sh [--env-file PATH] [--dump FILE] [--keep]
#
# 1. checks the dump's SHA-256 against its manifest
# 2. creates a scratch database radio_restore_test_<timestamp> on the scratch
#    server and restores the dump into it
# 3. checks monthly_allocations, payouts and membership_charges (LEDGER_TABLES)
#    exist and that each row count and amount total equals the manifest's
# 4. drops the scratch database (unless --keep)
#
# It only ever creates and drops a database whose name starts with
# radio_restore_test_. Point it at a scratch PostgreSQL 17, not at production:
#   RESTORE_PSQL          psql as a role that may create databases, e.g.
#                         "docker exec -i radio-restore-test psql -U postgres"
#   RESTORE_PG_RESTORE    pg_restore on the same server, e.g.
#                         "docker exec -i radio-restore-test pg_restore -U postgres"
#   BACKUP_DIR            used to find the newest dump when --dump is not given
#
# Exit 0: restore verified. Exit 1: the test failed (treat as "no backup").
set -euo pipefail

ENV_FILE=""
DUMP=""
KEEP=0
while [[ $# -gt 0 ]]; do
	case "$1" in
	--env-file) ENV_FILE="${2:-}"; shift ;;
	--dump) DUMP="${2:-}"; shift ;;
	--keep) KEEP=1 ;;
	-h | --help)
		sed -n '2,22p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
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

RESTORE_PSQL="${RESTORE_PSQL:-psql}"
RESTORE_PG_RESTORE="${RESTORE_PG_RESTORE:-pg_restore}"
LEDGER_TABLES="${LEDGER_TABLES:-monthly_allocations payouts membership_charges}"

log() { printf 'restore-test: %s\n' "$*" >&2; }
fail() {
	log "FAILED: $*"
	exit 1
}

if [[ -z "$DUMP" ]]; then
	: "${BACKUP_DIR:?set BACKUP_DIR or pass --dump}"
	DUMP="$(find "${BACKUP_DIR%/}" -maxdepth 1 -type f -name 'radio-*.dump' | sort | tail -n 1)"
	[[ -n "$DUMP" ]] || fail "no radio-*.dump in ${BACKUP_DIR}"
fi
[[ -f "$DUMP" ]] || fail "no dump at ${DUMP}"
MANIFEST="${DUMP%.dump}.manifest"
[[ -f "$MANIFEST" ]] || fail "no manifest beside the dump (${MANIFEST})"

read -r -a PSQL_A <<<"$RESTORE_PSQL"
read -r -a RESTORE_A <<<"$RESTORE_PG_RESTORE"
read -r -a TABLES_A <<<"$LEDGER_TABLES"

log "dump: ${DUMP}"
want_sum="$(sed -n 's/^dump_sha256=//p' "$MANIFEST")"
got_sum="$(sha256sum "$DUMP" | cut -d' ' -f1)"
[[ -n "$want_sum" && "$want_sum" == "$got_sum" ]] || fail "the dump's SHA-256 does not match its manifest (corrupt or mismatched files)"
log "checksum matches the manifest"

SCRATCH="radio_restore_test_$(date -u +%Y%m%d%H%M%S)_$$"
[[ "$SCRATCH" == radio_restore_test_* ]] || fail "internal error: scratch name"
admin() { printf '%s\n' "$1" | "${PSQL_A[@]}" -XAtq -v ON_ERROR_STOP=1 -d postgres; }
scratch() { printf '%s\n' "$1" | "${PSQL_A[@]}" -XAtq -v ON_ERROR_STOP=1 -d "$SCRATCH"; }

cleanup() {
	if ((KEEP)); then
		log "kept the scratch database ${SCRATCH}"
	else
		admin "DROP DATABASE IF EXISTS ${SCRATCH};" >/dev/null 2>&1 || log "could not drop ${SCRATCH}; drop it by hand"
	fi
}

admin "CREATE DATABASE ${SCRATCH};" >/dev/null || fail "could not create the scratch database (is RESTORE_PSQL right?)"
trap cleanup EXIT
log "restoring into ${SCRATCH}"
"${RESTORE_A[@]}" --no-owner --no-acl --exit-on-error -d "$SCRATCH" <"$DUMP" || fail "pg_restore failed"

status=0
for t in "${TABLES_A[@]}"; do
	[[ "$t" =~ ^[a-z_][a-z0-9_]*$ ]] || fail "bad table name: $t"
	want="$(sed -n "s/^table|${t}|//p" "$MANIFEST")"
	if [[ -z "$want" ]]; then
		log "MISMATCH ${t}: not in the manifest"
		status=1
		continue
	fi
	if [[ "$(scratch "SELECT coalesce(to_regclass('public.${t}')::text, 'MISSING');")" == "MISSING" ]]; then
		log "MISMATCH ${t}: table is missing from the restored database"
		status=1
		continue
	fi
	got="$(scratch "SELECT count(*) || '|' || coalesce(sum(amount_cents), 0) FROM ${t};")"
	if [[ "$got" == "$want" ]]; then
		log "ok ${t}: rows|amount_cents total = ${got}"
	else
		log "MISMATCH ${t}: restored ${got}, source had ${want}"
		status=1
	fi
done
tables="$(scratch "SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public';")"
log "restored database has ${tables} tables"

((status == 0)) || fail "the restored ledger does not match the source"
log "OK: the dump restores and the ledger tables match the source"
