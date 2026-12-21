#!/usr/bin/env bash
# Health endpoint check. Read-only. Nagios-style: exit 0 OK, 2 CRITICAL, 3 UNKNOWN.
#
#   check-health.sh URL [--expect active|inactive|any] [--timeout SECONDS]
#
#   check-health.sh https://example.fm/healthz                    the site: must be 200 and active
#   check-health.sh https://ranch-origin.example.fm/healthz --expect-down
#                                                               the standby: must NOT be serving
#
# --expect-down is the split-brain alarm: it is CRITICAL when the standby's
# own address answers as active while it is supposed to be at zero replicas.
set -euo pipefail

URL=""
EXPECT=active
EXPECT_DOWN=0
TIMEOUT=10
while [[ $# -gt 0 ]]; do
	case "$1" in
	--expect) EXPECT="${2:-}"; shift ;;
	--expect-down) EXPECT_DOWN=1 ;;
	--timeout) TIMEOUT="${2:-}"; shift ;;
	-h | --help)
		sed -n '2,11p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	-*)
		echo "UNKNOWN: unknown option $1"
		exit 3
		;;
	*) URL="$1" ;;
	esac
	shift
done
[[ -n "$URL" ]] || {
	echo "UNKNOWN: a URL is required"
	exit 3
}

body="$(mktemp)"
trap 'rm -f "$body"' EXIT
out="$(curl -sS -o "$body" -w '%{http_code} %{time_total}' --max-time "$TIMEOUT" "$URL" 2>/dev/null)" || out="000 0"
code="${out%% *}"
secs="${out##* }"
state=unknown
if [[ "$code" == "200" ]]; then
	if grep -Eq '"active"[[:space:]]*:[[:space:]]*true' "$body"; then
		state=active
	elif grep -Eq '"active"[[:space:]]*:[[:space:]]*false' "$body"; then
		state=inactive
	fi
fi
perf="time=${secs}s"

if ((EXPECT_DOWN)); then
	if [[ "$state" == "active" ]]; then
		echo "CRITICAL: ${URL} answers as the ACTIVE site but is expected to be down (two active sites?) | $perf"
		exit 2
	fi
	echo "OK: ${URL} is not serving as active (HTTP ${code}) | $perf"
	exit 0
fi

if [[ "$code" != "200" ]]; then
	echo "CRITICAL: ${URL} answered HTTP ${code} | $perf"
	exit 2
fi
if ! grep -Eq '"ok"[[:space:]]*:[[:space:]]*true' "$body"; then
	echo "CRITICAL: ${URL} answered 200 without ok:true | $perf"
	exit 2
fi
if [[ "$EXPECT" != "any" && "$state" != "$EXPECT" ]]; then
	echo "CRITICAL: ${URL} is ${state}, expected ${EXPECT} | $perf"
	exit 2
fi
echo "OK: ${URL} healthy, ${state} | $perf"
