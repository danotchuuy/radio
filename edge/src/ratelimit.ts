// Per-session segment rate limit: "an account cannot fetch segments much
// faster than real time".
//
// Each play session (the token's `sid`) has a token bucket: it may fetch
// `burst` segments at once (the player's initial buffer, a few seeks), then
// refills at `speed` segments per segment-length of wall clock. Someone
// pulling a whole track as fast as the network allows runs dry after `burst`
// segments and is slowed to `speed` times real time; the player retries a 429
// after Retry-After.
//
// Why a bucket and not "segment N may not be requested before N segment
// lengths have passed since `iat`": that stateless rule would refuse every
// seek forward, and a refreshed token restarts `iat` mid-track.
//
// Limits of this implementation, by design: the buckets live in the memory of
// one Worker isolate. Cloudflare runs many isolates and recycles them, so this
// bounds each isolate rather than the account exactly, and it costs nothing
// (no KV, no Durable Objects, no paid rate-limiting rules). The exact limits
// are enforced by the application, which this cannot bypass: it refuses to
// start more than a few simultaneous sessions per account, and a token is
// good for one track for a few minutes. Moving the bucket into a Durable
// Object keyed by `sid` would make this limit exact if that is ever needed.

export interface RateConfig {
  burst: number; // bucket size, in segments
  perSecond: number; // refill rate, in segments per second
}

interface Bucket {
  tokens: number;
  at: number; // ms
}

const MAX_BUCKETS = 20_000;

export class SegmentLimiter {
  private buckets = new Map<string, Bucket>();

  /**
   * Takes one segment from the session's bucket. Returns 0 when allowed, or
   * the number of seconds to wait before the next segment is available.
   */
  take(session: string, cfg: RateConfig, nowMs: number): number {
    let b = this.buckets.get(session);
    if (!b) {
      if (this.buckets.size >= MAX_BUCKETS) this.prune(cfg, nowMs);
      b = { tokens: cfg.burst, at: nowMs };
      this.buckets.set(session, b);
    } else {
      const elapsed = Math.max(0, nowMs - b.at) / 1000;
      b.tokens = Math.min(cfg.burst, b.tokens + elapsed * cfg.perSecond);
      b.at = nowMs;
    }
    if (b.tokens >= 1) {
      b.tokens -= 1;
      return 0;
    }
    return Math.max(1, Math.ceil((1 - b.tokens) / cfg.perSecond));
  }

  /** Drops buckets that have refilled completely; they carry no information. */
  private prune(cfg: RateConfig, nowMs: number): void {
    const fullAfterMs = (cfg.burst / cfg.perSecond) * 1000;
    for (const [k, b] of this.buckets) {
      if (nowMs - b.at >= fullAfterMs) this.buckets.delete(k);
    }
    // Still full of active sessions: start over rather than grow without bound.
    if (this.buckets.size >= MAX_BUCKETS) this.buckets.clear();
  }

  get size(): number {
    return this.buckets.size;
  }
}

export function rateConfig(env: { SEGMENT_SECONDS?: string; RATE_BURST?: string; RATE_SPEED?: string }): RateConfig {
  const num = (v: string | undefined, def: number) => {
    const n = Number(v);
    return v !== undefined && v !== "" && Number.isFinite(n) && n > 0 ? n : def;
  };
  const segmentSeconds = num(env.SEGMENT_SECONDS, 6);
  return { burst: Math.max(1, Math.floor(num(env.RATE_BURST, 30))), perSecond: num(env.RATE_SPEED, 2) / segmentSeconds };
}
