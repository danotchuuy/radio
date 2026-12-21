/** Formats whole cents in the site's currency (from /api/site). */
export function formatMoney(cents: number, currency: string, locale?: string): string {
  let fmt: Intl.NumberFormat
  try {
    fmt = new Intl.NumberFormat(locale, { style: 'currency', currency: currency.toUpperCase() })
  } catch {
    // Unknown currency code: fall back to a plain number with the code after it.
    return `${(cents / 100).toFixed(2)} ${currency.toUpperCase()}`
  }
  // Currencies differ in minor units (JPY has none, KWD has three). The API always sends the
  // smallest unit, so divide by that currency's own factor.
  const digits = fmt.resolvedOptions().maximumFractionDigits ?? 2
  return fmt.format(cents / 10 ** digits)
}

/** `185000` → `3:05`; an hour or more → `1:02:03`. */
export function formatDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return '0:00'
  const total = Math.floor(ms / 1000)
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = String(total % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${s}` : `${m}:${s}`
}

/** Listening time for reports: `7200` → `2 h`, `5400` → `1 h 30 min`, `45` → `under 1 min`. */
export function formatListening(seconds: number): string {
  const mins = Math.floor(seconds / 60)
  if (mins < 1) return seconds > 0 ? 'under 1 min' : '0 min'
  const h = Math.floor(mins / 60)
  const m = mins % 60
  if (h === 0) return `${m} min`
  return m === 0 ? `${h} h` : `${h} h ${m} min`
}

/** `2026-11` → `November 2026`. */
export function formatMonth(month: string, locale?: string): string {
  const [y, m] = month.split('-').map(Number)
  if (!y || !m) return month
  return new Intl.DateTimeFormat(locale, { month: 'long', year: 'numeric', timeZone: 'UTC' }).format(
    new Date(Date.UTC(y, m - 1, 1)),
  )
}

export function shortMonth(month: string, locale?: string): string {
  const [y, m] = month.split('-').map(Number)
  if (!y || !m) return month
  return new Intl.DateTimeFormat(locale, { month: 'short', timeZone: 'UTC' }).format(new Date(Date.UTC(y, m - 1, 1)))
}

export function formatDate(iso: string | null, locale?: string): string {
  if (!iso) return '—'
  // A bare `YYYY-MM-DD` (a release date) is a calendar day, not an instant: show it as written.
  const day = /^(\d{4})-(\d{2})-(\d{2})$/.exec(iso)
  if (day) {
    return new Intl.DateTimeFormat(locale, { dateStyle: 'medium', timeZone: 'UTC' }).format(
      new Date(Date.UTC(Number(day[1]), Number(day[2]) - 1, Number(day[3]))),
    )
  }
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return new Intl.DateTimeFormat(locale, { dateStyle: 'medium' }).format(d)
}

export function formatDateTime(iso: string | null, locale?: string): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return new Intl.DateTimeFormat(locale, { dateStyle: 'medium', timeStyle: 'short' }).format(d)
}

/** Months are UTC calendar months. */
export function currentMonth(now = new Date()): string {
  return `${now.getUTCFullYear()}-${String(now.getUTCMonth() + 1).padStart(2, '0')}`
}

export function addMonths(month: string, delta: number): string {
  const [y = 1970, m = 1] = month.split('-').map(Number)
  const d = new Date(Date.UTC(y, m - 1 + delta, 1))
  return currentMonth(d)
}

export function slugify(name: string): string {
  return name
    .normalize('NFKD')
    .replace(/[\u0300-\u036f]/g, '')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 60)
}
