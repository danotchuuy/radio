import vector from "./token-vector.json";
import { base64Decode } from "../src/token";
import type { Claims } from "../src/token";

// TEST ONLY: the keypair in token-vector.json (seed bytes 0x00..0x1f).
export { vector };

const b64url = (bytes: Uint8Array | string): string => {
  const data = typeof bytes === "string" ? new TextEncoder().encode(bytes) : bytes;
  let bin = "";
  for (const b of data) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
};

// PKCS#8 wrapping of a raw Ed25519 seed (RFC 8410).
const PKCS8_PREFIX = new Uint8Array([0x30, 0x2e, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x04, 0x22, 0x04, 0x20]);

async function privateKey(seed: Uint8Array): Promise<CryptoKey> {
  const pkcs8 = new Uint8Array(PKCS8_PREFIX.length + seed.length);
  pkcs8.set(PKCS8_PREFIX);
  pkcs8.set(seed, PKCS8_PREFIX.length);
  return crypto.subtle.importKey("pkcs8", pkcs8, { name: "Ed25519" }, false, ["sign"]);
}

/** Signs a token the way the application does, with the test key by default. */
export async function sign(
  claims: Partial<Claims> | Record<string, unknown>,
  opts: { seed?: Uint8Array; header?: object } = {},
): Promise<string> {
  const header = b64url(JSON.stringify(opts.header ?? { alg: "EdDSA", typ: "JWT" }));
  const payload = b64url(JSON.stringify(claims));
  const key = await privateKey(opts.seed ?? base64Decode(vector.seedBase64));
  const sig = await crypto.subtle.sign({ name: "Ed25519" }, key, new TextEncoder().encode(`${header}.${payload}`));
  return `${header}.${payload}.${b64url(new Uint8Array(sig))}`;
}

export const TRACK = vector.claims.trk;
export const OTHER_TRACK = "44444444-4444-4444-8444-444444444444";
export const NOW_MS = 1_800_000_000_000; // 2027-01-15, well before the vector's exp

let counter = 0;
/** Claims for TRACK, valid at NOW_MS, with a session id unique to the caller. */
export function claims(over: Partial<Claims> = {}): Claims {
  counter++;
  return {
    iss: vector.issuer,
    sub: "11111111-1111-4111-8111-111111111111",
    sid: `00000000-0000-4000-8000-${String(counter).padStart(12, "0")}`,
    trk: TRACK,
    iat: NOW_MS / 1000 - 60,
    exp: NOW_MS / 1000 + 600,
    ...over,
  };
}
