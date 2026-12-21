import { describe, expect, it } from "vitest";
import { SegmentLimiter, rateConfig } from "../src/ratelimit";

describe("SegmentLimiter", () => {
  const cfg = { burst: 5, perSecond: 2 / 6 }; // twice real time for 6-second segments

  it("allows a burst, then holds the session to the refill rate", () => {
    const l = new SegmentLimiter();
    const t0 = 1_000_000;
    for (let i = 0; i < 5; i++) expect(l.take("s", cfg, t0)).toBe(0);
    expect(l.take("s", cfg, t0)).toBe(3); // one segment refills in 3 seconds
    expect(l.take("s", cfg, t0 + 2000)).toBeGreaterThan(0);
    expect(l.take("s", cfg, t0 + 3100)).toBe(0);
    expect(l.take("s", cfg, t0 + 3100)).toBeGreaterThan(0);
  });

  it("never blocks playback at real time", () => {
    const l = new SegmentLimiter();
    // Initial buffer of 5 segments, then one segment every 6 seconds for an hour.
    for (let i = 0; i < 5; i++) expect(l.take("s", cfg, 0)).toBe(0);
    for (let i = 1; i <= 600; i++) expect(l.take("s", cfg, i * 6000)).toBe(0);
  });

  it("bounds a bulk download to burst plus the refill", () => {
    const l = new SegmentLimiter();
    let served = 0;
    // 10 requests a second for 60 seconds.
    for (let ms = 0; ms < 60_000; ms += 100) if (l.take("s", cfg, ms) === 0) served++;
    expect(served).toBeLessThanOrEqual(5 + 20);
    expect(served).toBeGreaterThanOrEqual(5 + 19);
  });

  it("keeps sessions separate and does not bank more than the burst", () => {
    const l = new SegmentLimiter();
    for (let i = 0; i < 5; i++) l.take("a", cfg, 0);
    expect(l.take("a", cfg, 0)).toBeGreaterThan(0);
    expect(l.take("b", cfg, 0)).toBe(0);
    // A day later "a" has a full bucket again, not a day's worth.
    const later = 86_400_000;
    for (let i = 0; i < 5; i++) expect(l.take("a", cfg, later)).toBe(0);
    expect(l.take("a", cfg, later)).toBeGreaterThan(0);
  });

  it("does not grow without bound", () => {
    const l = new SegmentLimiter();
    for (let i = 0; i < 50_000; i++) l.take(`s${i}`, cfg, i);
    expect(l.size).toBeLessThanOrEqual(20_000);
  });
});

describe("rateConfig", () => {
  it("reads the variables and falls back to safe defaults", () => {
    expect(rateConfig({ SEGMENT_SECONDS: "6", RATE_BURST: "30", RATE_SPEED: "2" })).toEqual({ burst: 30, perSecond: 2 / 6 });
    expect(rateConfig({})).toEqual({ burst: 30, perSecond: 2 / 6 });
    expect(rateConfig({ SEGMENT_SECONDS: "x", RATE_BURST: "-1", RATE_SPEED: "0" })).toEqual({ burst: 30, perSecond: 2 / 6 });
  });
});
