#!/bin/sh
# Container entrypoint: a site guard in front of the binary.
#
# The guard is what "fences" a site. It refuses to start the application when
#   1. the fence file exists (written by deploy/failover when this site was
#      taken out of service), or
#   2. this site is configured active (SITE_ACTIVE=true) but the other site
#      already answers its health endpoint with "active":true.
# Both checks are optional: with FENCE_FILE absent and PEER_HEALTH_URL unset
# the binary starts straight away (local development, CI).
#
# Settings (read here, not by the binary):
#   FENCE_FILE          path of the fence marker        (default /fence/FENCED)
#   PEER_HEALTH_URL     the other site's /healthz, reached through that site's
#                       own tunnel hostname             (default: none)
#   PEER_CHECK_RETRIES  attempts when the peer cannot be asked at all before
#                       giving up and exiting           (default 0 = for ever)
#   FENCE_HOLD_SECONDS  pause before exiting when fenced, so a restart policy
#                       does not spin                   (default 60)
set -eu

FENCE_FILE="${FENCE_FILE:-/fence/FENCED}"
PEER_HEALTH_URL="${PEER_HEALTH_URL:-}"
PEER_CHECK_RETRIES="${PEER_CHECK_RETRIES:-0}"
FENCE_HOLD_SECONDS="${FENCE_HOLD_SECONDS:-60}"

log() { echo "site-guard: $*" >&2; }

refuse() {
	log "$*"
	log "not starting. See deploy/failover/RUNBOOK.md."
	sleep "$FENCE_HOLD_SECONDS"
	exit 78
}

is_true() {
	case "$1" in 1 | t | T | true | TRUE | True) return 0 ;; *) return 1 ;; esac
}

if [ -e "$FENCE_FILE" ]; then
	refuse "fence file $FENCE_FILE exists: this site was fenced ($(head -c 200 "$FENCE_FILE" 2>/dev/null || true))"
fi

# SITE_ACTIVE defaults to true in the binary, so an unset value counts as active.
if [ -n "$PEER_HEALTH_URL" ] && is_true "${SITE_ACTIVE:-true}"; then
	attempt=0
	while :; do
		attempt=$((attempt + 1))
		body=/tmp/peer-health.$$
		code=$(curl -sS -o "$body" -w '%{http_code}' --max-time 10 "$PEER_HEALTH_URL" 2>/dev/null) || code=000
		if [ "$code" = "200" ] && grep -Eq '"active"[[:space:]]*:[[:space:]]*true' "$body"; then
			rm -f "$body"
			refuse "the other site ($PEER_HEALTH_URL) is serving as the active site"
		fi
		rm -f "$body"
		if [ "$code" != "000" ]; then
			# Any HTTP answer (a 200 with active:false, or Cloudflare's 5xx for
			# a tunnel with nothing behind it) means the peer is not active.
			log "peer answered HTTP $code and is not active; starting"
			break
		fi
		# No answer at all: this site cannot reach the internet, so it cannot
		# tell. Starting blind is how two primaries happen, so wait.
		if [ "$PEER_CHECK_RETRIES" -gt 0 ] && [ "$attempt" -ge "$PEER_CHECK_RETRIES" ]; then
			refuse "could not ask the other site after $attempt attempts"
		fi
		log "cannot reach $PEER_HEALTH_URL (attempt $attempt); retrying in 15s"
		sleep 15
	done
fi

exec /usr/local/bin/radio "$@"
