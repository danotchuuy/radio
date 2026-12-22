import type { Api } from '../api/client'
import { withFavorite } from '../lib/library'

type FavoritesState = { userId: string | null; ids: ReadonlySet<string>; loaded: boolean }

/**
 * The signed-in person's favorite track ids, loaded once (GET /api/me/favorites/ids) and shared
 * by every heart on the page. Changes show at once and are undone if the server says no.
 */
export function createFavoritesStore(api: Pick<Api, 'favoriteIds' | 'addFavorite' | 'removeFavorite'>) {
  let state: FavoritesState = { userId: null, ids: new Set(), loaded: false }
  const listeners = new Set<() => void>()
  // Bumped on every change to a track, so a late failure never undoes a newer choice.
  const versions = new Map<string, number>()
  // Requests for one track go out one after another, so the server sees them in order.
  const queues = new Map<string, Promise<unknown>>()

  const set = (next: FavoritesState) => {
    state = next
    for (const fn of listeners) fn()
  }

  return {
    subscribe(fn: () => void) {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
    getState: () => state,
    /** Loads the ids for this user unless they are already loaded or loading. */
    load(userId: string) {
      if (state.userId === userId) return
      set({ userId, ids: new Set(), loaded: false })
      api.favoriteIds().then(
        (res) => {
          if (state.userId !== userId) return
          // Keep any choice made while the list was loading.
          let ids = new Set(res.ids)
          for (const id of versions.keys()) ids = withFavorite(ids, id, state.ids.has(id))
          set({ userId, ids, loaded: true })
        },
        () => {
          // Hearts stay empty; let the next page that needs them try again.
          if (state.userId === userId) set({ userId: null, ids: new Set(), loaded: false })
        },
      )
    },
    /** Marks or unmarks a favorite at once, then tells the server. Rejects (after undoing) when it fails. */
    async setFavorite(trackId: string, on: boolean): Promise<void> {
      const before = state.ids.has(trackId)
      if (before === on) return
      const version = (versions.get(trackId) ?? 0) + 1
      versions.set(trackId, version)
      set({ ...state, ids: withFavorite(state.ids, trackId, on) })
      const previous = queues.get(trackId) ?? Promise.resolve()
      const request = previous.catch(() => undefined).then(() => (on ? api.addFavorite(trackId) : api.removeFavorite(trackId)))
      queues.set(trackId, request)
      try {
        await request
      } catch (e) {
        if (versions.get(trackId) === version) set({ ...state, ids: withFavorite(state.ids, trackId, before) })
        throw e
      } finally {
        if (queues.get(trackId) === request) queues.delete(trackId)
      }
    },
  }
}

export type FavoritesStore = ReturnType<typeof createFavoritesStore>
