// Pure helpers for site-wide search.
import type { SearchResults } from '../api/types'

/** The shortest query the server searches for, in characters. */
export const MIN_QUERY = 2

/** A query as the server reads it: spaces at the ends dropped and runs of spaces made one. */
export const cleanQuery = (q: string) => q.trim().split(/\s+/).filter(Boolean).join(' ')

/** Whether the server would search for `q` at all. */
export const searchable = (q: string) => [...cleanQuery(q)].length >= MIN_QUERY

/** Lower case with accents removed, for comparing names: `Inès` → `ines`. */
export const foldText = (s: string) => cleanQuery(s.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase())

/** `params` with each key set to its value, or removed when the value is empty or null. */
export function withParams(params: URLSearchParams, changes: Record<string, string | null>): URLSearchParams {
  const next = new URLSearchParams(params)
  for (const [k, v] of Object.entries(changes)) {
    if (v) next.set(k, v)
    else next.delete(k)
  }
  return next
}

export const resultCount = (r: SearchResults) => r.artists.length + r.releases.length + r.tracks.length

/** What a screen reader hears when results arrive. */
export function describeResults(r: SearchResults, q: string): string {
  const n = resultCount(r)
  if (!n) return `No results for “${q}”.`
  return `${n} ${n === 1 ? 'result' : 'results'} for “${q}”.`
}
