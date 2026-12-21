#!/bin/bash
# Writes pg_hba.conf outside the data directory on every start, so access
# rules come from the manifests and survive a pg_basebackup.
set -euo pipefail
: "${PEER_REPLICATION_CIDR:?}"
out="${HBA_FILE:-/etc/postgresql-hba/pg_hba.conf}"
cat >"$out" <<HBA
# written by write-hba.sh on every start
local   all          all                               trust
host    all          all         127.0.0.1/32          scram-sha-256
host    all          all         ::1/128               scram-sha-256
# pods of the cluster (the application, in the same namespace)
host    all          all         ${CLUSTER_CIDR:-10.42.0.0/16}  scram-sha-256
# the other site, over the site-to-site link: replication only
host    replication  replicator  ${PEER_REPLICATION_CIDR}  scram-sha-256
HBA
echo "write-hba: wrote $out"
