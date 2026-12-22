// Scheduled releases: the artist picks a date and time in their own time zone, the API takes and
// returns an instant in UTC (RFC 3339), kept to the minute.

/** How far ahead a release can be scheduled. The server allows 366 days; a year is the promise. */
export const MAX_AHEAD_MS = 365 * 86_400_000

/** The time zone dates are shown in: the browser's, unless one is given. */
export const localTimeZone = (): string => new Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'

type Parts = { year: number; month: number; day: number; hour: number; minute: number }

/** The wall-clock date and time of an instant in a time zone. */
function wallClock(ms: number, timeZone?: string): Parts {
  const parts = new Intl.DateTimeFormat('en-US', { timeZone, year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', hourCycle: 'h23' }).formatToParts(new Date(ms))
  const get = (type: string) => Number(parts.find((p) => p.type === type)?.value)
  return { year: get('year'), month: get('month'), day: get('day'), hour: get('hour') % 24, minute: get('minute') }
}

const pad = (n: number, width = 2) => String(n).padStart(width, '0')
const inputValue = (p: Parts) => `${pad(p.year, 4)}-${pad(p.month)}-${pad(p.day)}T${pad(p.hour)}:${pad(p.minute)}`

/** An instant as a `datetime-local` input value (`2027-03-14T18:00`) in the time zone. */
export function toLocalInput(iso: string, timeZone?: string): string {
  const ms = Date.parse(iso)
  return Number.isNaN(ms) ? '' : inputValue(wallClock(ms, timeZone))
}

/**
 * A `datetime-local` value (`2027-03-14T18:00`) read in the time zone, as an RFC 3339 UTC instant
 * (`2027-03-14T18:00:00Z`). Null when it is not a date and time, or when the clocks skip that time
 * (a daylight saving gap). A time that happens twice, when the clocks go back, is the first of the two.
 */
export function fromLocalInput(value: string, timeZone?: string): string | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})$/.exec(value)
  if (!m) return null
  const want: Parts = { year: Number(m[1]), month: Number(m[2]), day: Number(m[3]), hour: Number(m[4]), minute: Number(m[5]) }
  const asUtc = Date.UTC(want.year, want.month - 1, want.day, want.hour, want.minute)
  if (Number.isNaN(asUtc) || new Date(asUtc).getUTCDate() !== want.day || want.hour > 23 || want.minute > 59) return null
  // The zone's offset from UTC at an instant, in ms.
  const offset = (ms: number) => {
    const p = wallClock(ms, timeZone)
    return Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute) - Math.floor(ms / 60_000) * 60_000
  }
  // Try the offsets in force a day either side, so the earlier of two matching instants wins.
  const candidates = [...new Set([offset(asUtc - 86_400_000), offset(asUtc + 86_400_000)])].map((o) => asUtc - o).sort((a, b) => a - b)
  const hit = candidates.find((ms) => inputValue(wallClock(ms, timeZone)) === value)
  return hit === undefined ? null : new Date(hit).toISOString().replace('.000Z', 'Z')
}

/** Why a schedule cannot be used, in a sentence for the artist, or null when it can. */
export function scheduleProblem(value: string, timeZone?: string, now = Date.now()): string | null {
  if (!value) return 'Choose a date and a time.'
  const iso = fromLocalInput(value, timeZone)
  if (!iso) return /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value) ? 'That time does not exist where you are, because the clocks change. Choose another time.' : 'Choose a date and a time.'
  const ms = Date.parse(iso)
  if (ms <= now) return 'Choose a time in the future.'
  if (ms > now + MAX_AHEAD_MS) return 'You can schedule a release at most a year ahead.'
  return null
}

/** The date part of a scheduled time: `Friday 14 March 2027` (in the locale's own order). */
export function formatScheduleDay(iso: string, opts: { locale?: string; timeZone?: string } = {}): string {
  return new Intl.DateTimeFormat(opts.locale, { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric', timeZone: opts.timeZone }).format(new Date(iso))
}

/** The time part of a scheduled time: `18:00`, or `6:00 PM` where the locale uses a 12-hour clock. */
export function formatScheduleTime(iso: string, opts: { locale?: string; timeZone?: string } = {}): string {
  return new Intl.DateTimeFormat(opts.locale, { timeStyle: 'short', timeZone: opts.timeZone }).format(new Date(iso))
}

/** `Friday 14 March 2027 at 18:00`. */
export const formatSchedule = (iso: string, opts: { locale?: string; timeZone?: string } = {}) => `${formatScheduleDay(iso, opts)} at ${formatScheduleTime(iso, opts)}`

/** A short form for badges and lists: `14 Mar 2027, 18:00`. */
export function formatScheduleShort(iso: string, opts: { locale?: string; timeZone?: string } = {}): string {
  return new Intl.DateTimeFormat(opts.locale, { dateStyle: 'medium', timeStyle: 'short', timeZone: opts.timeZone }).format(new Date(iso))
}

/** The time zone's name for people: `Europe/London` becomes `Europe/London (GMT)`, with its short name where there is one. */
export function zoneLabel(timeZone: string, at = Date.now(), locale?: string): string {
  const short = new Intl.DateTimeFormat(locale, { timeZone, timeZoneName: 'short' }).formatToParts(new Date(at)).find((p) => p.type === 'timeZoneName')?.value
  const name = timeZone.replace(/_/g, ' ')
  return short && short !== name ? `${name} (${short})` : name
}

/** A sensible first choice for the schedule input: next Friday at 18:00 in the time zone, at least a day away. */
export function defaultScheduleInput(timeZone?: string, now = Date.now()): string {
  const today = wallClock(now, timeZone)
  const day = new Date(Date.UTC(today.year, today.month - 1, today.day + 2))
  while (day.getUTCDay() !== 5) day.setUTCDate(day.getUTCDate() + 1)
  return `${day.toISOString().slice(0, 10)}T18:00`
}
