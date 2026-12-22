// Pure helpers for genres: choosing them for a release and linking to them.
import type { Genre, GenreCount } from '../api/types'

/** How many genres a release may have. */
export const MAX_GENRES = 3

/** What the limit message says. */
export const GENRE_LIMIT_MESSAGE = 'You can choose up to three genres. Untick one to choose another.'

/**
 * `selected` after ticking (`on`) or unticking a genre. Ticked genres go to the end, so the list
 * keeps the order they were chosen in. `full` is true when a fourth was refused.
 */
export function toggleGenre(selected: string[], id: string, on: boolean): { genres: string[]; full: boolean } {
  if (!on) return { genres: selected.filter((g) => g !== id), full: false }
  if (selected.includes(id)) return { genres: selected, full: false }
  if (selected.length >= MAX_GENRES) return { genres: selected, full: true }
  return { genres: [...selected, id], full: false }
}

/** The genres for `ids`, in that order. An id the list does not know shows as itself. */
export function genresOf(ids: string[], list: Genre[] | undefined): Genre[] {
  return ids.map((id) => list?.find((g) => g.id === id) ?? { id, name: id })
}

/** Where a genre's releases are listed. */
export const genreHref = (id: string) => `/browse?genre=${encodeURIComponent(id)}`

/** The genre chips to offer: those with releases, and the chosen one even when it has none. */
export const genreChips = (list: GenreCount[], current: string) => list.filter((g) => g.releases > 0 || g.id === current)
