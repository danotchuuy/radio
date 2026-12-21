#!/usr/bin/env bash
# Replication check for monitoring. Read-only. Nagios-style result:
#   exit 0 OK, 1 WARNING, 2 CRITICAL, 3 UNKNOWN; one line on stdout.
#
#   check-replication.sh --role replica   run against the standby (the ranch in
#                                         normal operation): is it streaming,
#                                         and how far behind is it?
#   check-replication.sh --role primary   run against the primary: is a standby
#                                         attached, how many bytes behind, and
#                                         is its slot healthy?
#
# The database is reached with the command in CHECK_PSQL (or --psql), e.g.
#   CHECK_PSQL="kubectl -n radio exec -i radio-postgres-0 -c postgres -- psql -U radio -d radio"
#   CHECK_PSQL="docker exec -i radio-db psql -U radio -d radio"
# Default: plain `psql`, which reads PGHOST/PGUSER/PGDATABASE/PGPASSWORD.
#
# Thresholds (flags or environment):
#   --warn-seconds N  (WARN_SECONDS, 60)     replica: age of the last contact / replay delay
#   --crit-seconds N  (CRIT_SECONDS, 300)
#   --warn-bytes N    (WARN_BYTES, 67108864)    primary: WAL not yet replayed by the standby
#   --crit-bytes N    (CRIT_BYTES, 1073741824)
#   --slot NAME       (SLOT_NAME, ranch)        primary: the standby's replication slot
set -euo pipefail

ROLE=""
CHECK_PSQL="${CHECK_PSQL:-psql}"
WARN_SECONDS="${WARN_SECONDS:-60}"
CRIT_SECONDS="${CRIT_SECONDS:-300}"
WARN_BYTES="${WARN_BYTES:-67108864}"
CRIT_BYTES="${CRIT_BYTES:-1073741824}"
SLOT_NAME="${SLOT_NAME:-ranch}"

unknown() {
	echo "UNKNOWN: $*"
	exit 3
}

while [[ $# -gt 0 ]]; do
	case "$1" in
	--role) ROLE="${2:-}"; shift ;;
	--psql) CHECK_PSQL="${2:-}"; shift ;;
	--warn-seconds) WARN_SECONDS="${2:-}"; shift ;;
	--crit-seconds) CRIT_SECONDS="${2:-}"; shift ;;
	--warn-bytes) WARN_BYTES="${2:-}"; shift ;;
	--crit-bytes) CRIT_BYTES="${2:-}"; shift ;;
	--slot) SLOT_NAME="${2:-}"; shift ;;
	-h | --help)
		sed -n '2,23p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	*) unknown "unknown option $1" ;;
	esac
	shift
done

for n in "$WARN_SECONDS" "$CRIT_SECONDS" "$WARN_BYTES" "$CRIT_BYTES"; do
	[[ "$n" =~ ^[0-9]+$ ]] || unknown "thresholds must be whole numbers"
done
[[ "$SLOT_NAME" =~ ^[a-z0-9_]+$ ]] || unknown "bad slot name"

read -r -a PSQL_A <<<"$CHECK_PSQL"
q() { printf '%s\n' "$1" | "${PSQL_A[@]}" -XAtq -F '|' -v ON_ERROR_STOP=1 2>/dev/null; }

case "$ROLE" in
replica)
	# Replay delay alone reads 0 on a standby that lost its upstream while the
	# primary was idle, so the receiver's state and last contact are checked too.
	row="$(q "SELECT pg_is_in_recovery(),
	       coalesce((SELECT status FROM pg_stat_wal_receiver), 'none'),
	       coalesce((SELECT round(extract(epoch FROM now() - last_msg_receipt_time)) FROM pg_stat_wal_receiver), -1),
	       CASE WHEN pg_last_wal_receive_lsn() IS NOT DISTINCT FROM pg_last_wal_replay_lsn() THEN 0
	            ELSE coalesce(round(extract(epoch FROM now() - pg_last_xact_replay_timestamp())), -1) END;")" ||
		unknown "cannot query the database"
	IFS='|' read -r in_recovery status contact_age replay_delay <<<"$row"
	perf="contact_age=${contact_age}s;${WARN_SECONDS};${CRIT_SECONDS} replay_delay=${replay_delay}s;${WARN_SECONDS};${CRIT_SECONDS}"
	if [[ "$in_recovery" != "t" ]]; then
		echo "CRITICAL: this database is not a standby (it is a primary). Expected only after a failover | $perf"
		exit 2
	fi
	if [[ "$status" != "streaming" ]]; then
		echo "CRITICAL: standby is not streaming from its primary (receiver: ${status}) | $perf"
		exit 2
	fi
	worst="$contact_age"
	((replay_delay > worst)) && worst="$replay_delay"
	if ((worst >= CRIT_SECONDS)); then
		echo "CRITICAL: standby is ${worst}s behind (last contact ${contact_age}s ago, replay delay ${replay_delay}s) | $perf"
		exit 2
	elif ((worst >= WARN_SECONDS)); then
		echo "WARNING: standby is ${worst}s behind (last contact ${contact_age}s ago, replay delay ${replay_delay}s) | $perf"
		exit 1
	fi
	echo "OK: standby streaming, last contact ${contact_age}s ago, replay delay ${replay_delay}s | $perf"
	;;
primary)
	row="$(q "SELECT pg_is_in_recovery(),
	       (SELECT count(*) FROM pg_stat_replication WHERE state = 'streaming'),
	       coalesce((SELECT max(pg_wal_lsn_diff(pg_current_wal_lsn(), replay_lsn))::bigint FROM pg_stat_replication), -1),
	       coalesce((SELECT active::text FROM pg_replication_slots WHERE slot_name = '${SLOT_NAME}'), 'missing'),
	       coalesce((SELECT wal_status FROM pg_replication_slots WHERE slot_name = '${SLOT_NAME}'), 'missing'),
	       coalesce((SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)::bigint FROM pg_replication_slots WHERE slot_name = '${SLOT_NAME}'), -1);")" ||
		unknown "cannot query the database"
	IFS='|' read -r in_recovery streaming lag_bytes slot_active wal_status retained <<<"$row"
	perf="lag_bytes=${lag_bytes}B;${WARN_BYTES};${CRIT_BYTES} retained_wal=${retained}B streaming_standbys=${streaming}"
	if [[ "$in_recovery" == "t" ]]; then
		unknown "this database is a standby; use --role replica | $perf"
	fi
	if [[ "$slot_active" == "missing" ]]; then
		echo "CRITICAL: replication slot '${SLOT_NAME}' does not exist | $perf"
		exit 2
	fi
	if [[ "$wal_status" == "lost" || "$wal_status" == "unreserved" ]]; then
		echo "CRITICAL: slot '${SLOT_NAME}' wal_status=${wal_status}: the standby has fallen too far behind and must be rebuilt | $perf"
		exit 2
	fi
	if [[ "$streaming" == "0" || "$slot_active" != "true" ]]; then
		echo "CRITICAL: no standby is streaming (slot '${SLOT_NAME}' active=${slot_active}, ${retained} bytes of WAL held for it) | $perf"
		exit 2
	fi
	if ((lag_bytes >= CRIT_BYTES)); then
		echo "CRITICAL: standby is ${lag_bytes} bytes behind | $perf"
		exit 2
	elif ((lag_bytes >= WARN_BYTES)); then
		echo "WARNING: standby is ${lag_bytes} bytes behind | $perf"
		exit 1
	fi
	echo "OK: ${streaming} standby streaming, ${lag_bytes} bytes behind, slot '${SLOT_NAME}' ${wal_status} | $perf"
	;;
*) unknown "--role replica or --role primary is required" ;;
esac
