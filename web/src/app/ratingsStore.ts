import type { Api } from '../api/client'
import type { Rating } from '../api/types'

type RatingsState = {
  userId: string | null
  /** The thumbs of the tracks asked about so far: 1, -1, or 0 for none. Absent means not known yet. */
  ratings: Readonly<Record<string, Rating>>
}

/** The server answers for at most this many tracks at once. */
const CHUNK = 100

/**
 * The signed-in person's thumbs up and down, asked for a few tracks at a time
 * (GET /api/me/ratings) and shared by every thumb on the page. A change shows at once and is
 * undone if the server says no.
 */
export function createRatingsStore(api: Pick<Api, 'ratings' | 'rate'>) {
  let state: RatingsState = { userId: null, ratings: {} }
  const listeners = new Set<() => void>()
  const asking = new Set<string>()
  // Bumped on every change to a track, so a late answer never undoes a newer choice.
  const versions = new Map<string, number>()
  // Requests for one track go out one after another, so the server sees them in order.
  const queues = new Map<string, Promise<unknown>>()

  const set = (next: RatingsState) => {
    state = next
    for (const fn of listeners) fn()
  }
  const put = (trackId: string, rating: Rating) => set({ ...state, ratings: { ...state.ratings, [trackId]: rating } })

  return {
    subscribe(fn: () => void) {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
    getState: () => state,
    /** Asks for the thumbs of these tracks unless they are known or already asked for. */
    load(userId: string, trackIds: string[]) {
      if (state.userId !== userId) {
        asking.clear()
        versions.clear()
        set({ userId, ratings: {} })
      }
      const wanted = [...new Set(trackIds)].filter((id) => !(id in state.ratings) && !asking.has(id))
      for (let i = 0; i < wanted.length; i += CHUNK) {
        const ids = wanted.slice(i, i + CHUNK)
        for (const id of ids) asking.add(id)
        const before = new Map(ids.map((id) => [id, versions.get(id) ?? 0]))
        api.ratings(ids).then(
          (res) => {
            if (state.userId !== userId) return
            const ratings = { ...state.ratings }
            for (const id of ids) {
              asking.delete(id)
              // Keep a choice made while the answer was on its way.
              if ((versions.get(id) ?? 0) === before.get(id)) ratings[id] = res.ratings[id] ?? 0
            }
            set({ ...state, ratings })
          },
          () => {
            // Thumbs stay unpressed; the next look at these tracks asks again.
            for (const id of ids) asking.delete(id)
          },
        )
      }
    },
    /** Sets a track's thumb at once, then tells the server. Rejects (after undoing) when it fails. */
    async setRating(trackId: string, rating: Rating): Promise<void> {
      const before = state.ratings[trackId] ?? 0
      if (before === rating) return
      const version = (versions.get(trackId) ?? 0) + 1
      versions.set(trackId, version)
      put(trackId, rating)
      const previous = queues.get(trackId) ?? Promise.resolve()
      const request = previous.catch(() => undefined).then(() => api.rate(trackId, rating))
      queues.set(trackId, request)
      try {
        await request
      } catch (e) {
        if (versions.get(trackId) === version) put(trackId, before)
        throw e
      } finally {
        if (queues.get(trackId) === request) queues.delete(trackId)
      }
    },
  }
}

export type RatingsStore = ReturnType<typeof createRatingsStore>
