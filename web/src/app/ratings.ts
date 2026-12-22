import { useEffect, useSyncExternalStore } from 'react'
import { api, isApiError } from '../api/client'
import type { Rating } from '../api/types'
import { useToast } from '../ui'
import { createRatingsStore } from './ratingsStore'
import { useSession } from './session'
import { errorMessage } from './states'

const store = createRatingsStore(api)

function ratingError(e: unknown): string {
  if (isApiError(e, 'not_found')) return 'This track is no longer available.'
  if (isApiError(e, 'unauthenticated')) return 'You are signed out. Log in and try again.'
  return `Your thumbs up or down could not be saved. ${errorMessage(e)}`
}

/** A track's thumb for the signed-in person. `enabled` is false for visitors, who see no thumbs. */
export function useRating(trackId: string | null) {
  const { user } = useSession()
  const toast = useToast()
  const userId = user?.id ?? null
  const state = useSyncExternalStore(store.subscribe, store.getState)
  useEffect(() => {
    if (userId && trackId) store.load(userId, [trackId])
  }, [userId, trackId])
  const rating: Rating = userId && trackId && state.userId === userId ? (state.ratings[trackId] ?? 0) : 0
  const set = (next: Rating) => {
    if (!trackId) return
    store.setRating(trackId, next).catch((e: unknown) => toast(ratingError(e), { tone: 'error' }))
  }
  return { enabled: !!userId, rating, set }
}
