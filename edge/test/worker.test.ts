import { SELF, env as testEnv } from "cloudflare:test";
import { beforeAll, describe, expect, it } from "vitest";
import { handle } from "../src/index";
import type { Env } from "../src/index";
import { NOW_MS, OTHER_TRACK, TRACK, claims, sign, vector } from "./helpers";

const env = testEnv as unknown as Env;
const SITE = "https://radio.test";
const BASE = "https://media.radio.test";
const ART_KEY = "art/55555555-5555-4555-8555-555555555555.png";

const PLAYLIST = '#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI="key"\n#EXTINF:6.0,\nseg_00000.ts\n#EXT-X-ENDLIST\n';
const KEY_BYTES = new Uint8Array(16).map((_, i) => i + 1);
const PREVIEW = new Uint8Array(1000).map((_, i) => i % 251);

async function seed() {
  await env.MEDIA.put(`hls/${TRACK}/index.m3u8`, PLAYLIST);
  await env.MEDIA.put(`hls/${TRACK}/key`, KEY_BYTES);
  for (let i = 0; i < 12; i++) {
    await env.MEDIA.put(`hls/${TRACK}/seg_${String(i).padStart(5, "0")}.ts`, `segment-${i}`);
  }
  await env.MEDIA.put(`hls/${OTHER_TRACK}/index.m3u8`, "other playlist");
  await env.MEDIA.put(`hls/${OTHER_TRACK}/key`, "other-key-bytes!");
  await env.MEDIA.put(`originals/${TRACK}/source`, "the private master");
  await env.MEDIA.put(`previews/${TRACK}.mp3`, PREVIEW);
  await env.MEDIA.put(ART_KEY, "png-bytes");
}

// Reads the whole body so no stream from R2 is left open when a test only
// looks at the status.
async function buffered(r: Response): Promise<Response> {
  return new Response(r.status === 204 ? null : await r.arrayBuffer(), { status: r.status, headers: r.headers });
}

async function get(path: string, opts: { token?: string; headers?: Record<string, string>; method?: string; now?: number } = {}) {
  const headers: Record<string, string> = { ...(opts.headers ?? {}) };
  if (opts.token) headers.Authorization = `Bearer ${opts.token}`;
  return buffered(await handle(new Request(BASE + path, { method: opts.method ?? "GET", headers }), env, opts.now ?? NOW_MS));
}

const text = async (r: Response) => new TextDecoder().decode(await r.arrayBuffer());

const errorCode = async (r: Response) => ((await r.json()) as { error: { code: string } }).error.code;

describe("token-protected HLS", () => {
  beforeAll(seed);

  it("serves the playlist, key and segments for the token signed by the Go application", async () => {
    const playlist = await get(`/hls/${TRACK}/index.m3u8`, { token: vector.token });
    expect(playlist.status).toBe(200);
    expect(await text(playlist)).toBe(PLAYLIST);
    expect(playlist.headers.get("Content-Type")).toBe("application/vnd.apple.mpegurl");
    expect(playlist.headers.get("Cache-Control")).toBe("private, no-store");

    const key = await get(`/hls/${TRACK}/key`, { token: vector.token });
    expect(key.status).toBe(200);
    expect(new Uint8Array(await key.arrayBuffer())).toEqual(KEY_BYTES);
    expect(key.headers.get("Cache-Control")).toBe("private, no-store");
    expect(key.headers.get("Content-Type")).toBe("application/octet-stream");

    const seg = await get(`/hls/${TRACK}/seg_00003.ts`, { token: vector.token });
    expect(seg.status).toBe(200);
    expect(await text(seg)).toBe("segment-3");
    expect(seg.headers.get("Content-Type")).toBe("video/mp2t");
    expect(seg.headers.get("Cache-Control")).toBe("private, no-store");
  });

  it("requires a token on every protected path", async () => {
    for (const file of ["index.m3u8", "key", "seg_00000.ts"]) {
      const r = await get(`/hls/${TRACK}/${file}`);
      expect(r.status, file).toBe(401);
      expect(r.headers.get("WWW-Authenticate")).toContain("Bearer");
      expect(r.headers.get("Cache-Control")).toBe("no-store");
      expect(await errorCode(r)).toBe("unauthenticated");
    }
  });

  it("does not accept the token anywhere but the Authorization header", async () => {
    const t = await sign(claims());
    expect((await get(`/hls/${TRACK}/key?token=${t}`)).status).toBe(401);
    expect((await get(`/hls/${TRACK}/key`, { headers: { Cookie: `token=${t}` } })).status).toBe(401);
    expect((await get(`/hls/${TRACK}/key`, { headers: { Authorization: `Basic ${t}` } })).status).toBe(401);
  });

  it("accepts a segment token in the URL, for segments only (native players)", async () => {
    const c = claims();
    const st = await sign({ ...c, scp: "seg" });
    const play = await sign(c);

    const seg = await get(`/hls/${TRACK}/seg_00001.ts?st=${st}`);
    expect(seg.status).toBe(200);
    expect(await text(seg)).toBe("segment-1");
    expect(seg.headers.get("Cache-Control")).toBe("private, no-store");

    // Never the playlist or the key, whose bearer token stays the protection.
    expect((await get(`/hls/${TRACK}/key?st=${st}`)).status).toBe(401);
    expect((await get(`/hls/${TRACK}/index.m3u8?st=${st}`)).status).toBe(401);
    // A segment token is not a bearer token, anywhere.
    for (const file of ["key", "index.m3u8", "seg_00001.ts"]) {
      const r = await get(`/hls/${TRACK}/${file}`, { token: st });
      expect(r.status, file).toBe(403);
      expect(await errorCode(r)).toBe("forbidden");
    }
    // A play token is not put in a URL.
    expect((await get(`/hls/${TRACK}/seg_00001.ts?st=${play}`)).status).toBe(403);
    // Unknown scopes open nothing.
    expect((await get(`/hls/${TRACK}/key`, { token: await sign({ ...claims(), scp: "all" }) })).status).toBe(403);
    // The header wins when both are sent.
    expect((await get(`/hls/${TRACK}/seg_00001.ts?st=${st}`, { token: play })).status).toBe(200);
  });

  it("checks a segment token like any other", async () => {
    const cases: Record<string, string> = {
      "another key": await sign({ ...claims(), scp: "seg" }, { seed: new Uint8Array(32).fill(9) }),
      expired: await sign({ ...claims({ exp: NOW_MS / 1000 - 1 }), scp: "seg" }),
      "another issuer": await sign({ ...claims({ iss: "https://elsewhere.test" }), scp: "seg" }),
      "scope not a string": await sign({ ...claims(), scp: 1 }),
      empty: "",
    };
    for (const [name, st] of Object.entries(cases)) {
      expect((await get(`/hls/${TRACK}/seg_00001.ts?st=${st}`)).status, name).toBe(401);
    }
    const other = await sign({ ...claims({ trk: OTHER_TRACK }), scp: "seg" });
    expect((await get(`/hls/${TRACK}/seg_00001.ts?st=${other}`)).status).toBe(403);
  });

  it("rejects invalid tokens", async () => {
    const cases: Record<string, string> = {
      garbage: "not-a-token",
      "another key": await sign(claims(), { seed: new Uint8Array(32).fill(9) }),
      "another issuer": await sign(claims({ iss: "https://elsewhere.test" })),
      expired: await sign(claims({ exp: NOW_MS / 1000 - 1 })),
      "expires this second": await sign(claims({ exp: NOW_MS / 1000 })),
      "alg none": await sign(claims(), { header: { alg: "none" } }),
      truncated: vector.token.slice(0, -4),
    };
    for (const [name, token] of Object.entries(cases)) {
      const r = await get(`/hls/${TRACK}/key`, { token });
      expect(r.status, name).toBe(401);
      expect(await text(r), name).not.toContain("\u0001\u0002"); // never the key bytes
    }
  });

  it("stops serving the moment a token expires", async () => {
    const exp = NOW_MS / 1000 + 600;
    const t = await sign(claims({ exp }));
    expect((await get(`/hls/${TRACK}/key`, { token: t, now: (exp - 1) * 1000 })).status).toBe(200);
    expect((await get(`/hls/${TRACK}/key`, { token: t, now: exp * 1000 })).status).toBe(401);
  });

  it("refuses a valid token for a different track", async () => {
    // The Go token is for TRACK; it must not open OTHER_TRACK.
    for (const file of ["index.m3u8", "key"]) {
      const r = await get(`/hls/${OTHER_TRACK}/${file}`, { token: vector.token });
      expect(r.status).toBe(403);
      expect(await errorCode(r)).toBe("forbidden");
    }
    const other = await sign(claims({ trk: OTHER_TRACK }));
    expect((await get(`/hls/${TRACK}/key`, { token: other })).status).toBe(403);
    expect((await get(`/hls/${OTHER_TRACK}/key`, { token: other })).status).toBe(200);
    // Track ids are matched exactly as the application writes them (lower case).
    const lettered = "abcdefab-cdef-4abc-8def-abcdefabcdef";
    await env.MEDIA.put(`hls/${lettered}/key`, "lettered-key");
    const t = await sign(claims({ trk: lettered }));
    expect((await get(`/hls/${lettered}/key`, { token: t })).status).toBe(200);
    expect((await get(`/hls/${lettered.toUpperCase()}/key`, { token: t })).status).toBe(404);
    expect((await get(`/hls/${lettered}/key`, { token: await sign(claims({ trk: lettered.toUpperCase() })) })).status).toBe(403);
  });

  it("answers 404 for a missing object, only after the token checks", async () => {
    const missing = "66666666-6666-4666-8666-666666666666";
    expect((await get(`/hls/${missing}/index.m3u8`)).status).toBe(401);
    expect((await get(`/hls/${missing}/index.m3u8`, { token: vector.token })).status).toBe(403);
    const t = await sign(claims({ trk: missing }));
    expect((await get(`/hls/${missing}/index.m3u8`, { token: t })).status).toBe(404);
  });

  it("fails closed when the public key is not configured", async () => {
    const t = await sign(claims());
    for (const bad of ["", "AAAA", "not base64 at all!"]) {
      const r = await handle(
        new Request(`${BASE}/hls/${TRACK}/key`, { headers: { Authorization: `Bearer ${t}` } }),
        { ...env, TOKEN_PUBLIC_KEY: bad },
        NOW_MS,
      );
      expect(r.status).toBe(503);
    }
    // And with no issuer configured nothing verifies.
    const r = await handle(
      new Request(`${BASE}/hls/${TRACK}/key`, { headers: { Authorization: `Bearer ${t}` } }),
      { ...env, TOKEN_ISSUER: "" },
      NOW_MS,
    );
    expect(r.status).toBe(401);
  });

  it("supports HEAD with the same checks", async () => {
    expect((await get(`/hls/${TRACK}/key`, { method: "HEAD" })).status).toBe(401);
    const r = await get(`/hls/${TRACK}/key`, { method: "HEAD", token: vector.token });
    expect(r.status).toBe(200);
    expect(r.headers.get("Content-Length")).toBe("16");
    expect(await text(r)).toBe("");
  });
});

describe("what is not reachable", () => {
  beforeAll(seed);

  it("never serves the private masters or anything outside the known paths", async () => {
    const t = vector.token;
    for (const path of [
      `/originals/${TRACK}/source`,
      `/hls/${TRACK}/../../originals/${TRACK}/source`,
      `/hls/${TRACK}/%2e%2e/%2e%2e/originals/${TRACK}/source`,
      `/hls/${TRACK}/source`,
      `/hls/${TRACK}/enc.key`,
      `/hls/${TRACK}/seg_1.ts`,
      `/hls/${TRACK}/seg_00000.ts/extra`,
      `/hls/${TRACK}/`,
      `/hls/`,
      `/previews/${TRACK}`,
      `/previews/${TRACK}.mp3/x`,
      `/art/${TRACK}.svg`,
      `/art/../originals/${TRACK}/source`,
      `//hls/${TRACK}/key`,
      `/`,
    ]) {
      const r = await get(path, { token: t });
      expect(r.status, path).toBe(404);
      expect(await text(r), path).not.toContain("private master");
    }
  });

  it("allows only GET, HEAD and OPTIONS", async () => {
    for (const method of ["POST", "PUT", "DELETE", "PATCH"]) {
      const r = await get(`/hls/${TRACK}/key`, { method, token: vector.token });
      expect(r.status, method).toBe(405);
    }
    expect(await env.MEDIA.head(`hls/${TRACK}/key`)).not.toBeNull();
  });
});

describe("public previews and artwork", () => {
  beforeAll(seed);

  it("serves previews without a token, cacheable", async () => {
    const r = await get(`/previews/${TRACK}.mp3`);
    expect(r.status).toBe(200);
    expect(r.headers.get("Content-Type")).toBe("audio/mpeg");
    expect(r.headers.get("Cache-Control")).toBe("public, max-age=86400");
    expect(r.headers.get("Accept-Ranges")).toBe("bytes");
    expect(new Uint8Array(await r.arrayBuffer())).toEqual(PREVIEW);
  });

  it("serves byte ranges of a preview, for seeking", async () => {
    const r = await get(`/previews/${TRACK}.mp3`, { headers: { Range: "bytes=100-199" } });
    expect(r.status).toBe(206);
    expect(r.headers.get("Content-Range")).toBe("bytes 100-199/1000");
    expect(r.headers.get("Content-Length")).toBe("100");
    expect(new Uint8Array(await r.arrayBuffer())).toEqual(PREVIEW.slice(100, 200));

    const open = await get(`/previews/${TRACK}.mp3`, { headers: { Range: "bytes=900-" } });
    expect(open.status).toBe(206);
    expect(open.headers.get("Content-Range")).toBe("bytes 900-999/1000");
    expect((await open.arrayBuffer()).byteLength).toBe(100);

    const suffix = await get(`/previews/${TRACK}.mp3`, { headers: { Range: "bytes=-50" } });
    expect(suffix.status).toBe(206);
    expect(suffix.headers.get("Content-Range")).toBe("bytes 950-999/1000");
    expect(new Uint8Array(await suffix.arrayBuffer())).toEqual(PREVIEW.slice(950));
  });

  it("serves artwork without a token, cached for a long time", async () => {
    const r = await get(`/${ART_KEY}`);
    expect(r.status).toBe(200);
    expect(r.headers.get("Content-Type")).toBe("image/png");
    expect(r.headers.get("Cache-Control")).toBe("public, max-age=31536000, immutable");
    expect(r.headers.get("X-Content-Type-Options")).toBe("nosniff");
    expect(await text(r)).toBe("png-bytes");
  });

  it("answers 404 for unknown previews and artwork", async () => {
    expect((await get(`/previews/${OTHER_TRACK}.mp3`)).status).toBe(404);
    expect((await get(`/art/66666666-6666-4666-8666-666666666666.jpg`)).status).toBe(404);
  });
});

describe("CORS", () => {
  beforeAll(seed);

  it("allows the site's origin and no other", async () => {
    const ok = await get(`/hls/${TRACK}/key`, { token: vector.token, headers: { Origin: SITE } });
    expect(ok.status).toBe(200);
    expect(ok.headers.get("Access-Control-Allow-Origin")).toBe(SITE);
    expect(ok.headers.get("Vary")).toContain("Origin");

    for (const origin of ["https://evil.test", "https://radio.test.evil.test", "http://radio.test", "null"]) {
      const r = await get(`/hls/${TRACK}/key`, { token: vector.token, headers: { Origin: origin } });
      expect(r.headers.get("Access-Control-Allow-Origin"), origin).toBeNull();
    }
    // Errors carry the header too, so the player can read why it failed.
    const denied = await get(`/hls/${TRACK}/key`, { headers: { Origin: SITE } });
    expect(denied.status).toBe(401);
    expect(denied.headers.get("Access-Control-Allow-Origin")).toBe(SITE);
  });

  it("answers the preflight hls.js triggers by sending Authorization", async () => {
    const r = await get(`/hls/${TRACK}/seg_00000.ts`, {
      method: "OPTIONS",
      headers: { Origin: SITE, "Access-Control-Request-Method": "GET", "Access-Control-Request-Headers": "authorization" },
    });
    expect(r.status).toBe(204);
    expect(r.headers.get("Access-Control-Allow-Origin")).toBe(SITE);
    expect(r.headers.get("Access-Control-Allow-Headers")).toMatch(/Authorization/i);
    expect(r.headers.get("Access-Control-Allow-Methods")).toContain("GET");

    const other = await get(`/hls/${TRACK}/seg_00000.ts`, { method: "OPTIONS", headers: { Origin: "https://evil.test" } });
    expect(other.headers.get("Access-Control-Allow-Origin")).toBeNull();
    expect(other.headers.get("Access-Control-Allow-Headers")).toBeNull();
  });

  it("never uses a wildcard", async () => {
    for (const path of [`/previews/${TRACK}.mp3`, `/${ART_KEY}`, `/nothing`]) {
      const r = await get(path, { headers: { Origin: "https://evil.test" } });
      expect(r.headers.get("Access-Control-Allow-Origin")).toBeNull();
    }
  });
});

describe("segment rate limit (test config: burst 5, twice real time, 6-second segments)", () => {
  beforeAll(seed);
  const seg = (i: number) => `/hls/${TRACK}/seg_${String(i).padStart(5, "0")}.ts`;

  it("slows a session that pulls segments faster than it could play them", async () => {
    const token = await sign(claims());
    for (let i = 0; i < 5; i++) expect((await get(seg(i), { token })).status).toBe(200);

    const limited = await get(seg(5), { token, headers: { Origin: SITE } });
    expect(limited.status).toBe(429);
    expect(limited.headers.get("Retry-After")).toBe("3");
    expect(limited.headers.get("Access-Control-Allow-Origin")).toBe(SITE);
    expect(await errorCode(limited)).toBe("rate_limited");

    // The playlist and key are not counted, and other sessions are unaffected.
    expect((await get(`/hls/${TRACK}/index.m3u8`, { token })).status).toBe(200);
    expect((await get(`/hls/${TRACK}/key`, { token })).status).toBe(200);
    expect((await get(seg(5), { token: await sign(claims()) })).status).toBe(200);

    // After the wait it is served again: one segment per 3 seconds.
    expect((await get(seg(5), { token, now: NOW_MS + 3000 })).status).toBe(200);
    expect((await get(seg(6), { token, now: NOW_MS + 3000 })).status).toBe(429);
  });

  it("counts segment-token requests against the same session", async () => {
    const c = claims();
    const bearer = await sign(c);
    const st = await sign({ ...c, scp: "seg" });
    // Burst 5, shared whichever way the token comes.
    for (let i = 0; i < 5; i++) {
      const r = i % 2 ? await get(seg(i), { token: bearer }) : await get(`${seg(i)}?st=${st}`);
      expect(r.status, `segment ${i}`).toBe(200);
    }
    expect((await get(`${seg(5)}?st=${st}`)).status).toBe(429);
    expect((await get(seg(5), { token: bearer })).status).toBe(429);
  });

  it("follows the session, not the token: a refreshed token does not reset it", async () => {
    const c = claims();
    const first = await sign(c);
    for (let i = 0; i < 5; i++) expect((await get(seg(i), { token: first })).status).toBe(200);
    const refreshed = await sign({ ...c, iat: NOW_MS / 1000, exp: NOW_MS / 1000 + 1200 });
    expect(refreshed).not.toBe(first);
    expect((await get(seg(5), { token: refreshed })).status).toBe(429);
  });

  it("does not spend a session's allowance on requests without a valid token", async () => {
    const c = claims();
    const forged = await sign(c, { seed: new Uint8Array(32).fill(3) });
    for (let i = 0; i < 20; i++) expect((await get(seg(0), { token: forged })).status).toBe(401);
    const real = await sign(c);
    for (let i = 0; i < 5; i++) expect((await get(seg(i), { token: real })).status).toBe(200);
  });

  it("lets normal playback through indefinitely", async () => {
    const token = await sign(claims({ exp: NOW_MS / 1000 + 7200 }));
    for (let i = 0; i < 5; i++) expect((await get(seg(i), { token })).status).toBe(200);
    for (let i = 1; i <= 300; i++) {
      const r = await get(seg(i % 12), { token, now: NOW_MS + i * 6000 });
      expect(r.status).toBe(200);
    }
  });
});

describe("the deployed entry point", () => {
  beforeAll(seed);

  it("applies the same rules through fetch", async () => {
    // Real clock here: the Go vector token is valid until 2100.
    const ok = await SELF.fetch(`${BASE}/hls/${TRACK}/index.m3u8`, { headers: { Authorization: `Bearer ${vector.token}` } });
    expect(ok.status).toBe(200);
    expect(await text(ok)).toBe(PLAYLIST);
    expect((await buffered(await SELF.fetch(`${BASE}/hls/${TRACK}/index.m3u8`))).status).toBe(401);
    expect((await buffered(await SELF.fetch(`${BASE}/originals/${TRACK}/source`))).status).toBe(404);
    expect((await buffered(await SELF.fetch(`${BASE}/previews/${TRACK}.mp3`))).status).toBe(200);
  });
});
