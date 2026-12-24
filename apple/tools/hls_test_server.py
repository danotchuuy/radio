#!/usr/bin/env python3
"""A local stand-in for the edge Worker, for the resource-loader test.

Serves one directory made by make_test_stream.sh at /hls/test/, with the Worker's rules:

- The playlist and the key need `Authorization: Bearer <TOKEN>` (the play token); `st` is ignored.
- Segments accept the bearer play token, or `?st=<SEGMENT TOKEN>` when there is no header.
- A segment token sent as a bearer is refused (403), and so is a play token in `st` (403).

A token is `<TOKEN>` or `<TOKEN>.<unix expiry>`, so expiry can be tested.
Each request is logged with whether and how it was authorised.

  python3 hls_test_server.py DIR [--port 8765] [--token X] [--segment-token S]
"""
import argparse
import http.server
import os
import re
import sys
import threading
import time
from urllib.parse import parse_qs, urlparse

ap = argparse.ArgumentParser()
ap.add_argument("dir")
ap.add_argument("--port", type=int, default=8765)
ap.add_argument("--token", default="X", help="the play token")
ap.add_argument("--segment-token", default="S", help="the segment token")
ap.add_argument("--burst", type=float, default=0, help="segment bucket size like the Worker's RATE_BURST (0: no limit)")
ap.add_argument("--speed", type=float, default=2, help="refill, in times real time, like RATE_SPEED")
ap.add_argument("--segment-seconds", type=float, default=6)
args = ap.parse_args()
ROOT = os.path.abspath(args.dir)
PATH = re.compile(r"^/hls/test/(index\.m3u8|key|seg_\d{5}\.ts)$")
BUCKET = {"tokens": None, "at": 0.0}
LOCK = threading.Lock()


def take_segment():
    """The Worker's token bucket (edge/src/ratelimit.ts), one bucket for the whole server.
    Returns 0 when allowed, else seconds to wait."""
    if args.burst <= 0:
        return 0
    rate = args.speed / args.segment_seconds
    with LOCK:
        now = time.time()
        if BUCKET["tokens"] is None:
            BUCKET["tokens"] = args.burst
        else:
            BUCKET["tokens"] = min(args.burst, BUCKET["tokens"] + (now - BUCKET["at"]) * rate)
        BUCKET["at"] = now
        if BUCKET["tokens"] >= 1:
            BUCKET["tokens"] -= 1
            return 0
        return max(1, int((1 - BUCKET["tokens"]) / rate + 0.999))


TYPES = {"m3u8": "application/vnd.apple.mpegurl", "ts": "video/mp2t", "key": "application/octet-stream"}


def check(tok, want):
    """(ok, kind) where kind is "play", "segment" or None (unknown)."""
    base, _, exp = tok.rpartition(".")
    if not (base and exp.isdigit()):
        base, exp = tok, None
    kind = {args.token: "play", args.segment_token: "segment"}.get(base)
    if kind is None:
        return False, None, "bad token"
    if exp is not None and time.time() >= int(exp):
        return False, kind, "%s token expired %ds ago" % (kind, time.time() - int(exp))
    left = "" if exp is None else " (expires in %ds)" % (int(exp) - time.time())
    return kind == want, kind, kind + left


class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *a):
        sys.stdout.write("%s %s\n" % (time.strftime("%H:%M:%S"), fmt % a))
        sys.stdout.flush()

    def deny(self, code, why, extra=None):
        name = {401: "unauthenticated", 403: "forbidden", 404: "not_found", 429: "rate_limited"}.get(code, "error")
        body = ('{"error":{"code":"%s","message":"%s"}}' % (name, why)).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        for k, v in (extra or {}).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)
        self.log_message("DENY %s %s: %s (ua=%s)", code, self.path, why, self.headers.get("User-Agent"))

    def do_GET(self):
        u = urlparse(self.path)
        m = PATH.match(u.path)
        if not m:
            return self.deny(404, "not found")
        name = m.group(1)
        auth = self.headers.get("Authorization", "")
        how = None
        if auth.startswith("Bearer "):
            ok, kind, how = check(auth[7:], "play")
            if not ok:
                if kind == "segment":
                    return self.deny(403, "a segment token is not a bearer token")
                return self.deny(401, "bearer: " + how)
            how = "bearer " + how
        elif name.startswith("seg_") and "st" in parse_qs(u.query):
            ok, kind, how = check(parse_qs(u.query)["st"][0], "segment")
            if not ok:
                if kind == "play":
                    return self.deny(403, "a play token is not accepted in st")
                return self.deny(401, "st: " + how)
            how = "st " + how
        else:
            return self.deny(401, "no token (Authorization=%r)" % auth)
        if name.startswith("seg_"):
            wait = take_segment()
            if wait:
                return self.deny(429, "rate limited, retry after %ds" % wait, {"Retry-After": str(wait)})
        with open(os.path.join(ROOT, name), "rb") as f:
            data = f.read()
        start, end, code = 0, len(data) - 1, 200
        rng = self.headers.get("Range")
        if rng:
            a, _, b = rng.removeprefix("bytes=").partition("-")
            start = int(a or 0)
            end = int(b) if b else end
            code = 206
        chunk = data[start:end + 1]
        self.send_response(code)
        self.send_header("Content-Type", TYPES.get(name.rsplit(".", 1)[-1], TYPES["key"]))
        self.send_header("Content-Length", str(len(chunk)))
        self.send_header("Accept-Ranges", "bytes")
        if code == 206:
            self.send_header("Content-Range", "bytes %d-%d/%d" % (start, end, len(data)))
        self.end_headers()
        self.wfile.write(chunk)
        self.log_message("OK %s %s via %s range=%s ua=%s", code, name, how, rng, self.headers.get("User-Agent", "")[:40])


http.server.ThreadingHTTPServer(("127.0.0.1", args.port), H).serve_forever()
