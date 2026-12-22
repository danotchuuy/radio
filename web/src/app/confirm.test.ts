import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Me, User } from '../api/types'
import { isFresh, waitForConfirmation } from './confirm'

const user = (freshUntil: string | null): User => ({ id: 'u', email: 'u@x.y', displayName: 'U', isAdmin: false, artistId: null, membership: null, freshUntil, twitch: null, patreon: null })

describe('fresh confirmation wait', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-01-01T00:00:00Z'))
  })
  afterEach(() => vi.useRealTimers())

  it('knows when a session is fresh', () => {
    expect(isFresh(user('2026-01-01T00:05:00Z'))).toBe(true)
    expect(isFresh(user('2025-12-31T23:59:00Z'))).toBe(false)
    expect(isFresh(user(null))).toBe(false)
    expect(isFresh(null)).toBe(false)
  })

  it('asks for the email, then polls /api/me until freshUntil is in the future', async () => {
    const answers: Me[] = [{ user: user(null) }, { user: user('2025-12-31T23:00:00Z') }, { user: user('2026-01-01T00:05:00Z') }]
    const api = { confirmStart: vi.fn(async () => undefined), me: vi.fn(async () => answers.shift() ?? { user: user(null) }) }
    const w = waitForConfirmation(api, { intervalMs: 1000, next: '/account' })
    const done = vi.fn()
    void w.done.then(done)
    await vi.advanceTimersByTimeAsync(0)
    expect(api.confirmStart).toHaveBeenCalledWith({ next: '/account' })
    expect(api.me).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(2000)
    expect(done).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1000)
    expect(done).toHaveBeenCalledWith(expect.objectContaining({ freshUntil: '2026-01-01T00:05:00Z' }))
    await vi.advanceTimersByTimeAsync(10_000)
    expect(api.me).toHaveBeenCalledTimes(3)
  })

  it('keeps polling through network errors and stops when cancelled', async () => {
    const api = { confirmStart: vi.fn(async () => undefined), me: vi.fn(async (): Promise<Me> => { throw new Error('offline') }) }
    const w = waitForConfirmation(api, { intervalMs: 1000 })
    const failed = vi.fn()
    w.done.catch(failed)
    await vi.advanceTimersByTimeAsync(3000)
    expect(api.me).toHaveBeenCalledTimes(3)
    w.cancel()
    await vi.advanceTimersByTimeAsync(5000)
    expect(api.me).toHaveBeenCalledTimes(3)
    expect(failed).toHaveBeenCalledWith(expect.objectContaining({ message: 'Cancelled' }))
  })

  it('fails when the email cannot be requested, or the person is signed out', async () => {
    const a = waitForConfirmation({ confirmStart: vi.fn(async () => { throw new Error('rate limited') }), me: vi.fn() }, { intervalMs: 1000 })
    await expect(a.done).rejects.toThrow('rate limited')
    const b = waitForConfirmation({ confirmStart: vi.fn(async () => undefined), me: vi.fn(async () => ({ user: null })) }, { intervalMs: 1000 })
    const failed = vi.fn()
    b.done.catch(failed)
    await vi.advanceTimersByTimeAsync(1000)
    expect(failed).toHaveBeenCalledWith(expect.objectContaining({ message: 'You have been signed out.' }))
  })
})
