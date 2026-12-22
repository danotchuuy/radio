import { api } from '../api/client'
import type { TwitchSubscriptions, User } from '../api/types'
import { useQuery } from './useQuery'

const NONE: TwitchSubscriptions = { items: [], checkedAt: null }

/** Whether the server may check this listener's Twitch subscriptions at play time. */
export const canUseTwitch = (user: User | null) => !!user?.twitch?.canCheckSubscriptions

/**
 * The artists the listener subscribes to on Twitch, as last checked. Asks the server only when
 * it may check (`canCheckSubscriptions`), and, with `onlyNonMembers`, only for listeners without a membership.
 */
export function useTwitchSubscriptions(user: User | null, opts: { onlyNonMembers?: boolean } = {}) {
  const enabled = canUseTwitch(user) && !(opts.onlyNonMembers && user?.membership?.active)
  return useQuery(`twitch-subscriptions:${enabled ? user!.id : ''}`, (signal) => (enabled ? api.twitchSubscriptions(signal) : Promise.resolve(NONE)))
}
