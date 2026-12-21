// The per-member split, as described in the design ("Revenue split"). The back end is the
// authority on real amounts; this is used to illustrate the rule on the landing page.

export type SplitRates = { processingPercent: number; processingFixedCents: number; siteSharePercent: number }

/** Planning figures from the design. They are not part of /api/site, so they are labelled "about". */
export const DEFAULT_RATES: SplitRates = { processingPercent: 2.9, processingFixedCents: 30, siteSharePercent: 15 }

export type FeeBreakdown = { feeCents: number; processingCents: number; afterProcessingCents: number; siteShareCents: number; distributedCents: number }

export function breakdown(feeCents: number, rates: SplitRates = DEFAULT_RATES): FeeBreakdown {
  const processingCents = Math.min(feeCents, Math.round((feeCents * rates.processingPercent) / 100) + rates.processingFixedCents)
  const afterProcessingCents = feeCents - processingCents
  const siteShareCents = Math.round((afterProcessingCents * rates.siteSharePercent) / 100)
  return { feeCents, processingCents, afterProcessingCents, siteShareCents, distributedCents: afterProcessingCents - siteShareCents }
}

/**
 * Splits an amount by listening time. Each share is rounded to a cent and whatever is left
 * over (positive or negative) goes to the most-played artist, so every cent is accounted for.
 */
export function splitByListening(distributedCents: number, seconds: number[]): number[] {
  const total = seconds.reduce((a, b) => a + b, 0)
  if (total <= 0 || seconds.length === 0) return seconds.map(() => 0)
  const shares = seconds.map((s) => Math.round((distributedCents * s) / total))
  const remainder = distributedCents - shares.reduce((a, b) => a + b, 0)
  const top = seconds.indexOf(Math.max(...seconds))
  shares[top] = (shares[top] ?? 0) + remainder
  return shares
}
