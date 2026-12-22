import { useEffect, useSyncExternalStore } from 'react'
import { api, isApiError } from '../api/client'
import type { Track } from '../api/types'
import { useToast } from '../ui'
import { useSession } from './session'
import { createFavoritesStore } from './favoritesStore'
import { errorMessage } from './states'

const store = createFavoritesStore(api)
const NONE: ReadonlySet<string> = new Set()

function favoriteError(e: unknown, adding: boolean): string {
  if (adding && isApiError(e, 'not_found')) return 'This track is no longer available.'
  if (adding && isApiError(e, 'conflict')) return 'You have reached the limit of favorites. Remove some to add more.'
  if (isApiError(e, 'unauthenticated')) return 'You are signed out. Log in and try again.'
  return adding ? `This could not be added to your favorites. ${errorMessage(e)}` : `This could not be removed from your favorites. ${errorMessage(e)}`
}

/** Favorites for hearts on track rows. `enabled` is false for visitors, who see no hearts. */
export function useFavorites() {
  const { user } = useSession()
  const toast = useToast()
  const userId = user?.id ?? null
  const state = useSyncExternalStore(store.subscribe, store.getState)
  useEffect(() => {
    if (userId) store.load(userId)
  }, [userId])
  const ids = userId && state.userId === userId ? state.ids : NONE
  const toggle = (track: Track) => {
    const adding = !store.getState().ids.has(track.id)
    store.setFavorite(track.id, adding).catch((e: unknown) => toast(favoriteError(e, adding), { tone: 'error' }))
  }
  return { enabled: !!userId, ids, toggle }
}
