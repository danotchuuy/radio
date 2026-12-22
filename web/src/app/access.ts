import { useSyncExternalStore } from 'react'
import { api } from '../api/client'
import type { MyAccess, User } from '../api/types'
import { useQuery } from './useQuery'

const NONE: { items: MyAccess[] } = { items: [] }

// Bumped after redeeming a code, so every list of the listener's access loads again.
let version = 0
const listeners = new Set<() => void>()
const subscribe = (fn: () => void) => {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

// The artists last loaded for a listener, for the player, which lives outside React.
let known: { userId: string; artistIds: Set<string> } | null = null

/** Loads the listener's access from artists again, after redeeming a code. */
export function invalidateMyAccess(): void {
  version++
  for (const fn of listeners) fn()
}

/** Whether the listener held an artist's grant when it was last loaded. The server has the final say. */
export function hasGrantedAccess(user: User | null, artistId: string): boolean {
  return !!user && known?.userId === user.id && known.artistIds.has(artistId)
}

/**
 * The artists who gave the listener access, by address or with a code. Asks the server only for
 * signed-in people and, with `onlyNonMembers`, only for listeners without a membership.
 */
export function useMyAccess(user: User | null, opts: { onlyNonMembers?: boolean } = {}) {
  const v = useSyncExternalStore(subscribe, () => version)
  const enabled = !!user && !(opts.onlyNonMembers && user.membership?.active)
  const userId = user?.id ?? ''
  return useQuery(`my-access:${enabled ? userId : ''}:${v}`, async (signal) => {
    if (!enabled) return NONE
    const data = await api.myAccess(signal)
    known = { userId, artistIds: new Set(data.items.map((a) => a.artist.id)) }
    return data
  })
}
