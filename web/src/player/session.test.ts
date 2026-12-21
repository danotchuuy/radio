import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import type { HeartbeatResult, PlayGrant } from '../api/types'
import { PlaySession, type SessionApi } from './session'

const grant: PlayGrant = { sessionId: 's1', playlistUrl: 'https://media.test/hls/t1/index.m3u8', token: 'tok-1', expiresAt: '2026-01-01T00:20:00Z', heartbeatSeconds: 30 }

function setup(results: (HeartbeatResult | undefined | Error)[] = []) {
  const heartbeat = vi.fn(async (): Promise<HeartbeatResult | undefined> => {
    const next = results.shift()
    if (next instanceof Error) throw next
    return next
  })
  const endSession = vi.fn(async () => undefined)
  const onRejected = vi.fn()
  const position = { positionMs: 0, segment: 0 }
  const session = new PlaySession({ heartbeat, endSession } as unknown as SessionApi, grant, { position: () => ({ ...position }), onRejected })
  return { session, heartbeat, endSession, onRejected, position }
}

describe('PlaySession', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-01-01T00:00:00Z'))
  })
  afterEach(() => vi.useRealTimers())

  it('sends nothing until audio is playing', async () => {
    const { heartbeat } = setup()
    await vi.advanceTimersByTimeAsync(120_000)
    expect(heartbeat).not.toHaveBeenCalled()
  })

  it('posts a heartbeat every heartbeatSeconds while playing, with position and segment', async () => {
    const { session, heartbeat, position } = setup()
    session.setPlaying(true)
    await vi.advanceTimersByTimeAsync(29_999)
    expect(heartbeat).not.toHaveBeenCalled()
    position.positionMs = 30_000
    position.segment = 7
    await vi.advanceTimersByTimeAsync(1)
    expect(heartbeat).toHaveBeenCalledTimes(1)
    expect(heartbeat).toHaveBeenLastCalledWith('s1', { positionMs: 30_000, segment: 7 })
    await vi.advanceTimersByTimeAsync(60_000)
    expect(heartbeat).toHaveBeenCalledTimes(3)
  })

  it('stops while paused or buffering and resumes without losing the time already played', async () => {
    const { session, heartbeat } = setup()
    session.setPlaying(true)
    await vi.advanceTimersByTimeAsync(20_000)
    session.setPlaying(false)
    await vi.advanceTimersByTimeAsync(600_000)
    expect(heartbeat).not.toHaveBeenCalled()
    session.setPlaying(true)
    await vi.advanceTimersByTimeAsync(9_999)
    expect(heartbeat).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(heartbeat).toHaveBeenCalledTimes(1)
    // The next one is a full interval later.
    await vi.advanceTimersByTimeAsync(29_999)
    expect(heartbeat).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1)
    expect(heartbeat).toHaveBeenCalledTimes(2)
  })

  it('ignores repeated play or pause signals', async () => {
    const { session, heartbeat } = setup()
    session.setPlaying(true)
    await vi.advanceTimersByTimeAsync(15_000)
    session.setPlaying(true)
    await vi.advanceTimersByTimeAsync(15_000)
    expect(heartbeat).toHaveBeenCalledTimes(1)
  })

  it('swaps in the refreshed token when a heartbeat returns one', async () => {
    const { session } = setup([{}, { token: 'tok-2', expiresAt: '2026-01-01T00:40:00Z' }, undefined])
    session.setPlaying(true)
    expect(session.token).toBe('tok-1')
    await vi.advanceTimersByTimeAsync(30_000)
    expect(session.token).toBe('tok-1')
    await vi.advanceTimersByTimeAsync(30_000)
    expect(session.token).toBe('tok-2')
    expect(session.tokenExpiresAt).toBe('2026-01-01T00:40:00Z')
    await vi.advanceTimersByTimeAsync(30_000)
    expect(session.token).toBe('tok-2')
  })

  it('keeps going through network trouble and server errors', async () => {
    const { session, heartbeat, onRejected } = setup([new ApiError(0, 'network', 'offline'), new ApiError(503, 'error', 'down'), { token: 'tok-3' }])
    session.setPlaying(true)
    await vi.advanceTimersByTimeAsync(90_000)
    expect(heartbeat).toHaveBeenCalledTimes(3)
    expect(onRejected).not.toHaveBeenCalled()
    expect(session.token).toBe('tok-3')
  })

  it.each([
    [401, 'unauthenticated'],
    [402, 'membership_required'],
    [404, 'not_found'],
    [409, 'conflict'],
  ])('stops and reports when the server answers %i', async (status, code) => {
    const { session, heartbeat, onRejected } = setup([new ApiError(status, code, 'no')])
    session.setPlaying(true)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(onRejected).toHaveBeenCalledTimes(1)
    expect(onRejected.mock.calls[0]![0]).toMatchObject({ status, code })
    await vi.advanceTimersByTimeAsync(300_000)
    expect(heartbeat).toHaveBeenCalledTimes(1)
    expect(session.isEnded).toBe(true)
  })

  it('ends once, stops heartbeats, and passes keepalive through', async () => {
    const { session, heartbeat, endSession } = setup()
    session.setPlaying(true)
    await session.end({ keepalive: true })
    await session.end()
    expect(endSession).toHaveBeenCalledTimes(1)
    expect(endSession).toHaveBeenCalledWith('s1', { keepalive: true })
    session.setPlaying(true)
    await vi.advanceTimersByTimeAsync(120_000)
    expect(heartbeat).not.toHaveBeenCalled()
  })

  it('does not apply a token that arrives after the session ended', async () => {
    let release: (v: HeartbeatResult) => void = () => undefined
    const heartbeat = vi.fn(() => new Promise<HeartbeatResult>((r) => (release = r)))
    const session = new PlaySession({ heartbeat, endSession: vi.fn(async () => undefined) } as unknown as SessionApi, grant, { position: () => ({ positionMs: 0, segment: 0 }) })
    session.setPlaying(true)
    await vi.advanceTimersByTimeAsync(30_000)
    await session.end()
    release({ token: 'late' })
    await vi.advanceTimersByTimeAsync(0)
    expect(session.token).toBe('tok-1')
  })
})
