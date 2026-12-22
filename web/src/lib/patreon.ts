import type { PatreonTier } from '../api/types'

/** `patreonMinCents` 1: any paying patron may play. */
export const ANY_PATRON = 1

/** Tiers that can be a minimum: free tiers (0) are not pledges. */
export const pledgeTiers = (tiers: PatreonTier[]) => tiers.filter((t) => t.amountCents >= ANY_PATRON)

/** The first tier whose amount is exactly `cents`, if any. */
export const tierAt = (tiers: PatreonTier[], cents: number) => pledgeTiers(tiers).find((t) => t.amountCents === cents)

/** `"4.5"` or `"$4.50"` → 450. Null for anything that is not a positive amount with at most two decimals. */
export function parseDollars(text: string): number | null {
  const m = /^\$?\s*(\d+)(?:\.(\d{1,2}))?$/.exec(text.trim())
  if (!m) return null
  const cents = Number(m[1]) * 100 + Number((m[2] ?? '').padEnd(2, '0'))
  return cents >= ANY_PATRON && Number.isSafeInteger(cents) ? cents : null
}

/** 450 → `"4.50"`, for an amount field. */
export const dollarsOf = (cents: number) => (cents / 100).toFixed(2)

/** A tier as a choice: `Crew ($5.00) and above`. */
export const tierLabel = (t: PatreonTier, money: (cents: number) => string) => `${t.title} (${money(t.amountCents)}) and above`

/**
 * A patron rule in words: any paying patron, a tier at that exact amount, or the amount itself.
 * The rule is stored as an amount, so a renamed or deleted tier still reads correctly.
 */
export function describePatreonMin(cents: number, tiers: PatreonTier[], money: (cents: number) => string): string {
  if (cents <= ANY_PATRON) return 'Any paying patron'
  const tier = tierAt(tiers, cents)
  return tier ? tierLabel(tier, money) : `A pledge of ${money(cents)} or more`
}
