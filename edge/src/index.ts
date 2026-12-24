// Edge Worker in front of the media bucket.
//
//   GET /hls/{trackId}/index.m3u8     playback token required
//   GET /hls/{trackId}/key            playback token required
//   GET /hls/{trackId}/seg_NNNNN.ts   playback token or segment token required, rate limited
//   GET /previews/{trackId}.mp3       public 30-second clip
//   GET /art/{uuid}.{jpg|png|webp}    public artwork
//
// Anything else is 404, including every other key in the bucket: the private
// masters under originals/ cannot be reached through this Worker at all.
//
// The token arrives in `Authorization: Bearer`, is verified on every request
// with the site's Ed25519 public key, and must name the track in the path. No
// request is made to the site, so playback continues while the site is down.
//
// Native players (AVPlayer) cannot add a header to segment requests, so a
// segment may instead carry a segment token in the query, `?st=`: signed the
// same way, with `scp: "seg"`, for the same session and track. It opens
// segments only, and a segment token is never accepted as a bearer token, so
// one seen in a log cannot fetch the key: the segments stay encrypted.

import { bearerToken, importPublicKey, verifyToken } from "./token";
import { SegmentLimiter, rateConfig } from "./ratelimit";

export interface Env {
  MEDIA: R2Bucket;
  TOKEN_PUBLIC_KEY: string;
  TOKEN_ISSUER: string;
  SITE_ORIGIN: string;
  SEGMENT_SECONDS?: string;
  RATE_BURST?: string;
  RATE_SPEED?: string;
}

const UUID = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const HLS = new RegExp(`^/hls/(${UUID})/(index\\.m3u8|key|seg_\\d{5}\\.ts)$`);
const PREVIEW = new RegExp(`^/previews/${UUID}\\.mp3$`);
const ART = new RegExp(`^/art/${UUID}\\.(jpg|png|webp)$`);

const CONTENT_TYPES: Record<string, string> = {
  m3u8: "application/vnd.apple.mpegurl",
  ts: "video/mp2t",
  mp3: "audio/mpeg",
  jpg: "image/jpeg",
  png: "image/png",
  webp: "image/webp",
};

const PROTECTED_CACHE = "private, no-store";
// A preview keeps its URL if a track is converted again, so it is cached for
// a day rather than forever. Artwork keys are random and never reused.
const PREVIEW_CACHE = "public, max-age=86400";
const ART_CACHE = "public, max-age=31536000, immutable";

// Per isolate: the imported key (keyed by its configured value) and the
// rate-limit buckets.
let cachedKey: { source: string; key: Promise<CryptoKey> } | undefined;
const limiter = new SegmentLimiter();

function publicKey(env: Env): Promise<CryptoKey> {
  if (!cachedKey || cachedKey.source !== env.TOKEN_PUBLIC_KEY) {
    cachedKey = { source: env.TOKEN_PUBLIC_KEY, key: importPublicKey(env.TOKEN_PUBLIC_KEY) };
  }
  return cachedKey.key;
}

/** CORS headers: only the configured site origin is ever allowed. */
function corsHeaders(request: Request, env: Env): Headers {
  const h = new Headers({ Vary: "Origin" });
  const origin = request.headers.get("Origin");
  if (origin && env.SITE_ORIGIN && origin === env.SITE_ORIGIN) {
    h.set("Access-Control-Allow-Origin", origin);
    h.set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Retry-After");
  }
  return h;
}

function errorResponse(status: number, code: string, message: string, cors: Headers, extra?: Record<string, string>): Response {
  const headers = new Headers(cors);
  headers.set("Content-Type", "application/json; charset=utf-8");
  headers.set("Cache-Control", "no-store");
  for (const [k, v] of Object.entries(extra ?? {})) headers.set(k, v);
  return new Response(JSON.stringify({ error: { code, message } }), { status, headers });
}

function preflight(request: Request, env: Env, cors: Headers): Response {
  const headers = new Headers(cors);
  if (headers.has("Access-Control-Allow-Origin")) {
    headers.set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS");
    headers.set("Access-Control-Allow-Headers", "Authorization, Range");
    headers.set("Access-Control-Max-Age", "86400");
  }
  return new Response(null, { status: 204, headers });
}

/** Streams one object, honouring Range (needed for seeking in previews). */
async function serve(request: Request, env: Env, key: string, cacheControl: string, cors: Headers): Promise<Response> {
  const headers = new Headers(cors);
  headers.set("Cache-Control", cacheControl);
  headers.set("X-Content-Type-Options", "nosniff");
  headers.set("Accept-Ranges", "bytes");
  const ext = key.slice(key.lastIndexOf(".") + 1);
  headers.set("Content-Type", CONTENT_TYPES[ext] ?? "application/octet-stream");

  if (request.method === "HEAD") {
    const head = await env.MEDIA.head(key);
    if (!head) return errorResponse(404, "not_found", "Not found.", cors);
    headers.set("Content-Length", String(head.size));
    headers.set("ETag", head.httpEtag);
    return new Response(null, { status: 200, headers });
  }

  const wantsRange = request.headers.has("Range");
  let object: R2ObjectBody | null;
  try {
    object = await env.MEDIA.get(key, wantsRange ? { range: request.headers } : undefined);
  } catch {
    // R2 rejects a Range it cannot satisfy.
    return errorResponse(416, "bad_range", "The requested range cannot be served.", cors);
  }
  if (!object) return errorResponse(404, "not_found", "Not found.", cors);

  headers.set("ETag", object.httpEtag);
  const range = object.range as { offset?: number; length?: number; suffix?: number } | undefined;
  if (wantsRange && range) {
    const offset = range.offset ?? (range.suffix !== undefined ? Math.max(0, object.size - range.suffix) : 0);
    const length = range.length ?? object.size - offset;
    if (length < object.size) {
      headers.set("Content-Range", `bytes ${offset}-${offset + length - 1}/${object.size}`);
      headers.set("Content-Length", String(length));
      return new Response(object.body, { status: 206, headers });
    }
  }
  headers.set("Content-Length", String(object.size));
  return new Response(object.body, { status: 200, headers });
}

export async function handle(request: Request, env: Env, nowMs: number = Date.now()): Promise<Response> {
  const cors = corsHeaders(request, env);
  const url = new URL(request.url);
  const path = url.pathname;

  const hls = HLS.exec(path);
  const isPublic = !hls && (PREVIEW.test(path) || ART.test(path));
  if (!hls && !isPublic) return errorResponse(404, "not_found", "Not found.", cors);

  if (request.method === "OPTIONS") return preflight(request, env, cors);
  if (request.method !== "GET" && request.method !== "HEAD") {
    return errorResponse(405, "method_not_allowed", "Method not allowed.", cors, { Allow: "GET, HEAD, OPTIONS" });
  }

  const key = path.slice(1);
  if (isPublic) {
    return serve(request, env, key, path.startsWith("/art/") ? ART_CACHE : PREVIEW_CACHE, cors);
  }

  // --- token-protected: playlist, key, segments ---
  const [, trackId, file] = hls as unknown as [string, string, string];
  const unauthorized = (message: string) =>
    errorResponse(401, "unauthenticated", message, cors, { "WWW-Authenticate": 'Bearer realm="media"' });

  const isSegment = file.startsWith("seg_");
  let token = bearerToken(request);
  const fromQuery = !token && isSegment && url.searchParams.has("st");
  if (fromQuery) token = url.searchParams.get("st");
  if (!token) return unauthorized("A playback token is required.");

  let verifyKey: CryptoKey;
  try {
    verifyKey = await publicKey(env);
  } catch {
    // Misconfigured: fail closed, and say so only in general terms.
    cachedKey = undefined;
    return errorResponse(503, "unavailable", "Playback is not available right now.", cors);
  }
  const result = await verifyToken(token, verifyKey, env.TOKEN_ISSUER, Math.floor(nowMs / 1000));
  if (!result.ok) {
    return unauthorized(result.reason === "expired" ? "The playback token has expired." : "The playback token is not valid.");
  }
  if (result.claims.trk !== trackId) {
    return errorResponse(403, "forbidden", "This token is for another track.", cors);
  }
  const segmentScope = result.claims.scp === "seg";
  if (fromQuery !== segmentScope || (result.claims.scp !== undefined && !segmentScope)) {
    // A play token in a URL, or a segment token in the header.
    return errorResponse(403, "forbidden", fromQuery ? "Only a segment token is accepted in the URL." : "A segment token opens segments only.", cors);
  }

  if (isSegment && request.method === "GET") {
    const wait = limiter.take(result.claims.sid, rateConfig(env), nowMs);
    if (wait > 0) {
      return errorResponse(429, "rate_limited", "Segments are being requested faster than they can be played.", cors, {
        "Retry-After": String(wait),
      });
    }
  }
  return serve(request, env, key, PROTECTED_CACHE, cors);
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    try {
      return await handle(request, env);
    } catch (err) {
      console.error("unhandled", err instanceof Error ? err.message : err);
      return errorResponse(500, "internal", "Something went wrong.", corsHeaders(request, env));
    }
  },
} satisfies ExportedHandler<Env>;
