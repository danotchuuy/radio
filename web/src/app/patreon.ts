import { api } from '../api/client'
import type { PatreonMemberships, User } from '../api/types'
import { useQuery } from './useQuery'

const NONE: PatreonMemberships = { items: [], checkedAt: null }

/** Whether the server may check this listener's Patreon memberships at play time. */
export const canUsePatreon = (user: User | null) => !!user?.patreon?.canCheckMemberships

/**
 * The artists the listener supports on Patreon, as last checked. Asks the server only when
 * it may check (`canCheckMemberships`), and, with `onlyNonMembers`, only for listeners without a membership.
 */
export function usePatreonMemberships(user: User | null, opts: { onlyNonMembers?: boolean } = {}) {
  const enabled = canUsePatreon(user) && !(opts.onlyNonMembers && user?.membership?.active)
  return useQuery(`patreon-memberships:${enabled ? user!.id : ''}`, (signal) => (enabled ? api.patreonMemberships(signal) : Promise.resolve(NONE)))
}
