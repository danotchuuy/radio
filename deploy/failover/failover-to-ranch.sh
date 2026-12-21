#!/usr/bin/env bash
# Switch the site from Bristol (primary) to the ranch (standby).
# Procedure and background: RUNBOOK.md in this directory.
#
#   ./failover-to-ranch.sh                 dry run: print every step, touch nothing
#   ./failover-to-ranch.sh --check         run the read-only checks, change nothing
#   ./failover-to-ranch.sh --execute       do it, confirming each destructive step
#
# Options:
#   --planned                Bristol is up: stop it cleanly and wait for the ranch
#                            to receive everything before promoting (no data loss)
#   --bristol-unreachable    accept that the Bristol host cannot be reached to
#                            fence it (the site guard and the DNS move are relied on)
#   --from-step N            resume at step N after a failure (1..5)
#   --fence-only             only fence Bristol (use when it becomes reachable again)
#   --env-file PATH          settings (default: failover.env beside this script)
set -euo pipefail

# shellcheck source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

PLANNED=0
ACCEPT_UNREACHABLE=0
FROM_STEP=1
FENCE_ONLY=0

usage() { sed -n '2,18p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

while [[ $# -gt 0 ]]; do
	if parse_common_flag "$@"; then
		shift "$SHIFT_N"
		continue
	fi
	case "$1" in
	--planned) PLANNED=1 ;;
	--bristol-unreachable) ACCEPT_UNREACHABLE=1 ;;
	--fence-only) FENCE_ONLY=1 ;;
	--from-step)
		[[ $# -ge 2 && "$2" =~ ^[1-5]$ ]] || die "--from-step needs a number from 1 to 5"
		FROM_STEP="$2"
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*) die "unknown option $1 (see --help)" ;;
	esac
	shift
done

load_env
setup_commands
mode_banner
need_tools curl jq
require_vars PUBLIC_HEALTH_URL RANCH_TUNNEL_TARGET

DOWN_PROBES="${DOWN_PROBES:-6}"
DOWN_PROBE_INTERVAL="${DOWN_PROBE_INTERVAL:-10}"
BRISTOL_IS_REACHABLE=unknown
RECONCILE_FAILED=0

fence_bristol() {
	local reason
	reason="fenced $(date -u +%Y-%m-%dT%H:%M:%SZ) by failover-to-ranch.sh"
	if ! is_live; then
		would "test whether the Bristol Docker host answers (${BRISTOL_SSH:-local docker})"
		would "write the fence file FENCED into volume ${BRISTOL_FENCE_VOLUME}"
		would "docker update --restart=no and docker stop: ${BRISTOL_WEB_CONTAINER} ${BRISTOL_WORKER_CONTAINER}"
		if ((PLANNED)); then
			would "wait until the ranch has replayed everything Bristol wrote, then stop ${BRISTOL_DB_CONTAINER}"
		else
			would "docker update --restart=no and docker stop: ${BRISTOL_DB_CONTAINER}"
		fi
		would "if the host does not answer: stop unless --bristol-unreachable was given, then ask for a typed acknowledgement"
		return 0
	fi

	if bristol_reachable; then
		BRISTOL_IS_REACHABLE=yes
		info "the Bristol Docker host answers"
		if ! is_execute; then
			would "write the fence file into ${BRISTOL_FENCE_VOLUME}; stop ${BRISTOL_WEB_CONTAINER}, ${BRISTOL_WORKER_CONTAINER} and ${BRISTOL_DB_CONTAINER} with restart policy 'no'"
			return 0
		fi
		confirm fence "Fence Bristol: write the fence file, then stop its web and worker containers and keep them from restarting."
		{
			echo 'set -euo pipefail'
			bristol_fence_script write "$reason"
			printf '%s update --restart=no %q %q >/dev/null 2>&1 || true\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_WEB_CONTAINER" "$BRISTOL_WORKER_CONTAINER"
			printf '%s stop -t 60 %q %q >/dev/null 2>&1 || true\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_WEB_CONTAINER" "$BRISTOL_WORKER_CONTAINER"
			# shellcheck disable=SC2016
			printf 'for c in %q %q; do s=$(%s inspect -f "{{.State.Running}}" "$c" 2>/dev/null || echo absent); echo "$c running=$s"; [ "$s" != true ] || exit 1; done\n' \
				"$BRISTOL_WEB_CONTAINER" "$BRISTOL_WORKER_CONTAINER" "${BRISTOL_DOCKER_A[*]}"
		} | bristol_sh >&2 || die "could not fence Bristol; nothing has been promoted"
		info "fence file written; web and worker are stopped"

		if ((PLANNED)); then
			local lsn tries=0
			lsn="$(bristol_sql 'SELECT pg_current_wal_lsn();')"
			info "Bristol's last write position: ${lsn}; waiting for the ranch to replay it"
			until lsn_ge ranch "$(ranch_sql 'SELECT pg_last_wal_replay_lsn();')" "$lsn"; do
				tries=$((tries + 1))
				((tries < 60)) || die "the ranch did not catch up within 5 minutes; Bristol's application is stopped and fenced but nothing was promoted"
				sleep 5
			done
			info "the ranch has everything"
		fi
		confirm stopdb "Stop Bristol's database (${BRISTOL_DB_CONTAINER}). After this the ranch gets no further changes."
		{
			echo 'set -euo pipefail'
			printf '%s update --restart=no %q >/dev/null\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_DB_CONTAINER"
			printf '%s stop -t 120 %q >/dev/null\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_DB_CONTAINER"
		} | bristol_sh >&2 || die "could not stop Bristol's database"
		info "Bristol's database is stopped"
		return 0
	fi

	BRISTOL_IS_REACHABLE=no
	warn "the Bristol Docker host does not answer, so it cannot be fenced from here"
	((!PLANNED)) || die "--planned needs a reachable Bristol"
	((ACCEPT_UNREACHABLE)) || die "re-run with --bristol-unreachable to go on without fencing the host (read RUNBOOK.md, 'When Bristol cannot be reached', first)"
	info "what still protects against two active sites:"
	info "  - the hostname moves to the ranch tunnel in step 4, so Bristol gets no visitors"
	info "  - Bristol's containers refuse to start while the ranch answers as active (site guard)"
	info "  - payout transfers carry idempotency keys"
	info "what does not: a Bristol that is still running, only cut off, keeps its worker running."
	confirm unreachable "Go on WITHOUT fencing Bristol. If anyone can power it off or unplug it, do that first."
}

# --- fence only -------------------------------------------------------------------
if ((FENCE_ONLY)); then
	step "Fence Bristol"
	fence_bristol
	log ""
	log "Done (fence only)."
	exit 0
fi

STEP_NO=$((FROM_STEP - 1))

# --- 1. Confirm Bristol is down, and fence it ---------------------------------------
if ((FROM_STEP <= 1)); then
	step "Confirm Bristol is down (not slow), and make sure it cannot come back on its own"
	if ! is_live; then
		would "GET ${PUBLIC_HEALTH_URL} ${DOWN_PROBES} times, ${DOWN_PROBE_INTERVAL}s apart"
		[[ -z "${BRISTOL_ORIGIN_HEALTH_URL:-}" ]] || would "GET ${BRISTOL_ORIGIN_HEALTH_URL}"
		would "show the ranch replica's state (in recovery, receiver status, last replayed change)"
		if ((PLANNED)); then
			would "planned switch: Bristol is expected to be up"
		else
			would "stop if any probe answers 200: Bristol is slow, not down"
		fi
	else
		ok=0
		for ((i = 1; i <= DOWN_PROBES; i++)); do
			got="$(health "$PUBLIC_HEALTH_URL")"
			info "probe ${i}/${DOWN_PROBES} ${PUBLIC_HEALTH_URL}: ${got}"
			[[ "$got" != 200* ]] || ok=$((ok + 1))
			((i == DOWN_PROBES)) || sleep "$DOWN_PROBE_INTERVAL"
		done
		if [[ -n "${BRISTOL_ORIGIN_HEALTH_URL:-}" ]]; then
			got="$(health "$BRISTOL_ORIGIN_HEALTH_URL")"
			info "Bristol origin ${BRISTOL_ORIGIN_HEALTH_URL}: ${got}"
			[[ "$got" != 200* ]] || ok=$((ok + 1))
		fi
		state="$(ranch_sql "SELECT 'in_recovery=' || pg_is_in_recovery() || ' receiver=' || coalesce((SELECT status FROM pg_stat_wal_receiver), 'none') || ' last_replayed_change=' || coalesce(pg_last_xact_replay_timestamp()::text, 'none') || ' replay_lsn=' || coalesce(pg_last_wal_replay_lsn()::text, 'none');")" ||
			die "cannot query the ranch database; fix that before touching anything"
		info "ranch database: ${state}"
		if ((PLANNED)); then
			((ok > 0)) || warn "Bristol does not answer; a planned switch expects it up. Consider the unplanned procedure."
		elif ((ok > 0)); then
			die "the site answered ${ok} probe(s): Bristol is up or slow, not down. Do not fail over. (For a deliberate switch use --planned.)"
		else
			info "no probe answered: Bristol is down from the outside"
		fi
	fi
	fence_bristol
fi

# --- 2. Promote the ranch replica -------------------------------------------------------
if ((FROM_STEP <= 2)); then
	step "Promote the ranch database replica to primary"
	if ! is_live; then
		would "check the ranch database is in recovery and show what it last replayed"
		would "SELECT pg_promote(true, 60) on the ranch database"
		would "check it left recovery and accepts writes"
	else
		rec="$(ranch_sql 'SELECT pg_is_in_recovery();')" || die "cannot query the ranch database"
		if [[ "$rec" == "f" ]]; then
			info "the ranch database is already a primary (promoted earlier); nothing to do"
		else
			info "last change replayed on the ranch: $(ranch_sql "SELECT coalesce(pg_last_xact_replay_timestamp()::text, 'none') || ' (' || coalesce(round(extract(epoch FROM now() - pg_last_xact_replay_timestamp()))::text, '?') || 's ago)';")"
			info "anything Bristol committed after that and did not send is lost (play log seconds; never payments)"
			if ! is_execute; then
				would "SELECT pg_promote(true, 60) on the ranch database"
			else
				confirm promote "Promote the ranch database. This cannot be undone: from here Bristol's database must be rebuilt from the ranch."
				out="$(ranch_sql 'SELECT pg_promote(true, 60);')" || die "pg_promote failed"
				[[ "$out" == "t" ]] || die "pg_promote returned '${out}'"
				[[ "$(ranch_sql 'SELECT pg_is_in_recovery();')" == "f" ]] || die "the ranch database is still in recovery after pg_promote"
				info "promoted; the ranch database is the primary"
			fi
		fi
	fi
fi

# --- 3. Scale the ranch application up ---------------------------------------------------
if ((FROM_STEP <= 3)); then
	step "Scale the ranch web application and worker up with SITE_ACTIVE=true"
	ranch_switch_overlay standby active
	if is_execute; then
		info "waiting for Argo CD to apply the change and for the pods to be ready (up to ${ACTIVATE_TIMEOUT:-600}s)"
		wait_ranch_replicas 1 "${ACTIVATE_TIMEOUT:-600}" || die "radio-web and radio-worker are not both ready at one replica; look at 'kubectl -n ${RANCH_NAMESPACE} get pods' and the Argo CD application, then resume with --from-step 3"
		got="$(kc -n "$RANCH_NAMESPACE" exec deploy/radio-web -- curl -fsS --max-time 5 http://127.0.0.1:8080/healthz)" || die "the ranch web pod does not answer /healthz"
		grep -Eq '"active"[[:space:]]*:[[:space:]]*true' <<<"$got" || die "the ranch web pod answers but is not active: ${got}"
		info "ranch application is up and active: ${got}"
	else
		would "wait for radio-web and radio-worker to be ready at 1 replica, then check /healthz says active:true inside the web pod"
	fi
fi

# --- 4. Point the hostname at the ranch tunnel -----------------------------------------------
if ((FROM_STEP <= 4)); then
	step "Point the site's hostname at the ranch tunnel"
	dns_point "$RANCH_TUNNEL_TARGET" "$DNS_COMMENT_RANCH"
	if is_execute; then
		info "waiting for ${PUBLIC_HEALTH_URL} to answer as active (up to 180s)"
		wait_health "$PUBLIC_HEALTH_URL" active 180 || die "the public address does not answer as active yet; check the ranch tunnel's public hostname, then resume with --from-step 4"
		info "the site answers through the ranch"
	else
		would "wait for ${PUBLIC_HEALTH_URL} to answer 200 with active:true"
	fi
fi

# --- 5. Reconcile memberships against Stripe ----------------------------------------------------
if ((FROM_STEP <= 5)); then
	step "Reconcile memberships against Stripe"
	run_reconcile ranch || RECONCILE_FAILED=1
	info "also in the Stripe dashboard: Developers -> Webhooks -> resend events that failed during the outage"
fi

log ""
if is_execute; then
	log "${C_BOLD}Failover complete: the ranch is serving.${C_OFF}"
	if ((RECONCILE_FAILED)); then
		log "The Stripe reconcile did NOT complete. Run it again:  $0 --from-step 5 --execute"
	fi
	if [[ "$BRISTOL_IS_REACHABLE" == "no" ]]; then
		log "Bristol was NOT fenced. As soon as it can be reached, run:  $0 --fence-only --execute"
	fi
	log "Next: RUNBOOK.md, 'After a failover'. Bristol must be rebuilt with failback-to-bristol.sh; never start its old database as a primary."
else
	log "Nothing was changed. Re-run with --execute to perform the failover."
fi
