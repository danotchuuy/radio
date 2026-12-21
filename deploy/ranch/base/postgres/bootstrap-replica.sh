#!/bin/bash
# Init container of the ranch PostgreSQL pod (also used verbatim by the local
# replication test in deploy/failover/RUNBOOK.md).
#
# - Data directory empty: clone the upstream primary with pg_basebackup and
#   leave it configured as a streaming standby (standby.signal,
#   primary_conninfo, primary_slot_name).
# - Data directory present: do nothing. A promoted database stays promoted.
# - REBUILD_REPLICA marker present beside the data directory: wipe the data
#   directory and clone again. This is how failback turns the former primary
#   back into a standby; nothing else ever deletes data.
#
# Needs: PGDATA, UPSTREAM_HOST, UPSTREAM_PORT, UPSTREAM_SLOT,
#        REPLICATION_PASSWORD (role "replicator").
set -euo pipefail

: "${PGDATA:?}" "${UPSTREAM_HOST:?}" "${UPSTREAM_SLOT:?}" "${REPLICATION_PASSWORD:?}"
UPSTREAM_PORT="${UPSTREAM_PORT:-5432}"
marker="$(dirname "$PGDATA")/REBUILD_REPLICA"

if [[ -e "$marker" ]]; then
	echo "bootstrap: $marker present: removing the old data directory to rebuild as a standby"
	rm -rf "${PGDATA:?}"
fi

if [[ -s "$PGDATA/PG_VERSION" ]]; then
	if [[ -e "$PGDATA/standby.signal" ]]; then
		echo "bootstrap: existing data directory, standby"
	else
		echo "bootstrap: existing data directory, primary (promoted); leaving it alone"
	fi
	exit 0
fi

echo "bootstrap: cloning ${UPSTREAM_HOST}:${UPSTREAM_PORT} through slot ${UPSTREAM_SLOT}"
mkdir -p "$PGDATA"
chmod 0700 "$PGDATA"
# The password goes into primary_conninfo (postgresql.auto.conf, mode 0600 in
# the data directory) so the standby can reconnect after a restart.
pg_basebackup \
	--dbname="host=${UPSTREAM_HOST} port=${UPSTREAM_PORT} user=replicator password=${REPLICATION_PASSWORD} application_name=${UPSTREAM_SLOT}" \
	--pgdata="$PGDATA" \
	--wal-method=stream \
	--slot="$UPSTREAM_SLOT" \
	--write-recovery-conf \
	--checkpoint=fast \
	--progress
rm -f "$marker"
echo "bootstrap: done; PostgreSQL will start as a standby"
