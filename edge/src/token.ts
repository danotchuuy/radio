// Playback token verification.
//
// A token is a compact JWS (RFC 7515) signed by the application with Ed25519
// (`alg: EdDSA`). The Worker holds only the public key, so it can check a
// token on every request without calling the site.

export interface Claims {
  iss: string; // the site's public base URL
  sub: string; // user id
  sid: string; // play session id
  trk: string; // track id the token is good for
  exp: number; // seconds since the Unix epoch
  iat: number;
  /** "seg": a segment token, which opens only segments, from the URL (`?st=`). Absent on play tokens. */
  scp?: string;
}

export type VerifyResult =
  | { ok: true; claims: Claims }
  | { ok: false; reason: "malformed" | "algorithm" | "signature" | "issuer" | "expired" | "claims" };

// Longest token worth looking at. Real ones are under 400 characters.
const MAX_TOKEN_LENGTH = 2048;

export function base64Decode(s: string): Uint8Array {
  // Accepts the standard and the URL alphabet, padded or not.
  const std = s.replace(/-/g, "+").replace(/_/g, "/").replace(/=+$/, "");
  const bin = atob(std);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

const BASE64URL = /^[A-Za-z0-9_-]+$/;

export async function importPublicKey(base64Key: string): Promise<CryptoKey> {
  const raw = base64Decode(base64Key.trim());
  if (raw.length !== 32) throw new Error("TOKEN_PUBLIC_KEY must be a base64 Ed25519 public key of 32 bytes");
  return crypto.subtle.importKey("raw", raw, { name: "Ed25519" }, false, ["verify"]);
}

/**
 * Checks, in order: shape, algorithm, signature, then issuer and expiry.
 * Nothing in the payload is trusted before the signature has been verified.
 * `now` is in seconds.
 */
export async function verifyToken(token: string, key: CryptoKey, issuer: string, now: number): Promise<VerifyResult> {
  if (token.length > MAX_TOKEN_LENGTH) return { ok: false, reason: "malformed" };
  const parts = token.split(".");
  if (parts.length !== 3) return { ok: false, reason: "malformed" };
  const [h, p, s] = parts as [string, string, string];
  if (!BASE64URL.test(h) || !BASE64URL.test(p) || !BASE64URL.test(s)) return { ok: false, reason: "malformed" };

  let header: unknown;
  try {
    header = JSON.parse(new TextDecoder().decode(base64Decode(h)));
  } catch {
    return { ok: false, reason: "malformed" };
  }
  // Only EdDSA: never "none", never an algorithm chosen by the token.
  if (typeof header !== "object" || header === null || (header as { alg?: unknown }).alg !== "EdDSA") {
    return { ok: false, reason: "algorithm" };
  }

  let signature: Uint8Array;
  try {
    signature = base64Decode(s);
  } catch {
    return { ok: false, reason: "malformed" };
  }
  if (signature.length !== 64) return { ok: false, reason: "signature" };
  const valid = await crypto.subtle.verify({ name: "Ed25519" }, key, signature, new TextEncoder().encode(`${h}.${p}`));
  if (!valid) return { ok: false, reason: "signature" };

  let claims: Partial<Claims>;
  try {
    claims = JSON.parse(new TextDecoder().decode(base64Decode(p)));
  } catch {
    return { ok: false, reason: "malformed" };
  }
  if (
    typeof claims !== "object" || claims === null ||
    typeof claims.iss !== "string" || typeof claims.sub !== "string" ||
    typeof claims.sid !== "string" || claims.sid === "" ||
    typeof claims.trk !== "string" || claims.trk === "" ||
    typeof claims.exp !== "number" || !Number.isFinite(claims.exp) ||
    typeof claims.iat !== "number" ||
    (claims.scp !== undefined && typeof claims.scp !== "string")
  ) {
    return { ok: false, reason: "claims" };
  }
  if (issuer === "" || claims.iss !== issuer) return { ok: false, reason: "issuer" };
  if (now >= claims.exp) return { ok: false, reason: "expired" };
  return { ok: true, claims: claims as Claims };
}

/** The token from `Authorization: Bearer <token>`, or null. */
export function bearerToken(request: Request): string | null {
  const header = request.headers.get("Authorization");
  if (!header) return null;
  const m = /^Bearer +([^\s]+)$/i.exec(header.trim());
  return m ? m[1]! : null;
}
