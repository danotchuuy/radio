import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import type { HeartbeatResult, PlayGrant, Track, User } from '../api/types'
import { PlayerController, type PlayerDeps } from './controller'
import { PlaybackUnsupportedError, type HlsCallbacks } from './hls'

const artist = { id: 'a1', slug: 'a', name: 'A', imageUrl: null }
const track = (n: number): Track => ({ id: `t${n}`, artist, releaseId: 'r1', title: `Track ${n}`, position: n, durationMs: 180_000, credits: [], status: 'live', previewUrl: `https://media.test/previews/t${n}.mp3`, artworkUrl: null })
const member: User = { id: 'u1', email: 'm@x.y', displayName: 'M', isAdmin: false, artistId: null, freshUntil: null, twitch: null, patreon: null, membership: { status: 'active', active: true, currentPeriodEnd: null, cancelAtPeriodEnd: false } }
const visitor: User = { ...member, membership: null }

/** A stand-in for HTMLAudioElement that lets the test fire media events. */
class FakeAudio extends EventTarget {
  src = ''
  currentTime = 0
  duration = Number.NaN
  volume = 1
  muted = false
  preload = ''
  paused = true
  play = vi.fn(async () => {
    this.paused = false
    this.dispatchEvent(new Event('playing'))
  })
  pause = vi.fn(() => {
    if (!this.paused) {
      this.paused = true
      this.dispatchEvent(new Event('pause'))
    }
  })
  load = vi.fn()
  removeAttribute = vi.fn(() => {
    this.src = ''
  })
  fire(name: string) {
    this.dispatchEvent(new Event(name))
  }
}

function setup(user: User | null, playResults: (PlayGrant | Error)[] = []) {
  let n = 0
  const audio = new FakeAudio()
  const callbacks: HlsCallbacks[] = []
  const tokens: (() => string)[] = []
  const handles: { destroy: ReturnType<typeof vi.fn> }[] = []
  const api = {
    play: vi.fn(async (trackId: string): Promise<PlayGrant> => {
      const next = playResults.shift()
      if (next instanceof Error) throw next
      n++
      return next ?? { sessionId: `s${n}`, playlistUrl: `https://media.test/hls/${trackId}/index.m3u8`, token: `tok-${n}`, expiresAt: 'later', heartbeatSeconds: 30 }
    }),
    heartbeat: vi.fn(async (): Promise<HeartbeatResult | undefined> => ({})),
    endSession: vi.fn(async () => undefined),
  }
  const attach = vi.fn(async (_a: unknown, _url: string, getToken: () => string, cb: HlsCallbacks, _startAt?: number) => {
    callbacks.push(cb)
    tokens.push(getToken)
    const handle = { segment: () => 3, destroy: vi.fn() }
    handles.push(handle)
    return handle
  })
  const player = new PlayerController({ api, getUser: () => user, createAudio: () => audio as unknown as HTMLAudioElement, attach } as unknown as PlayerDeps)
  return { player, api, attach, audio, callbacks, tokens, handles }
}

describe('PlayerController', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    localStorage.clear()
  })
  afterEach(() => vi.useRealTimers())

  it('plays a full track for a member: grant, hls with the session token, then heartbeats', async () => {
    const { player, api, attach, tokens } = setup(member)
    await player.playQueue([track(1), track(2)], 0)
    expect(api.play).toHaveBeenCalledWith('t1', { device: 'web' })
    expect(attach.mock.calls[0]![1]).toBe('https://media.test/hls/t1/index.m3u8')
    expect(tokens[0]!()).toBe('tok-1')
    expect(player.getState()).toMatchObject({ status: 'playing', mode: 'full', index: 0, notice: null })
    await vi.advanceTimersByTimeAsync(30_000)
    expect(api.heartbeat).toHaveBeenCalledWith('s1', { positionMs: 0, segment: 3 })
  })

  it('plays an artist their own track in full without a membership, and only previews others', async () => {
    const own: User = { ...visitor, artistId: artist.id }
    const other: Track = { ...track(2), artist: { ...artist, id: 'a2' } }
    const { player, api, audio } = setup(own)
    await player.playQueue([track(1), other], 0)
    expect(api.play).toHaveBeenCalledWith('t1', { device: 'web' })
    expect(player.getState()).toMatchObject({ status: 'playing', mode: 'full' })
    player.next()
    await vi.advanceTimersByTimeAsync(0)
    expect(api.play).toHaveBeenCalledTimes(1)
    expect(player.getState().mode).toBe('preview')
    expect(audio.src).toBe('https://media.test/previews/t2.mp3')
  })

  it('uses a token refreshed by a heartbeat for later media requests', async () => {
    const { player, api, tokens } = setup(member)
    api.heartbeat.mockResolvedValueOnce({ token: 'tok-new', expiresAt: 'much later' })
    await player.playQueue([track(1)], 0)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(tokens[0]!()).toBe('tok-new')
  })

  it('sends no heartbeats while paused or buffering', async () => {
    const { player, api, audio } = setup(member)
    await player.playQueue([track(1)], 0)
    player.pause()
    expect(player.getState().status).toBe('paused')
    await vi.advanceTimersByTimeAsync(120_000)
    expect(api.heartbeat).not.toHaveBeenCalled()
    player.toggle()
    audio.fire('waiting')
    await vi.advanceTimersByTimeAsync(120_000)
    expect(api.heartbeat).not.toHaveBeenCalled()
    audio.fire('playing')
    await vi.advanceTimersByTimeAsync(30_000)
    expect(api.heartbeat).toHaveBeenCalledTimes(1)
  })

  it('ends the session and starts a new one when the track changes', async () => {
    const { player, api, handles } = setup(member)
    await player.playQueue([track(1), track(2)], 0)
    player.next()
    await vi.advanceTimersByTimeAsync(0)
    expect(api.endSession).toHaveBeenCalledWith('s1', {})
    expect(handles[0]!.destroy).toHaveBeenCalled()
    expect(api.play).toHaveBeenLastCalledWith('t2', { device: 'web' })
    expect(player.getState()).toMatchObject({ index: 1, status: 'playing' })
  })

  it('moves to the next track when one ends, and stops at the end of the queue', async () => {
    const { player, api, audio } = setup(member)
    await player.playQueue([track(1), track(2)], 0)
    audio.fire('ended')
    await vi.advanceTimersByTimeAsync(0)
    expect(player.getState().index).toBe(1)
    audio.fire('ended')
    await vi.advanceTimersByTimeAsync(0)
    expect(player.getState().status).toBe('idle')
    expect(api.endSession).toHaveBeenCalledTimes(2)
    // Replaying starts a new play session.
    player.toggle()
    await vi.advanceTimersByTimeAsync(0)
    expect(api.play).toHaveBeenCalledTimes(3)
  })

  it('ends the session with keepalive when the page goes away', async () => {
    const { player, api } = setup(member)
    await player.playQueue([track(1)], 0)
    player.handlePageHide()
    expect(api.endSession).toHaveBeenCalledWith('s1', { keepalive: true })
  })

  it('closes a grant that arrives after the listener has moved on', async () => {
    const { player, api } = setup(member)
    let release: (g: PlayGrant) => void = () => undefined
    api.play.mockImplementationOnce(() => new Promise<PlayGrant>((r) => (release = r)))
    const first = player.playQueue([track(1), track(2)], 0)
    const second = player.playAt(1)
    release({ sessionId: 'stale', playlistUrl: 'https://media.test/hls/t1/index.m3u8', token: 'x', expiresAt: 'later', heartbeatSeconds: 30 })
    await Promise.all([first, second])
    expect(api.endSession).toHaveBeenCalledWith('stale')
    expect(player.getState().current?.id).toBe('t2')
  })

  it('gives visitors the preview clip and a prompt to log in, without asking for a grant', async () => {
    const { player, api, audio, attach } = setup(null)
    await player.playQueue([track(1)], 0)
    expect(api.play).not.toHaveBeenCalled()
    expect(attach).not.toHaveBeenCalled()
    expect(audio.src).toBe('https://media.test/previews/t1.mp3')
    expect(player.getState()).toMatchObject({ mode: 'preview', status: 'playing', notice: { kind: 'login' } })
    await vi.advanceTimersByTimeAsync(120_000)
    expect(api.heartbeat).not.toHaveBeenCalled()
  })

  it('gives signed-in non-members the preview and a prompt to join', async () => {
    const { player } = setup(visitor)
    await player.playQueue([track(1)], 0)
    expect(player.getState()).toMatchObject({ mode: 'preview', notice: { kind: 'join' } })
  })

  it('asks for a grant for a non-member who lets us check Twitch subscriptions, and plays in full when given one', async () => {
    const subscriber: User = { ...visitor, twitch: { canCheckSubscriptions: true } }
    const { player, api, attach } = setup(subscriber)
    await player.playQueue([track(1)], 0)
    expect(api.play).toHaveBeenCalledWith('t1', { device: 'web' })
    expect(attach).toHaveBeenCalledTimes(1)
    expect(player.getState()).toMatchObject({ status: 'playing', mode: 'full', notice: null })
  })

  it('gives a Twitch-linked non-member the preview and a join prompt when the server says 402', async () => {
    const subscriber: User = { ...visitor, twitch: { canCheckSubscriptions: true } }
    const { player, api, audio } = setup(subscriber, [new ApiError(402, 'membership_required', 'not subscribed')])
    await player.playQueue([track(1)], 0)
    expect(api.play).toHaveBeenCalledTimes(1)
    expect(audio.src).toBe('https://media.test/previews/t1.mp3')
    expect(player.getState()).toMatchObject({ mode: 'preview', notice: { kind: 'join' } })
  })

  it('does not ask for a grant when Twitch is linked without permission to check subscriptions', async () => {
    const linkedOnly: User = { ...visitor, twitch: { canCheckSubscriptions: false } }
    const { player, api } = setup(linkedOnly)
    await player.playQueue([track(1)], 0)
    expect(api.play).not.toHaveBeenCalled()
    expect(player.getState()).toMatchObject({ mode: 'preview', notice: { kind: 'join' } })
  })

  it('asks for a grant for a non-member who lets us check Patreon memberships, and plays in full when given one', async () => {
    const patron: User = { ...visitor, patreon: { canCheckMemberships: true } }
    const { player, api, attach } = setup(patron)
    await player.playQueue([track(1)], 0)
    expect(api.play).toHaveBeenCalledWith('t1', { device: 'web' })
    expect(attach).toHaveBeenCalledTimes(1)
    expect(player.getState()).toMatchObject({ status: 'playing', mode: 'full', notice: null })
  })

  it('gives a Patreon-linked non-member the preview and a join prompt when the server says 402', async () => {
    const patron: User = { ...visitor, patreon: { canCheckMemberships: true } }
    const { player, api, audio } = setup(patron, [new ApiError(402, 'membership_required', 'pledge too low')])
    await player.playQueue([track(1)], 0)
    expect(api.play).toHaveBeenCalledTimes(1)
    expect(audio.src).toBe('https://media.test/previews/t1.mp3')
    expect(player.getState()).toMatchObject({ mode: 'preview', notice: { kind: 'join' } })
  })

  it('does not ask for a grant when Patreon is linked without permission to check memberships', async () => {
    const linkedOnly: User = { ...visitor, patreon: { canCheckMemberships: false } }
    const { player, api } = setup(linkedOnly)
    await player.playQueue([track(1)], 0)
    expect(api.play).not.toHaveBeenCalled()
    expect(player.getState()).toMatchObject({ mode: 'preview', notice: { kind: 'join' } })
  })

  it('falls back to the preview when the server says 402', async () => {
    const { player, audio } = setup(member, [new ApiError(402, 'membership_required', 'lapsed')])
    await player.playQueue([track(1)], 0)
    expect(audio.src).toBe('https://media.test/previews/t1.mp3')
    expect(player.getState()).toMatchObject({ mode: 'preview', notice: { kind: 'join' } })
  })

  it('says so when the account is playing on another device (429)', async () => {
    const { player } = setup(member, [new ApiError(429, 'rate_limited', 'too many')])
    await player.playQueue([track(1)], 0)
    expect(player.getState().status).toBe('error')
    expect(player.getState().notice?.message).toMatch(/another device/)
  })

  it('shows a clear message where protected playback is unsupported', async () => {
    const { player, attach, api } = setup(member)
    attach.mockRejectedValueOnce(new PlaybackUnsupportedError())
    await player.playQueue([track(1)], 0)
    expect(player.getState()).toMatchObject({ status: 'error', notice: { kind: 'unsupported' } })
    expect(api.endSession).toHaveBeenCalledWith('s1', {})
  })

  it('asks for a new play session once when the edge refuses the token, resuming in place', async () => {
    const { player, api, attach, callbacks, audio } = setup(member)
    await player.playQueue([track(1)], 0)
    audio.currentTime = 42
    audio.fire('timeupdate')
    callbacks[0]!.onFatal('auth', 'fragLoadError')
    await vi.advanceTimersByTimeAsync(0)
    expect(api.play).toHaveBeenCalledTimes(2)
    expect(attach.mock.calls[1]![4]).toBe(42)
    expect(player.getState().status).toBe('playing')
    callbacks[1]!.onFatal('auth', 'fragLoadError')
    await vi.advanceTimersByTimeAsync(0)
    expect(api.play).toHaveBeenCalledTimes(2)
    expect(player.getState().status).toBe('error')
  })

  it('skips a track that stops being playable (heartbeat 404)', async () => {
    const { player, api } = setup(member)
    api.heartbeat.mockRejectedValueOnce(new ApiError(404, 'not_found', 'gone'))
    await player.playQueue([track(1), track(2)], 0)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(player.getState().current?.id).toBe('t2')
    expect(player.getState().notice?.message).toMatch(/no longer available/)
  })

  it('stops with a join prompt when the membership lapses mid-track (heartbeat 402)', async () => {
    const { player, api, handles } = setup(member)
    api.heartbeat.mockRejectedValueOnce(new ApiError(402, 'membership_required', 'lapsed'))
    await player.playQueue([track(1)], 0)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(player.getState()).toMatchObject({ status: 'error', notice: { kind: 'join' } })
    expect(handles[0]!.destroy).toHaveBeenCalled()
  })

  it('remembers the volume and clears everything on stop', async () => {
    const { player, audio, api } = setup(member)
    await player.playQueue([track(1)], 0)
    player.setVolume(0.4)
    expect(audio.volume).toBe(0.4)
    expect(localStorage.getItem('radio.volume')).toBe('0.4')
    player.stop()
    expect(api.endSession).toHaveBeenCalledWith('s1', {})
    expect(player.getState()).toMatchObject({ status: 'idle', queue: [], current: null, volume: 0.4 })
  })
})
