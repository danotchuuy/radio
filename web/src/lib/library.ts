// Pure helpers for favorites and playlists.
import { formatListening } from './format'

/** The longest playlist name, counted after trimming. */
export const NAME_MAX = 100

/** Why a playlist name cannot be used, or null when it can. */
export function nameError(name: string): string | null {
  const n = name.trim()
  if (!n) return 'Enter a name.'
  if ([...n].length > NAME_MAX) return `Use at most ${NAME_MAX} characters.`
  return null
}

/** `items` with the one at `index` moved by `delta` places, or the same array when it cannot move. */
export function moveItem<T>(items: T[], index: number, delta: number): T[] {
  const to = index + delta
  if (index < 0 || index >= items.length || to < 0 || to >= items.length || delta === 0) return items
  const next = items.slice()
  const [moved] = next.splice(index, 1)
  next.splice(to, 0, moved!)
  return next
}

/** `3` → `3 tracks`; `1` → `1 track`. */
export const trackCount = (n: number) => `${n} ${n === 1 ? 'track' : 'tracks'}`

/** A playlist's size for cards and headers: `3 tracks · 12 min`, or `No tracks`. */
export function playlistMeta(count: number, durationMs: number): string {
  if (count <= 0) return 'No tracks'
  return `${trackCount(count)} · ${formatListening(Math.round(durationMs / 1000))}`
}

/** A copy of `ids` with `id` added or removed. */
export function withFavorite(ids: ReadonlySet<string>, id: string, on: boolean): Set<string> {
  const next = new Set(ids)
  if (on) next.add(id)
  else next.delete(id)
  return next
}
