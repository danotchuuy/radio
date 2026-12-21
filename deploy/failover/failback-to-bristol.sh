#!/usr/bin/env bash
# Bring the site back from the ranch to Bristol. Four phases, run in order,
# each one a separate invocation (hours may pass between them):
#
#   rebuild-bristol   wipe Bristol's old database and rebuild it as a standby
#                     of the ranch with pg_basebackup. Bristol stays fenced.
#   status            show how far Bristol's standby is behind the ranch
#   switch            in a quiet period: stop the ranch application, wait for
#                     Bristol to have everything, promote Bristol, unfence and
#                     start it, move the hostname back, reconcile with Stripe
#   rebuild-ranch     wipe the ranch database and rebuild it as a standby of
#                     Bristol, restoring normal operation
#
#   ./failback-to-bristol.sh <phase>             dry run: print, touch nothing
#   ./failback-to-bristol.sh <phase> --check     read-only checks only
#   ./failback-to-bristol.sh <phase> --execute   do it, confirming each destructive step
#   --env-file PATH   settings (default: failover.env beside this script)
#
# Procedure and background: RUNBOOK.md in this directory.
set -euo pipefail

# shellcheck source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

usage() { sed -n '2,19p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

PHASE=""
while [[ $# -gt 0 ]]; do
	if parse_common_flag "$@"; then
		shift "$SHIFT_N"
		continue
	fi
	case "$1" in
	rebuild-bristol | status | switch | rebuild-ranch)
		[[ -z "$PHASE" ]] || die "one phase at a time"
		PHASE="$1"
		;;
	-h | --help)
		usage
		exit 0
		;;
	*) die "unknown argument $1 (see --help)" ;;
	esac
	shift
done
[[ -n "$PHASE" ]] || {
	usage
	exit 2
}

load_env
setup_commands
[[ "$PHASE" == "status" && "$RUN_MODE" == "dry-run" ]] && RUN_MODE=check # status only reads
mode_banner
need_tools curl jq

MAX_SWITCH_LAG_BYTES="${MAX_SWITCH_LAG_BYTES:-16777216}"

# Prints "<bristol in_recovery> <bristol receiver> <bytes behind the ranch>".
bristol_lag() {
	local ranch_lsn b
	ranch_lsn="$(ranch_sql 'SELECT pg_current_wal_lsn();')" || return 1
	[[ "$ranch_lsn" =~ ^[0-9A-F]+/[0-9A-F]+$ ]] || return 1
	b="$(bristol_sql "SELECT (CASE WHEN pg_is_in_recovery() THEN 't' ELSE 'f' END) || ' ' || coalesce((SELECT status FROM pg_stat_wal_receiver), 'none') || ' ' || coalesce(pg_wal_lsn_diff('${ranch_lsn}'::pg_lsn, pg_last_wal_replay_lsn())::bigint::text, '?');")" || return 1
	printf '%s\n' "$b"
}

bristol_app_running() { # prints the names of running app containers, if any
	{
		# shellcheck disable=SC2016
		printf 'for c in %q %q; do [ "$(%s inspect -f "{{.State.Running}}" "$c" 2>/dev/null)" = true ] && echo "$c"; done; true\n' \
			"$BRISTOL_WEB_CONTAINER" "$BRISTOL_WORKER_CONTAINER" "${BRISTOL_DOCKER_A[*]}"
	} | bristol_sh
}

phase_rebuild_bristol() {
	require_vars RANCH_LINK_HOST RANCH_LINK_PORT
	local bootstrap="$LIB_DIR/../ranch/base/postgres/bootstrap-replica.sh"
	[[ -f "$bootstrap" ]] || die "missing $bootstrap"

	step "Check the starting point: the ranch is the primary, Bristol's application is stopped and fenced"
	if ! is_live; then
		would "check the ranch database is NOT in recovery (it is the primary)"
		would "check ${BRISTOL_WEB_CONTAINER} and ${BRISTOL_WORKER_CONTAINER} are not running on Bristol"
	else
		[[ "$(ranch_sql 'SELECT pg_is_in_recovery();')" == "f" ]] || die "the ranch database is a standby, not the primary: there is nothing to fail back from"
		bristol_reachable || die "the Bristol Docker host does not answer"
		local running
		running="$(bristol_app_running)"
		[[ -z "$running" ]] || die "still running on Bristol: ${running//$'\n'/ }. Fence first:  ./failover-to-ranch.sh --fence-only --execute"
		info "ranch is primary; Bristol's application is stopped"
	fi
	if is_execute; then
		{
			echo 'set -euo pipefail'
			bristol_fence_script write "fenced $(date -u +%Y-%m-%dT%H:%M:%SZ) by failback-to-bristol.sh rebuild-bristol"
		} | bristol_sh >&2
		info "fence file (re)written"
	else
		would "make sure the fence file exists in ${BRISTOL_FENCE_VOLUME}"
	fi

	step "Make sure the ranch has a replication slot for Bristol"
	local slot_sql="SELECT pg_create_physical_replication_slot('${BRISTOL_SLOT_NAME}', true) WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = '${BRISTOL_SLOT_NAME}');"
	[[ "$BRISTOL_SLOT_NAME" =~ ^[a-z0-9_]+$ ]] || die "bad BRISTOL_SLOT_NAME"
	if is_execute; then
		ranch_sql "$slot_sql" >/dev/null
		info "slot '${BRISTOL_SLOT_NAME}' exists on the ranch"
	else
		would "on the ranch database: ${slot_sql}"
	fi

	step "Wipe Bristol's old database and clone the ranch (pg_basebackup)"
	info "source: ${RANCH_LINK_HOST}:${RANCH_LINK_PORT} over the site-to-site link, slot ${BRISTOL_SLOT_NAME}"
	info "target: Docker volume ${BRISTOL_PGDATA_VOLUME} on Bristol"
	if ! is_execute; then
		would "docker stop ${BRISTOL_DB_CONTAINER}"
		would "create the REBUILD_REPLICA marker in ${BRISTOL_PGDATA_VOLUME} and run bootstrap-replica.sh in a one-off ${BRISTOL_PG_IMAGE} container (network ${BRISTOL_REBUILD_NETWORK}): it deletes the old data directory and runs pg_basebackup -R"
		would "docker update --restart=unless-stopped ${BRISTOL_DB_CONTAINER}; docker start ${BRISTOL_DB_CONTAINER}"
		would "check Bristol's database is in recovery and streaming from the ranch"
		return 0
	fi
	if [[ -z "${REPLICATION_PASSWORD:-}" ]]; then
		printf 'Password of the replicator role (not echoed): ' >&2
		IFS= read -r -s REPLICATION_PASSWORD
		echo >&2
	fi
	[[ -n "$REPLICATION_PASSWORD" ]] || die "the replicator password is needed"
	confirm wipe-bristol "DELETE Bristol's database files in volume ${BRISTOL_PGDATA_VOLUME} and replace them with a copy of the ranch. Bristol's old data (anything it never sent to the ranch) is gone after this."
	{
		echo 'set -euo pipefail'
		printf '%s stop -t 120 %q >/dev/null 2>&1 || true\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_DB_CONTAINER"
		# The inner script arrives on the one-off container's stdin, so the
		# password is never on a command line.
		printf '%s run --rm -i --network %q --user postgres -v %q:/var/lib/postgresql/data %q bash -s <<%s\n' \
			"${BRISTOL_DOCKER_A[*]}" "$BRISTOL_REBUILD_NETWORK" "$BRISTOL_PGDATA_VOLUME" "$BRISTOL_PG_IMAGE" "'RADIO_REBUILD_EOF'"
		echo 'set -euo pipefail'
		printf 'export PGDATA=/var/lib/postgresql/data/pgdata UPSTREAM_HOST=%q UPSTREAM_PORT=%q UPSTREAM_SLOT=%q REPLICATION_PASSWORD=%q\n' \
			"$RANCH_LINK_HOST" "$RANCH_LINK_PORT" "$BRISTOL_SLOT_NAME" "$REPLICATION_PASSWORD"
		echo 'touch /var/lib/postgresql/data/REBUILD_REPLICA'
		# bootstrap-replica.sh ends with `exit`-free straight-line code, so it can be inlined.
		sed '1{/^#!/d}' "$bootstrap"
		echo 'RADIO_REBUILD_EOF'
		printf '%s update --restart=unless-stopped %q >/dev/null\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_DB_CONTAINER"
		printf '%s start %q >/dev/null\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_DB_CONTAINER"
	} | bristol_sh >&2 || die "the rebuild failed. Bristol stays fenced; fix the cause and run this phase again (it starts from scratch)."

	info "waiting for Bristol's database to come up as a standby"
	local tries=0 st=''
	until st="$(bristol_lag 2>/dev/null)" && [[ "$st" == t\ streaming\ * ]]; do
		tries=$((tries + 1))
		((tries < 36)) || die "Bristol's database is not streaming from the ranch after 3 minutes (state: ${st:-unknown}). Look at 'docker logs ${BRISTOL_DB_CONTAINER}'."
		sleep 5
	done
	info "Bristol is a standby of the ranch and streaming (${st##* } bytes behind)"
	log ""
	log "Next: watch it with '$0 status', then run '$0 switch' in a quiet period."
}

phase_status() {
	step "Replication from the ranch (primary) to Bristol (standby)"
	local st
	info "ranch:   in_recovery=$(ranch_sql 'SELECT pg_is_in_recovery();')  $(ranch_sql "SELECT 'slot ' || slot_name || ' active=' || active || ' wal_status=' || wal_status FROM pg_replication_slots WHERE slot_name = '${BRISTOL_SLOT_NAME}';")"
	st="$(bristol_lag)" || die "cannot query both databases"
	read -r rec recv lag <<<"$st"
	info "bristol: in_recovery=${rec} receiver=${recv} behind=${lag} bytes"
	if [[ "$rec" == "t" && "$recv" == "streaming" && "$lag" =~ ^-?[0-9]+$ ]] && ((lag <= MAX_SWITCH_LAG_BYTES)); then
		info "ready for 'switch'"
	else
		info "NOT ready for 'switch'"
		return 1
	fi
}

phase_switch() {
	require_vars PUBLIC_HEALTH_URL BRISTOL_TUNNEL_TARGET

	step "Check Bristol's standby is streaming and close behind"
	if ! is_live; then
		would "check Bristol's database is in recovery, streaming, and at most ${MAX_SWITCH_LAG_BYTES} bytes behind the ranch"
		would "check Bristol's application containers are stopped"
	else
		local st rec recv lag running
		[[ "$(ranch_sql 'SELECT pg_is_in_recovery();')" == "f" ]] || die "the ranch database is not the primary"
		st="$(bristol_lag)" || die "cannot query both databases"
		read -r rec recv lag <<<"$st"
		[[ "$rec" == "t" && "$recv" == "streaming" ]] || die "Bristol's database is not a streaming standby (in_recovery=${rec}, receiver=${recv}); run rebuild-bristol first"
		((lag <= MAX_SWITCH_LAG_BYTES)) || die "Bristol is ${lag} bytes behind; wait for it to catch up"
		running="$(bristol_app_running)"
		[[ -z "$running" ]] || die "Bristol's application is running (${running//$'\n'/ }) while the ranch is active"
		info "Bristol standby: streaming, ${lag} bytes behind"
	fi

	step "Stop the ranch application (SITE_ACTIVE=false, zero replicas). The site is down from here until the hostname moves back"
	confirm stop-ranch "Take the site down at the ranch to switch back to Bristol. Expect a few minutes of downtime."
	ranch_switch_overlay active standby
	if is_execute; then
		info "waiting for the ranch pods to stop (up to ${ACTIVATE_TIMEOUT:-600}s)"
		wait_ranch_replicas 0 "${ACTIVATE_TIMEOUT:-600}" || {
			# readyReplicas is absent at zero; treat "spec 0 and no pods" as done.
			[[ -z "$(kc -n "$RANCH_NAMESPACE" get pods -l 'app.kubernetes.io/name in (radio-web,radio-worker)' -o name 2>/dev/null)" ]] ||
				die "ranch application pods are still running; check Argo CD, then run this phase again"
		}
		info "ranch application is stopped"
	else
		would "wait until radio-web and radio-worker have no pods"
	fi

	step "Wait for Bristol to have every change, then promote it"
	if ! is_execute; then
		would "read the ranch's final write position and wait for Bristol to replay it"
		would "SELECT pg_promote(true, 60) on Bristol's database"
		would "create the replication slot '${RANCH_SLOT_NAME}' on Bristol for the ranch standby"
	else
		local final tries=0
		final="$(ranch_sql 'SELECT pg_current_wal_lsn();')"
		info "ranch final write position: ${final}"
		until lsn_ge bristol "$(bristol_sql 'SELECT pg_last_wal_replay_lsn();')" "$final"; do
			tries=$((tries + 1))
			((tries < 60)) || die "Bristol did not catch up within 5 minutes. The ranch application is stopped: either wait and run this phase again, or bring the ranch back with failover-to-ranch.sh --from-step 3 --execute"
			sleep 5
		done
		info "Bristol has everything"
		confirm promote "Promote Bristol's database. From here the ranch database is stale and must be rebuilt (rebuild-ranch)."
		[[ "$(bristol_sql 'SELECT pg_promote(true, 60);')" == "t" ]] || die "pg_promote failed on Bristol"
		[[ "$(bristol_sql 'SELECT pg_is_in_recovery();')" == "f" ]] || die "Bristol is still in recovery"
		bristol_sql "SELECT pg_create_physical_replication_slot('${RANCH_SLOT_NAME}', true) WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = '${RANCH_SLOT_NAME}');" >/dev/null
		info "Bristol is the primary; slot '${RANCH_SLOT_NAME}' is ready for the ranch"
	fi

	step "Remove the fence and start Bristol's application"
	if ! is_execute; then
		would "remove FENCED from volume ${BRISTOL_FENCE_VOLUME}"
		would "docker update --restart=unless-stopped and docker start: ${BRISTOL_WEB_CONTAINER} ${BRISTOL_WORKER_CONTAINER}"
	else
		confirm unfence "Remove Bristol's fence and start its web and worker containers."
		{
			echo 'set -euo pipefail'
			bristol_fence_script remove
			printf '%s update --restart=unless-stopped %q %q >/dev/null\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_WEB_CONTAINER" "$BRISTOL_WORKER_CONTAINER"
			printf '%s start %q %q >/dev/null\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_WEB_CONTAINER" "$BRISTOL_WORKER_CONTAINER"
		} | bristol_sh >&2 || die "could not start Bristol's application"
		info "started"
	fi

	step "Point the site's hostname back at Bristol's tunnel"
	dns_point "$BRISTOL_TUNNEL_TARGET" "$DNS_COMMENT_BRISTOL"
	if is_execute; then
		info "waiting for ${PUBLIC_HEALTH_URL} to answer as active (up to 180s)"
		wait_health "$PUBLIC_HEALTH_URL" active 180 || die "the public address does not answer as active; check Bristol's containers and tunnel"
		info "the site answers through Bristol"
	else
		would "wait for ${PUBLIC_HEALTH_URL} to answer 200 with active:true"
	fi

	step "Reconcile memberships against Stripe"
	run_reconcile bristol || warn "repeat the reconcile once the cause is fixed; everything else is done"

	log ""
	if is_execute; then
		log "${C_BOLD}Bristol is serving again.${C_OFF} The ranch database is now stale: run '$0 rebuild-ranch --execute' to restore the standby."
	else
		log "Nothing was changed. Re-run with --execute."
	fi
}

phase_rebuild_ranch() {
	step "Check the starting point: Bristol is the primary, the ranch application is stopped"
	if ! is_live; then
		would "check Bristol's database is NOT in recovery"
		would "check radio-web and radio-worker have no pods at the ranch"
	else
		[[ "$(bristol_sql 'SELECT pg_is_in_recovery();')" == "f" ]] || die "Bristol's database is not the primary"
		[[ -z "$(kc -n "$RANCH_NAMESPACE" get pods -l 'app.kubernetes.io/name in (radio-web,radio-worker)' -o name)" ]] ||
			die "the ranch application still has pods; it must be at zero replicas (overlays/standby)"
		info "Bristol is primary; the ranch application is stopped"
	fi

	step "Wipe the ranch database and clone Bristol"
	if ! is_execute; then
		would "kubectl exec ${RANCH_PG_POD}: create the REBUILD_REPLICA marker beside the data directory"
		would "kubectl delete pod ${RANCH_PG_POD}: its init container deletes the old data directory and runs pg_basebackup from Bristol"
		would "wait for the pod to be ready, then check it is in recovery and streaming"
		return 0
	fi
	confirm wipe-ranch "DELETE the ranch database files and replace them with a copy of Bristol."
	kc -n "$RANCH_NAMESPACE" exec "$RANCH_PG_POD" -c postgres -- touch /var/lib/postgresql/data/REBUILD_REPLICA >&2
	kc -n "$RANCH_NAMESPACE" delete pod "$RANCH_PG_POD" --wait=true >&2
	info "waiting for the pod to clone Bristol and become ready (up to ${REBUILD_TIMEOUT:-1800}s)"
	local start=$SECONDS st=''
	until st="$(ranch_sql "SELECT (CASE WHEN pg_is_in_recovery() THEN 't' ELSE 'f' END) || ' ' || coalesce((SELECT status FROM pg_stat_wal_receiver), 'none');" 2>/dev/null)" && [[ "$st" == "t streaming" ]]; do
		((SECONDS - start < ${REBUILD_TIMEOUT:-1800})) || die "the ranch database is not a streaming standby yet (state: ${st:-unknown}); see 'kubectl -n ${RANCH_NAMESPACE} logs ${RANCH_PG_POD} -c bootstrap-replica'"
		sleep 10
	done
	info "the ranch is a standby of Bristol again and streaming"
	log ""
	log "${C_BOLD}Normal operation restored.${C_OFF} Confirm with check-replication.sh on both sides."
}

case "$PHASE" in
rebuild-bristol) phase_rebuild_bristol ;;
status) phase_status ;;
switch) phase_switch ;;
rebuild-ranch) phase_rebuild_ranch ;;
esac
