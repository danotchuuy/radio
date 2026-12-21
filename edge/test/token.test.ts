import { describe, expect, it } from "vitest";
import { bearerToken, importPublicKey, verifyToken } from "../src/token";
import { NOW_MS, claims, sign, vector } from "./helpers";

const now = NOW_MS / 1000;
const key = () => importPublicKey(vector.publicKeyBase64);

describe("verifyToken", () => {
  it("accepts the token signed by the Go application", async () => {
    const r = await verifyToken(vector.token, await key(), vector.issuer, now);
    expect(r).toEqual({ ok: true, claims: vector.claims });
  });

  it("accepts a token signed here with the same key, so the test signer matches the Go one", async () => {
    // Ed25519 is deterministic: the same key and claims give the same token.
    expect(await sign(vector.claims)).toBe(vector.token);
  });

  it("rejects the Go token once it has expired", async () => {
    expect(await verifyToken(vector.token, await key(), vector.issuer, vector.claims.exp)).toEqual({ ok: false, reason: "expired" });
    expect(await verifyToken(vector.token, await key(), vector.issuer, vector.claims.exp - 1)).toMatchObject({ ok: true });
  });

  it("rejects another issuer, and an unconfigured issuer", async () => {
    expect(await verifyToken(vector.token, await key(), "https://elsewhere.test", now)).toEqual({ ok: false, reason: "issuer" });
    expect(await verifyToken(vector.token, await key(), "", now)).toEqual({ ok: false, reason: "issuer" });
    const blank = await sign(claims({ iss: "" }));
    expect(await verifyToken(blank, await key(), "", now)).toEqual({ ok: false, reason: "issuer" });
  });

  it("rejects a changed payload", async () => {
    const [h, , s] = vector.token.split(".");
    const forged = btoa(JSON.stringify({ ...vector.claims, trk: "44444444-4444-4444-8444-444444444444" }))
      .replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
    expect(await verifyToken(`${h}.${forged}.${s}`, await key(), vector.issuer, now)).toEqual({ ok: false, reason: "signature" });
  });

  it("rejects a token signed with another key", async () => {
    const other = new Uint8Array(32).fill(7);
    const t = await sign(claims(), { seed: other });
    expect(await verifyToken(t, await key(), vector.issuer, now)).toEqual({ ok: false, reason: "signature" });
  });

  it("rejects any algorithm but EdDSA, even with a valid signature", async () => {
    for (const alg of ["none", "HS256", "ES256", undefined]) {
      const t = await sign(claims(), { header: { alg, typ: "JWT" } });
      expect(await verifyToken(t, await key(), vector.issuer, now)).toEqual({ ok: false, reason: "algorithm" });
    }
    const [, p] = vector.token.split(".");
    const none = btoa(JSON.stringify({ alg: "none" })).replace(/=+$/, "");
    expect(await verifyToken(`${none}.${p}.`, await key(), vector.issuer, now)).toMatchObject({ ok: false });
  });

  it("rejects signed tokens with missing or mistyped claims", async () => {
    const full = claims();
    for (const drop of ["sid", "trk", "exp", "iss", "sub", "iat"] as const) {
      const partial: Record<string, unknown> = { ...full };
      delete partial[drop];
      expect(await verifyToken(await sign(partial), await key(), vector.issuer, now)).toMatchObject({ ok: false });
    }
    // exp as a string would compare oddly; it must be a number.
    const t = await sign({ ...full, exp: "99999999999" });
    expect(await verifyToken(t, await key(), vector.issuer, now)).toEqual({ ok: false, reason: "claims" });
  });

  it("rejects malformed input", async () => {
    const k = await key();
    for (const t of ["", "a", "a.b", "a.b.c.d", "!!.??.**", vector.token + ".x", "x".repeat(5000)]) {
      expect(await verifyToken(t, k, vector.issuer, now)).toMatchObject({ ok: false });
    }
  });
});

describe("importPublicKey", () => {
  it("accepts standard and URL-safe base64", async () => {
    const urlSafe = vector.publicKeyBase64.replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
    const r = await verifyToken(vector.token, await importPublicKey(urlSafe), vector.issuer, now);
    expect(r.ok).toBe(true);
  });
  it("rejects a key of the wrong length or no key", async () => {
    await expect(importPublicKey("")).rejects.toThrow();
    await expect(importPublicKey(btoa("short"))).rejects.toThrow();
  });
});

describe("bearerToken", () => {
  const req = (h?: string) => new Request("https://media.test/x", { headers: h === undefined ? {} : { Authorization: h } });
  it("reads only a Bearer authorization header", () => {
    expect(bearerToken(req("Bearer abc.def.ghi"))).toBe("abc.def.ghi");
    expect(bearerToken(req("bearer abc"))).toBe("abc");
    expect(bearerToken(req())).toBeNull();
    expect(bearerToken(req("Basic abc"))).toBeNull();
    expect(bearerToken(req("Bearer"))).toBeNull();
    expect(bearerToken(req("Bearer a b"))).toBeNull();
  });
});
