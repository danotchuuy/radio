#!/usr/bin/env bash
# Shared helpers for the failover scripts. Sourced, not run.
#
# Modes (RUN_MODE):
#   dry-run  (default) print every step; contact nothing, change nothing
#   check    run the read-only checks for real; print the changes, make none
#   execute  run everything, asking before each destructive step
# shellcheck shell=bash

RUN_MODE="${RUN_MODE:-dry-run}"
ENV_FILE="${ENV_FILE:-}"
STEP_NO=0

if [[ -t 2 ]]; then
	C_BOLD=$'\033[1m' C_RED=$'\033[31m' C_YEL=$'\033[33m' C_DIM=$'\033[2m' C_OFF=$'\033[0m'
else
	C_BOLD='' C_RED='' C_YEL='' C_DIM='' C_OFF=''
fi

log()  { printf '%s\n' "$*" >&2; }
info() { printf '    %s\n' "$*" >&2; }
warn() { printf '%s    WARNING: %s%s\n' "$C_YEL" "$*" "$C_OFF" >&2; }
die()  { printf '%sERROR: %s%s\n' "$C_RED" "$*" "$C_OFF" >&2; exit 1; }
step() {
	STEP_NO=$((STEP_NO + 1))
	printf '\n%s== Step %d: %s%s\n' "$C_BOLD" "$STEP_NO" "$*" "$C_OFF" >&2
}

is_execute() { [[ "$RUN_MODE" == "execute" ]]; }
# Read-only checks run in check and execute mode.
is_live() { [[ "$RUN_MODE" == "check" || "$RUN_MODE" == "execute" ]]; }

mode_banner() {
	case "$RUN_MODE" in
	dry-run) log "${C_BOLD}DRY RUN${C_OFF}: nothing is contacted or changed. --check runs the read-only checks; --execute does it for real." ;;
	check) log "${C_BOLD}CHECK${C_OFF}: read-only checks run for real; changes are only printed." ;;
	execute) log "${C_BOLD}${C_RED}EXECUTE${C_OFF}: changes will be made, after a confirmation before each destructive step." ;;
	*) die "unknown mode $RUN_MODE" ;;
	esac
}

# parse_common_flag FLAG [VALUE]: returns 0 and sets SHIFT_N when it consumed the flag.
# shellcheck disable=SC2034 # SHIFT_N is read by the scripts that source this file.
parse_common_flag() {
	SHIFT_N=1
	case "$1" in
	--execute) RUN_MODE=execute ;;
	--check) RUN_MODE=check ;;
	--dry-run) RUN_MODE=dry-run ;;
	--env-file)
		[[ $# -ge 2 ]] || die "--env-file needs a path"
		ENV_FILE="$2"
		SHIFT_N=2
		;;
	--env-file=*) ENV_FILE="${1#*=}" ;;
	*) return 1 ;;
	esac
	return 0
}

load_env() {
	LIB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
	[[ -n "$ENV_FILE" ]] || ENV_FILE="$LIB_DIR/failover.env"
	[[ -f "$ENV_FILE" ]] || die "no env file at $ENV_FILE (copy failover.env.example to failover.env, or pass --env-file)"
	local perms
	perms="$(stat -c '%a' "$ENV_FILE" 2>/dev/null || stat -f '%Lp' "$ENV_FILE" 2>/dev/null || echo '')"
	if [[ -n "$perms" && "${perms: -2}" != "00" ]]; then
		warn "$ENV_FILE is readable by others (mode $perms); it holds credentials: chmod 600 it"
	fi
	set -a
	# shellcheck disable=SC1090
	. "$ENV_FILE"
	set +a
}

# require_vars NAME...: every one must be set and not a placeholder.
require_vars() {
	local v missing=()
	for v in "$@"; do
		if [[ -z "${!v:-}" || "${!v}" == *REPLACE_ME* ]]; then missing+=("$v"); fi
	done
	[[ ${#missing[@]} -eq 0 ]] || die "set in $ENV_FILE: ${missing[*]}"
}

need_tools() {
	local t
	for t in "$@"; do
		command -v "$t" >/dev/null 2>&1 || die "$t is needed on this machine"
	done
}

# confirm WORD "what is about to happen": the operator types WORD.
confirm() {
	local word="$1" what="$2" answer=''
	is_execute || return 0
	printf '\n%s%s%s\n' "$C_BOLD" "$what" "$C_OFF" >&2
	printf "Type '%s' to continue, anything else to stop: " "$word" >&2
	IFS= read -r answer || true
	[[ "$answer" == "$word" ]] || die "stopped at the confirmation ('$word' not typed). Nothing further was changed."
}

# would "description": print a change that dry-run/check mode skips.
would() { printf '    %s[%s] would: %s%s\n' "$C_DIM" "$RUN_MODE" "$*" "$C_OFF" >&2; }

# --- command plumbing -------------------------------------------------------

# Splits a command string from the env file into the array named by $2.
split_cmd() {
	local -n _out="$2"
	_out=()
	# shellcheck disable=SC2034
	[[ -z "$1" ]] || read -r -a _out <<<"$1"
}

setup_commands() {
	split_cmd "${BRISTOL_SSH:-}" BRISTOL_SSH_A
	split_cmd "${BRISTOL_DOCKER:-docker}" BRISTOL_DOCKER_A
	split_cmd "${KUBECTL:-kubectl}" KUBECTL_A
	RANCH_NAMESPACE="${RANCH_NAMESPACE:-radio}"
	RANCH_PG_POD="${RANCH_PG_POD:-radio-postgres-0}"
	BRISTOL_WEB_CONTAINER="${BRISTOL_WEB_CONTAINER:-radio-web}"
	BRISTOL_WORKER_CONTAINER="${BRISTOL_WORKER_CONTAINER:-radio-worker}"
	BRISTOL_DB_CONTAINER="${BRISTOL_DB_CONTAINER:-radio-db}"
	BRISTOL_FENCE_VOLUME="${BRISTOL_FENCE_VOLUME:-radio_fence}"
	BRISTOL_PGDATA_VOLUME="${BRISTOL_PGDATA_VOLUME:-radio_pgdata}"
	BRISTOL_PG_IMAGE="${BRISTOL_PG_IMAGE:-postgres:17}"
	BRISTOL_REBUILD_NETWORK="${BRISTOL_REBUILD_NETWORK:-host}"
	PG_USER="${PG_USER:-radio}"
	PG_DATABASE="${PG_DATABASE:-radio}"
	RANCH_SLOT_NAME="${RANCH_SLOT_NAME:-ranch}"
	BRISTOL_SLOT_NAME="${BRISTOL_SLOT_NAME:-bristol}"
	ARGOCD_NAMESPACE="${ARGOCD_NAMESPACE:-argocd}"
	ARGOCD_APP_NAME="${ARGOCD_APP_NAME:-radio-ranch}"
	ACTIVATE_METHOD="${ACTIVATE_METHOD:-git}"
	GIT_REMOTE="${GIT_REMOTE:-origin}"
	GIT_BRANCH="${GIT_BRANCH:-main}"
	CF_API_BASE="${CF_API_BASE:-https://api.cloudflare.com/client/v4}"
	DNS_COMMENT_RANCH="${DNS_COMMENT_RANCH:-radio failover: served from the ranch}"
	DNS_COMMENT_BRISTOL="${DNS_COMMENT_BRISTOL:-Managed by Home Lab Manager}"
	if [[ -n "${BRISTOL_PSQL_CMD:-}" ]]; then
		split_cmd "$BRISTOL_PSQL_CMD" BRISTOL_PSQL_A
	else
		BRISTOL_PSQL_A=("${BRISTOL_SSH_A[@]}" "${BRISTOL_DOCKER_A[@]}" exec -i "$BRISTOL_DB_CONTAINER" psql -XAtq -v ON_ERROR_STOP=1 -U "$PG_USER" -d "$PG_DATABASE")
	fi
	if [[ -n "${RANCH_PSQL_CMD:-}" ]]; then
		split_cmd "$RANCH_PSQL_CMD" RANCH_PSQL_A
	else
		RANCH_PSQL_A=("${KUBECTL_A[@]}" -n "$RANCH_NAMESPACE" exec -i "$RANCH_PG_POD" -c postgres -- psql -XAtq -v ON_ERROR_STOP=1 -U "$PG_USER" -d "$PG_DATABASE")
	fi
}

# SQL always travels on stdin, so nothing needs quoting through ssh/kubectl.
bristol_sql() { printf '%s\n' "$1" | "${BRISTOL_PSQL_A[@]}"; }
ranch_sql() { printf '%s\n' "$1" | "${RANCH_PSQL_A[@]}"; }

# Runs a shell script (on stdin) on the Bristol Docker host.
bristol_sh() {
	if [[ ${#BRISTOL_SSH_A[@]} -gt 0 ]]; then
		"${BRISTOL_SSH_A[@]}" bash -s
	else
		bash -s
	fi
}

bristol_reachable() {
	if [[ ${#BRISTOL_SSH_A[@]} -gt 0 ]]; then
		"${BRISTOL_SSH_A[@]}" -o ConnectTimeout="${SSH_CONNECT_TIMEOUT:-8}" -o BatchMode=yes true >/dev/null 2>&1
	else
		"${BRISTOL_DOCKER_A[@]}" info >/dev/null 2>&1
	fi
}

kc() { "${KUBECTL_A[@]}" "$@"; }

# health URL: prints "<http code> <active|inactive|unknown>"; never fails.
health() {
	local url="$1" body code state=unknown
	body="$(mktemp)"
	code="$(curl -sS -o "$body" -w '%{http_code}' --max-time "${HEALTH_TIMEOUT:-8}" "$url" 2>/dev/null)" || code=000
	if [[ "$code" == "200" ]]; then
		if grep -Eq '"active"[[:space:]]*:[[:space:]]*true' "$body"; then
			state=active
		elif grep -Eq '"active"[[:space:]]*:[[:space:]]*false' "$body"; then
			state=inactive
		fi
	fi
	rm -f "$body"
	printf '%s %s\n' "$code" "$state"
}

# wait_health URL WANT_STATE TIMEOUT_SECONDS
wait_health() {
	local url="$1" want="$2" timeout="$3" start=$SECONDS got
	while :; do
		got="$(health "$url")"
		if [[ "$got" == "200 $want" ]]; then return 0; fi
		if ((SECONDS - start >= timeout)); then
			log "    last answer from $url: $got"
			return 1
		fi
		sleep 5
	done
}

# --- Cloudflare DNS -----------------------------------------------------------

cf_api() { # METHOD PATH [JSON]
	local method="$1" path="$2" data="${3:-}"
	local args=(-sS --fail-with-body --max-time 30 -X "$method" -H 'Content-Type: application/json' -K -)
	[[ -z "$data" ]] || args+=(--data "$data")
	# The token goes through a config on stdin, not the command line.
	printf 'header = "Authorization: Bearer %s"\n' "$CF_API_TOKEN" |
		curl "${args[@]}" "${CF_API_BASE}${path}"
}

# dns_point TARGET COMMENT: point CF_RECORD_NAME (a proxied CNAME) at TARGET.
dns_point() {
	local target="$1" comment="$2" rec id current
	if ! is_live; then
		would "look up the CNAME record ${CF_RECORD_NAME:-?} in zone ${CF_ZONE_ID:-?} through the Cloudflare API"
		would "PATCH it to content=${target}, proxied=true, comment='${comment}'"
		return 0
	fi
	require_vars CF_API_TOKEN CF_ZONE_ID CF_RECORD_NAME
	rec="$(cf_api GET "/zones/${CF_ZONE_ID}/dns_records?type=CNAME&name=${CF_RECORD_NAME}")" ||
		die "Cloudflare API lookup failed: $rec"
	[[ "$(jq -r '.result | length' <<<"$rec")" == "1" ]] || die "expected exactly one CNAME record named ${CF_RECORD_NAME} in zone ${CF_ZONE_ID}"
	id="$(jq -r '.result[0].id' <<<"$rec")"
	current="$(jq -r '.result[0].content' <<<"$rec")"
	info "record ${CF_RECORD_NAME} (${id}) currently points at ${current}"
	if ! is_execute; then
		would "PATCH record ${id} to content=${target}, proxied=true, comment='${comment}'"
		return 0
	fi
	confirm dns "Point ${CF_RECORD_NAME} at ${target} (now ${current}). Visitors move within seconds."
	local payload out
	payload="$(jq -cn --arg c "$target" --arg m "$comment" '{type:"CNAME", content:$c, proxied:true, ttl:1, comment:$m}')"
	out="$(cf_api PATCH "/zones/${CF_ZONE_ID}/dns_records/${id}" "$payload")" || die "Cloudflare API update failed: $out"
	[[ "$(jq -r '.success' <<<"$out")" == "true" ]] || die "Cloudflare API refused the update: $out"
	info "record updated"
}

# --- Argo CD / ranch application -------------------------------------------------

# ranch_switch_overlay FROM TO  (standby|active)
ranch_switch_overlay() {
	local from="$1" to="$2"
	case "$ACTIVATE_METHOD" in
	git)
		require_vars ARGOCD_REPO_DIR ARGOCD_SWITCH_FILE
		local file="${ARGOCD_REPO_DIR%/}/${ARGOCD_SWITCH_FILE}"
		if ! is_live; then
			would "git -C ${ARGOCD_REPO_DIR} pull --ff-only ${GIT_REMOTE} ${GIT_BRANCH}"
			would "edit ${file}: overlays/${from} -> overlays/${to}"
			would "git commit and git push ${GIT_REMOTE} HEAD:${GIT_BRANCH}"
			would "kubectl annotate application ${ARGOCD_APP_NAME} argocd.argoproj.io/refresh=hard (namespace ${ARGOCD_NAMESPACE})"
			return 0
		fi
		[[ -f "$file" ]] || die "$file does not exist"
		if grep -v "^[[:space:]]*#" "$file" | grep -q "overlays/${to}" && ! grep -v "^[[:space:]]*#" "$file" | grep -q "overlays/${from}"; then
			info "$file already says overlays/${to}"
		else
			grep -v "^[[:space:]]*#" "$file" | grep -q "overlays/${from}" || die "$file contains neither overlays/${from} nor overlays/${to}"
			if ! is_execute; then
				would "edit ${file}: overlays/${from} -> overlays/${to}; commit; push ${GIT_REMOTE} HEAD:${GIT_BRANCH}"
			else
				[[ -z "$(git -C "$ARGOCD_REPO_DIR" status --porcelain)" ]] || die "${ARGOCD_REPO_DIR} has uncommitted changes; commit or stash them first"
				git -C "$ARGOCD_REPO_DIR" pull --ff-only "$GIT_REMOTE" "$GIT_BRANCH" >&2
				sed -i "/^[[:space:]]*#/!s#overlays/${from}#overlays/${to}#g" "$file"
				git -C "$ARGOCD_REPO_DIR" --no-pager diff >&2
				confirm push "Commit and push the change above to ${GIT_REMOTE}/${GIT_BRANCH}: the ranch application goes to '${to}'."
				git -C "$ARGOCD_REPO_DIR" commit -q -m "radio: ranch ${from} -> ${to} ($(date -u +%Y-%m-%dT%H:%MZ))" -- "$ARGOCD_SWITCH_FILE" >&2
				git -C "$ARGOCD_REPO_DIR" push "$GIT_REMOTE" "HEAD:${GIT_BRANCH}" >&2
			fi
		fi
		if is_execute; then
			kc -n "$ARGOCD_NAMESPACE" annotate application "$ARGOCD_APP_NAME" argocd.argoproj.io/refresh=hard --overwrite >&2
		else
			would "kubectl annotate application ${ARGOCD_APP_NAME} argocd.argoproj.io/refresh=hard"
		fi
		;;
	direct)
		# Break-glass for when the Git host cannot be reached: stop Argo CD
		# from reverting, then apply the overlay by hand.
		require_vars RANCH_OVERLAYS_DIR
		if ! is_execute; then
			would "kubectl -n ${ARGOCD_NAMESPACE} patch application ${ARGOCD_APP_NAME}: turn automated sync off"
			would "kubectl apply -k ${RANCH_OVERLAYS_DIR%/}/${to}"
			return 0
		fi
		confirm direct "Turn off Argo CD automated sync for ${ARGOCD_APP_NAME} and apply overlays/${to} directly. Git must be brought in line afterwards."
		kc -n "$ARGOCD_NAMESPACE" patch application "$ARGOCD_APP_NAME" --type merge -p '{"spec":{"syncPolicy":{"automated":null}}}' >&2
		kc apply -k "${RANCH_OVERLAYS_DIR%/}/${to}" >&2
		warn "automated sync is OFF for ${ARGOCD_APP_NAME}: commit overlays/${to} to Git and turn it back on"
		;;
	*) die "ACTIVATE_METHOD must be git or direct" ;;
	esac
}

# wait_ranch_replicas N TIMEOUT: both deployments want N replicas and have N ready.
wait_ranch_replicas() {
	local want="$1" timeout="$2" start=$SECONDS d spec ready ok
	while :; do
		ok=1
		for d in radio-web radio-worker; do
			spec="$(kc -n "$RANCH_NAMESPACE" get deployment "$d" -o 'jsonpath={.spec.replicas}' 2>/dev/null || echo '?')"
			ready="$(kc -n "$RANCH_NAMESPACE" get deployment "$d" -o 'jsonpath={.status.readyReplicas}' 2>/dev/null || echo '?')"
			[[ "$spec" == "$want" && "${ready:-0}" == "$want" ]] || ok=0
		done
		((ok)) && return 0
		((SECONDS - start < timeout)) || return 1
		sleep 5
	done
}

# run_reconcile ranch|bristol: `radio -reconcile` in that site's running web
# container. It re-syncs memberships and charges from Stripe, synchronously,
# and exits; no worker is involved. Safe to run any number of times.
run_reconcile() {
	local site="$1"
	local -a cmd
	if [[ "$site" == "ranch" ]]; then
		if [[ -n "${RANCH_RECONCILE_CMD:-}" ]]; then
			split_cmd "$RANCH_RECONCILE_CMD" cmd
		else
			cmd=("${KUBECTL_A[@]}" -n "$RANCH_NAMESPACE" exec deploy/radio-web -c web -- /usr/local/bin/radio -reconcile)
		fi
	else
		if [[ -n "${BRISTOL_RECONCILE_CMD:-}" ]]; then
			split_cmd "$BRISTOL_RECONCILE_CMD" cmd
		else
			cmd=("${BRISTOL_SSH_A[@]}" "${BRISTOL_DOCKER_A[@]}" exec "$BRISTOL_WEB_CONTAINER" /usr/local/bin/radio -reconcile)
		fi
	fi
	if ! is_execute; then
		would "run in the ${site} web container: ${cmd[*]}"
		return 0
	fi
	info "running: ${cmd[*]}"
	if "${cmd[@]}" >&2; then
		info "reconcile finished on ${site}"
	else
		warn "the reconcile failed on ${site}. The site is serving; fix the cause (Stripe key, network) and run it again:"
		warn "  ${cmd[*]}"
		return 1
	fi
}

# lsn_ge SITE A B: true when LSN A >= LSN B
lsn_ge() {
	local r
	[[ "$2" =~ ^[0-9A-F]+/[0-9A-F]+$ && "$3" =~ ^[0-9A-F]+/[0-9A-F]+$ ]] || return 1
	r="$("${1}_sql" "SELECT pg_wal_lsn_diff('${2}'::pg_lsn, '${3}'::pg_lsn) >= 0;")"
	[[ "$r" == "t" ]]
}

# Shell on the Bristol host that writes or removes the fence file.
bristol_fence_script() { # write|remove REASON
	local action="$1" reason="${2:-}"
	if [[ "$action" == "write" ]]; then
		printf '%s run --rm --entrypoint sh -v %q:/fence %q -c %q\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_FENCE_VOLUME" "$BRISTOL_PG_IMAGE" \
			"echo '${reason}' > /fence/FENCED && chmod 0444 /fence/FENCED"
	else
		printf '%s run --rm --entrypoint sh -v %q:/fence %q -c %q\n' "${BRISTOL_DOCKER_A[*]}" "$BRISTOL_FENCE_VOLUME" "$BRISTOL_PG_IMAGE" \
			"rm -f /fence/FENCED"
	fi
}
