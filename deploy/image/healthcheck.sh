#!/bin/sh
# Image HEALTHCHECK. Web and combined modes answer /healthz; a worker-only
# process may not listen at all, so for it "the process is running" is the check.
set -eu
port="${LISTEN_ADDR:-:8080}"
port="${port##*:}"
if curl -fsS --max-time 4 "http://127.0.0.1:${port}/healthz" >/dev/null 2>&1; then
	exit 0
fi
mode="${MODE:-all}"
if tr '\0' ' ' </proc/1/cmdline | grep -Eq -- '-mode[= ]worker'; then mode=worker; fi
if [ "$mode" = "worker" ] && tr '\0' ' ' </proc/1/cmdline | grep -q 'radio'; then
	exit 0
fi
exit 1
