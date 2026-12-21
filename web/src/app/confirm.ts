import type { Api } from '../api/client'
import type { User } from '../api/types'

export const isFresh = (user: User | null, now = Date.now()): boolean =>
  !!user?.freshUntil && new Date(user.freshUntil).getTime() > now

export type ConfirmWait = { done: Promise<User>; cancel: () => void }

/**
 * The fresh-confirmation wait: asks the server to email a confirmation link, then polls
 * GET /api/me until `freshUntil` is in the future. Network errors while polling are ignored
 * (the person may be switching tabs or apps to open the email).
 */
export function waitForConfirmation(
  api: Pick<Api, 'confirmStart' | 'me'>,
  opts: { intervalMs?: number; timeoutMs?: number; now?: () => number; next?: string } = {},
): ConfirmWait {
  const interval = opts.intervalMs ?? 2500
  const timeout = opts.timeoutMs ?? 15 * 60_000
  const now = opts.now ?? (() => Date.now())
  let cancelled = false
  let timer: ReturnType<typeof setTimeout> | undefined
  let fail: (e: Error) => void = () => undefined

  const done = new Promise<User>((resolve, reject) => {
    fail = reject
    const started = now()
    const poll = async () => {
      if (cancelled) return
      try {
        const me = await api.me()
        if (cancelled) return
        if (me.user && isFresh(me.user, now())) return resolve(me.user)
        if (!me.user) return reject(new Error('You have been signed out.'))
      } catch {
        // Try again on the next tick.
      }
      if (now() - started > timeout) return reject(new Error('The confirmation link was not opened in time.'))
      timer = setTimeout(() => void poll(), interval)
    }
    api.confirmStart(opts.next ? { next: opts.next } : {}).then(() => {
      if (!cancelled) timer = setTimeout(() => void poll(), interval)
    }, reject)
  })

  return {
    done,
    cancel() {
      cancelled = true
      if (timer) clearTimeout(timer)
      fail(new Error('Cancelled'))
    },
  }
}
