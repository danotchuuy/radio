import { createContext, useContext } from 'react'
import type { Me, User } from '../api/types'

export type SessionValue = {
  user: User | null
  /** Stores a `Me` the server just returned (login, signup, profile change). */
  setMe: (me: Me) => void
  /** Re-reads GET /api/me (after returning from checkout, becoming an artist, and so on). */
  refresh: () => Promise<User | null>
}

export const SessionContext = createContext<SessionValue | null>(null)

export function useSession(): SessionValue {
  const s = useContext(SessionContext)
  if (!s) throw new Error('useSession needs a SessionContext provider')
  return s
}
