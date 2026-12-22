// Access grants and codes: helpers for the artist's Access page and the Redeem page.

import { fromLocalInput } from './schedule'

const DAY_MS = 86_400_000

/** The most addresses one grant can take. */
export const MAX_EMAILS = 100
/** How far ahead a code or a grant can end. The server allows 366 days; a year is the promise. */
export const MAX_AHEAD_DAYS = 365

/**
 * Addresses from text as people paste it: separated by commas, semicolons, spaces or new lines,
 * and in `Name <address>` form. Lower-cased, each once. `invalid` holds what is not an address.
 */
export function parseEmails(text: string): { emails: string[]; invalid: string[] } {
  const emails: string[] = []
  const invalid: string[] = []
  const seen = new Set<string>()
  // `Name <a@b.c>` keeps only the address.
  const cleaned = text.replace(/[^,;\n<>]*<([^<>]*)>/g, ' $1 ')
  for (const raw of cleaned.split(/[\s,;]+/)) {
    const part = raw.trim().replace(/^mailto:/i, '')
    if (!part) continue
    const e = part.toLowerCase()
    if (!/^[^\s@<>()",;]+@[^\s@<>()",;]+\.[^\s@<>()",;.]+$/.test(e) || e.length > 254) {
      if (!invalid.includes(part)) invalid.push(part)
      continue
    }
    if (!seen.has(e)) {
      seen.add(e)
      emails.push(e)
    }
  }
  return { emails, invalid }
}

/**
 * A code as typed or pasted, without spaces or dashes and in capitals: what the server compares.
 * Codes never use 0, O, 1, I or L.
 */
export function normalizeCode(input: string): string {
  return input.toUpperCase().replace(/[\s-]+/g, '')
}

/** A code in two groups of five, as artists share it: `ABCDE-FGHJK`. Anything else is shown as typed. */
export function formatCode(input: string): string {
  const c = normalizeCode(input)
  return c.length === 10 ? `${c.slice(0, 5)}-${c.slice(5)}` : input.trim()
}

/** Why a typed code cannot be right, in a sentence, or null when it might be. */
export function codeProblem(input: string): string | null {
  const c = normalizeCode(input)
  if (!c) return 'Enter the code.'
  if (/[01OIL]/.test(c)) return 'Codes never use 0, O, 1, I or L. Check the code.'
  if (!/^[A-Z0-9]+$/.test(c)) return 'A code has only letters and digits.'
  if (c.length !== 10) return 'A code has 10 letters and digits, like ABCDE-FGHJK.'
  return null
}

/** `1 day`, `30 days`. */
export const daysLabel = (n: number) => `${n} ${n === 1 ? 'day' : 'days'}`

/** Where a code is redeemed: `<base>/redeem?code=ABCDE-FGHJK`. */
export function redeemUrl(base: string, code: string): string {
  return `${base.replace(/\/+$/, '')}/redeem?code=${encodeURIComponent(formatCode(code))}`
}

/** A message an artist can paste into a members-only post. */
export function shareMessage(base: string, code: string, accessDays: number): string {
  return `Redeem this code at ${redeemUrl(base, code)} for ${daysLabel(accessDays)} of access to my music.`
}

type Ymd = { year: number; month: number; day: number }

function wallDate(ms: number, timeZone?: string): Ymd {
  const parts = new Intl.DateTimeFormat('en-US', { timeZone, year: 'numeric', month: 'numeric', day: 'numeric' }).formatToParts(new Date(ms))
  const get = (type: string) => Number(parts.find((p) => p.type === type)?.value)
  return { year: get('year'), month: get('month'), day: get('day') }
}

const pad = (n: number, width = 2) => String(n).padStart(width, '0')

/** The local date `days` from now as a date input value (`2027-03-14`). */
export function dateInputFromNow(days: number, timeZone?: string, now = Date.now()): string {
  const t = wallDate(now, timeZone)
  const d = new Date(Date.UTC(t.year, t.month - 1, t.day + days))
  return `${pad(d.getUTCFullYear(), 4)}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`
}

/**
 * The last second of a local date (`2027-03-14`) in the time zone, as an RFC 3339 UTC instant.
 * Null when it is not a date.
 */
export function endOfLocalDay(date: string, timeZone?: string): string | null {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(date)) return null
  // In the rare zone whose clocks skip 23:59 that day, the hour before is the last one.
  const iso = fromLocalInput(`${date}T23:59`, timeZone) ?? fromLocalInput(`${date}T22:59`, timeZone)
  return iso ? new Date(Date.parse(iso) + 59_000).toISOString().replace('.000Z', 'Z') : null
}

/** Why an end date cannot be used, in a sentence, or null when it can. */
export function endDateProblem(date: string, timeZone?: string, now = Date.now()): string | null {
  const iso = endOfLocalDay(date, timeZone)
  if (!iso) return 'Choose a date.'
  const ms = Date.parse(iso)
  if (ms <= now) return 'Choose a date in the future.'
  if (date > dateInputFromNow(MAX_AHEAD_DAYS, timeZone, now)) return 'Choose a date at most a year ahead.'
  return null
}

/** Whole days from now until an instant, rounded up; 0 once it has passed. */
export function daysUntil(iso: string, now = Date.now()): number {
  return Math.max(0, Math.ceil((Date.parse(iso) - now) / DAY_MS))
}
