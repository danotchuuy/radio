import { createContext, useContext, useSyncExternalStore } from 'react'
import type { PlayerController, PlayerState } from './controller'

export const PlayerContext = createContext<PlayerController | null>(null)

export function usePlayer(): PlayerController {
  const p = useContext(PlayerContext)
  if (!p) throw new Error('usePlayer needs a PlayerContext provider')
  return p
}

/** Subscribes to one value derived from the player state; return a primitive or a stable object. */
export function usePlayerState<V>(select: (s: PlayerState) => V): V {
  const p = usePlayer()
  return useSyncExternalStore(p.subscribe, () => select(p.getState()))
}
