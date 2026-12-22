import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import type { HeartbeatResult, PlayGrant, StationBatch, StationReason, Track, User } from '../api/types'
import { activeShuffle, PlayerController, type PlayerDeps } from './controller'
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

/** A small repeatable random source (mulberry32). */
const seeded = (seed: number) => () => {
  seed = (seed + 0x6d2b79f5) | 0
  let t = Math.imul(seed ^ (seed >>> 15), 1 | seed)
  t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
  return ((t ^ (t >>> 14)) >>> 0) / 4294967296
}
const tracks = (n: number) => Array.from({ length: n }, (_, i) => track(i + 1))
const sorted = (xs: number[]) => [...xs].sort((a, b) => a - b)

function setup(user: User | null, playResults: (PlayGrant | Error)[] = [], random = seeded(7), hasGrant?: (artistId: string) => boolean) {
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
    stationNext: vi.fn(async (_seed: string, _exclude?: string[]): Promise<StationBatch> => {
      throw new Error('no station in this test')
    }),
  }
  const attach = vi.fn(async (_a: unknown, _url: string, getToken: () => string, cb: HlsCallbacks, _startAt?: number) => {
    callbacks.push(cb)
    tokens.push(getToken)
    const handle = { segment: () => 3, destroy: vi.fn() }
    handles.push(handle)
    return handle
  })
  const player = new PlayerController({ api, getUser: () => user, hasGrant, createAudio: () => audio as unknown as HTMLAudioElement, attach, random } as unknown as PlayerDeps)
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

  it('keeps a seek made while the track is still loading and starts there', async () => {
    const { player, attach } = setup(member)
    const started = player.playQueue([track(1)], 0)
    expect(player.getState()).toMatchObject({ status: 'loading', mode: null })
    player.seek(42_000)
    expect(player.getState().positionMs).toBe(42_000)
    await started
    expect(attach.mock.calls[0]![4]).toBe(42)
    // The next track starts from the beginning again.
    await player.playQueue([track(2)], 0)
    expect(attach.mock.calls[1]![4]).toBe(0)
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

  it('asks for a grant for a non-member the artist gave access to, and plays in full', async () => {
    const { player, api, attach } = setup(visitor, [], seeded(7), (id) => id === 'a1')
    await player.playQueue([track(1)], 0)
    expect(api.play).toHaveBeenCalledWith('t1', { device: 'web' })
    expect(attach).toHaveBeenCalledTimes(1)
    expect(player.getState()).toMatchObject({ status: 'playing', mode: 'full', notice: null })
  })

  it('gives the preview when access from the artist has ended (402)', async () => {
    const { player, audio } = setup(visitor, [new ApiError(402, 'membership_required', 'revoked')], seeded(7), () => true)
    await player.playQueue([track(1)], 0)
    expect(audio.src).toBe('https://media.test/previews/t1.mp3')
    expect(player.getState()).toMatchObject({ mode: 'preview', notice: { kind: 'join' } })
  })

  it('does not ask for a grant for another artist than the one who gave access', async () => {
    const { player, api } = setup(visitor, [], seeded(7), (id) => id === 'someone-else')
    await player.playQueue([track(1)], 0)
    expect(api.play).not.toHaveBeenCalled()
    expect(player.getState()).toMatchObject({ mode: 'preview' })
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

  describe('shuffle and repeat', () => {
    /** Plays through by pressing Next until the end, returning the queue indices in the order heard. */
    async function playThrough(player: PlayerController) {
      const heard = [player.getState().index]
      while (player.hasNext()) {
        player.next()
        await vi.advanceTimersByTimeAsync(0)
        heard.push(player.getState().index)
      }
      return heard
    }

    it('turning shuffle on keeps the current track and shuffles the rest after it; off goes back to queue order', async () => {
      const { player } = setup(member)
      await player.playQueue(tracks(6), 2)
      player.toggleShuffle()
      const s = player.getState()
      expect(s).toMatchObject({ shuffle: true, index: 2, status: 'playing' })
      expect(s.queue.map((t) => t.id)).toEqual(['t1', 't2', 't3', 't4', 't5', 't6'])
      expect(s.order[0]).toBe(2)
      expect(sorted(s.order)).toEqual([0, 1, 2, 3, 4, 5])
      expect(s.order).not.toEqual([2, 0, 1, 3, 4, 5])
      // Every track once, in the shuffled order, then nothing more.
      const heard = await playThrough(player)
      expect(heard).toEqual(s.order)
      // Off: carry on from the current track in queue order.
      player.toggleShuffle()
      expect(player.getState()).toMatchObject({ shuffle: false, order: [0, 1, 2, 3, 4, 5], index: heard.at(-1) })
    })

    it('plays the chosen track first when a queue starts with shuffle on', async () => {
      const { player, api } = setup(member)
      player.toggleShuffle()
      await player.playQueue(tracks(5), 3)
      expect(api.play).toHaveBeenLastCalledWith('t4', { device: 'web' })
      expect(player.getState().order[0]).toBe(3)
      const heard = await playThrough(player)
      expect(sorted(heard)).toEqual([0, 1, 2, 3, 4])
    })

    it('previous follows the play order and still restarts a track more than 3 s in', async () => {
      const { player, audio } = setup(member)
      player.toggleShuffle()
      await player.playQueue(tracks(4), 0)
      const order = player.getState().order
      player.previous()
      expect(player.getState().index).toBe(order[0])
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().index).toBe(order[2])
      audio.currentTime = 5
      audio.fire('timeupdate')
      player.previous()
      expect(player.getState().index).toBe(order[2])
      expect(audio.currentTime).toBe(0)
      audio.fire('timeupdate')
      player.previous()
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().index).toBe(order[1])
    })

    it('moves on in play order when a track ends', async () => {
      const { player, audio } = setup(member)
      player.toggleShuffle()
      await player.playQueue(tracks(4), 1)
      const order = player.getState().order
      audio.fire('ended')
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().index).toBe(order[1])
    })

    it('repeat all starts again from the first track after the last', async () => {
      const { player, audio } = setup(member)
      await player.playQueue(tracks(3), 2)
      expect(player.hasNext()).toBe(false)
      player.cycleRepeat()
      expect(player.getState().repeat).toBe('all')
      expect(player.hasNext()).toBe(true)
      audio.fire('ended')
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState()).toMatchObject({ index: 0, status: 'playing' })
      void player.playAt(2)
      await vi.advanceTimersByTimeAsync(0)
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().index).toBe(0)
    })

    it('repeat all with shuffle reshuffles each round, not starting with the track that just ended', async () => {
      const { player, audio } = setup(member)
      player.toggleShuffle()
      player.cycleRepeat()
      await player.playQueue(tracks(5), 0)
      const rounds: number[][] = []
      for (let r = 0; r < 6; r++) {
        const order = player.getState().order
        rounds.push(order)
        expect(player.getState().index).toBe(order[0])
        for (let i = 1; i < order.length; i++) {
          audio.fire('ended')
          await vi.advanceTimersByTimeAsync(0)
          expect(player.getState().index).toBe(order[i])
        }
        audio.fire('ended')
        await vi.advanceTimersByTimeAsync(0)
        expect(player.getState().index).not.toBe(order.at(-1))
      }
      expect(new Set(rounds.map((o) => o.join())).size).toBeGreaterThan(1)
    })

    it('repeat one replays a track that ends with a new play session; Next and Previous still move', async () => {
      const { player, api, audio } = setup(member)
      await player.playQueue(tracks(3), 1)
      player.cycleRepeat()
      player.cycleRepeat()
      expect(player.getState().repeat).toBe('one')
      audio.fire('ended')
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState()).toMatchObject({ index: 1, status: 'playing' })
      expect(api.play).toHaveBeenCalledTimes(2)
      expect(api.endSession).toHaveBeenCalledWith('s1', {})
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().index).toBe(2)
      // At the end of the queue, Next has nowhere to go under repeat one.
      expect(player.hasNext()).toBe(false)
      player.previous()
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().index).toBe(1)
      player.cycleRepeat()
      expect(player.getState().repeat).toBe('off')
    })

    it('mixes added tracks into the part not played yet, and keeps the order right when one is removed', async () => {
      const { player } = setup(member)
      player.toggleShuffle()
      await player.playQueue(tracks(4), 0)
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      const before = player.getState().order
      player.enqueue([track(5), track(6)])
      let s = player.getState()
      expect(s.queue).toHaveLength(6)
      expect(s.order.slice(0, 2)).toEqual(before.slice(0, 2))
      expect(sorted(s.order)).toEqual([0, 1, 2, 3, 4, 5])
      expect(s.order.filter((i) => i < 4)).toEqual(before)
      // Remove a queue entry: the play order of what is left stays the same, and so does the current track.
      const ids = () => player.getState().order.map((i) => player.getState().queue[i]!.id)
      const heardBefore = ids()
      const victim = s.order.at(-1)!
      const removedId = s.queue[victim]!.id
      player.removeFromQueue(victim)
      s = player.getState()
      expect(ids()).toEqual(heardBefore.filter((id) => id !== removedId))
      expect(s.queue[s.index]!.id).toBe(s.current!.id)
      expect(sorted(s.order)).toEqual([0, 1, 2, 3, 4])
      // Also the first queue entry (it played first, so the current track comes after it), which renumbers the rest.
      expect(s.index).toBeGreaterThan(0)
      const left = ids().filter((id) => id !== 't1')
      player.removeFromQueue(0)
      expect(ids()).toEqual(left)
      expect(player.getState().queue[player.getState().index]!.id).toBe(player.getState().current!.id)
    })

    it('skips an unavailable track to the next in play order', async () => {
      const { player, api } = setup(member)
      player.toggleShuffle()
      api.heartbeat.mockRejectedValueOnce(new ApiError(404, 'not_found', 'gone'))
      await player.playQueue(tracks(5), 2)
      const order = player.getState().order
      await vi.advanceTimersByTimeAsync(30_000)
      expect(player.getState().index).toBe(order[1])
      expect(player.getState().notice?.message).toMatch(/no longer available, so it was skipped/)
    })

    it('does not replay an unavailable track under repeat one', async () => {
      const { player, api } = setup(member)
      player.cycleRepeat()
      player.cycleRepeat()
      api.heartbeat.mockRejectedValueOnce(new ApiError(404, 'not_found', 'gone'))
      await player.playQueue(tracks(2), 0)
      await vi.advanceTimersByTimeAsync(30_000)
      expect(player.getState().current?.id).toBe('t2')
    })

    it('remembers shuffle and repeat on this browser, also across stop', async () => {
      const { player } = setup(member)
      player.toggleShuffle()
      player.cycleRepeat()
      expect(localStorage.getItem('radio.shuffle')).toBe('1')
      expect(localStorage.getItem('radio.repeat')).toBe('all')
      player.stop()
      expect(player.getState()).toMatchObject({ shuffle: true, repeat: 'all' })
      const again = setup(member).player
      expect(again.getState()).toMatchObject({ shuffle: true, repeat: 'all' })
      again.toggleShuffle()
      again.cycleRepeat()
      expect(setup(member).player.getState()).toMatchObject({ shuffle: false, repeat: 'one' })
    })
  })

  describe('stations', () => {
    const other = { id: 'a2', slug: 'b', name: 'B', imageUrl: null }
    /** Tracks t<from>..t<from+n-1>, alternating artists as a station would. */
    const stationTracks = (from: number, n: number): Track[] => Array.from({ length: n }, (_, i) => ({ ...track(from + i), artist: i % 2 ? other : artist }))
    const batch = (items: Track[], reason: StationReason = { kind: 'shared_genres', genres: ['folk'] }): StationBatch => ({
      seed: { kind: 'genre', id: 'folk', title: 'Folk', genres: ['folk'] },
      items: items.map((t) => ({ track: t, reason })),
    })
    function deferred<T>() {
      let resolve!: (v: T) => void
      let reject!: (e: unknown) => void
      const promise = new Promise<T>((res, rej) => {
        resolve = res
        reject = rej
      })
      return { promise, resolve, reject }
    }
    const ids = (ts: Track[]) => ts.map((t) => t.id)

    it('starts a track station with that track, in the station order even with shuffle on, and names it', async () => {
      const { player, api } = setup(member)
      player.toggleShuffle()
      const items = stationTracks(1, 8)
      api.stationNext.mockResolvedValueOnce({ seed: { kind: 'track', id: 't1', title: 'Track 1', genres: ['folk'] }, items: items.map((t, i) => ({ track: t, reason: i ? { kind: 'shared_genres', genres: ['folk'] } : { kind: 'seed' } })) })
      await player.startStation('track:t1', { track: items[0] })
      const s = player.getState()
      expect(api.stationNext).toHaveBeenCalledWith('track:t1', [])
      expect(s).toMatchObject({ index: 0, status: 'playing', order: [0, 1, 2, 3, 4, 5, 6, 7], shuffle: true })
      expect(s.current?.id).toBe('t1')
      expect(s.station).toMatchObject({ seed: 'track:t1', kind: 'track', title: 'Track 1', exhausted: false, loading: false })
      expect(s.station?.reasons['t1']).toEqual({ kind: 'seed' })
      expect(s.station?.reasons['t2']).toEqual({ kind: 'shared_genres', genres: ['folk'] })
      expect(player.isStationTrack('t2')).toBe(true)
      // Shuffle is kept as a setting but cannot be changed during a station.
      player.toggleShuffle()
      expect(player.getState()).toMatchObject({ shuffle: true, order: [0, 1, 2, 3, 4, 5, 6, 7] })
      expect(localStorage.getItem('radio.shuffle')).toBe('1')
    })

    it('puts the seed track first when the server left it out (played lately)', async () => {
      const { player, api } = setup(member)
      const seed = track(9)
      api.stationNext.mockResolvedValueOnce(batch([...stationTracks(1, 3), seed]))
      await player.startStation('track:t9', { track: seed })
      expect(ids(player.getState().queue)).toEqual(['t9', 't1', 't2', 't3'])
      expect(player.getState().station?.reasons['t9']).toEqual({ kind: 'seed' })
      expect(player.getState().current?.id).toBe('t9')
    })

    it('keeps playing the current track when its own station starts', async () => {
      const { player, api } = setup(member)
      await player.playQueue([track(1), track(2)], 0)
      expect(api.play).toHaveBeenCalledTimes(1)
      api.stationNext.mockResolvedValueOnce(batch(stationTracks(1, 8)))
      await player.startStation('track:t1', { track: track(1) })
      expect(api.play).toHaveBeenCalledTimes(1)
      expect(player.getState()).toMatchObject({ index: 0, status: 'playing' })
      expect(player.getState().queue).toHaveLength(8)
    })

    it('refills when three station tracks or fewer are left, sending everything queued as exclude', async () => {
      const { player, api, audio } = setup(member)
      const first = stationTracks(1, 5)
      api.stationNext.mockResolvedValueOnce(batch(first))
      await player.startStation('genre:folk')
      // Four left after the first: not yet.
      expect(api.stationNext).toHaveBeenCalledTimes(1)
      const more = stationTracks(6, 4)
      api.stationNext.mockResolvedValueOnce(batch(more, { kind: 'discovery' }))
      audio.fire('ended')
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().index).toBe(1)
      expect(api.stationNext).toHaveBeenCalledTimes(2)
      expect(api.stationNext).toHaveBeenLastCalledWith('genre:folk', ids(first))
      const s = player.getState()
      expect(ids(s.queue)).toEqual([...ids(first), ...ids(more)])
      expect(s.order).toEqual([0, 1, 2, 3, 4, 5, 6, 7, 8])
      expect(s.station).toMatchObject({ ids: [...ids(first), ...ids(more)], loading: false, exhausted: false })
      expect(s.station?.reasons['t7']).toEqual({ kind: 'discovery' })
      // Seven left: no request on the next track.
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(api.stationNext).toHaveBeenCalledTimes(2)
    })

    it('asks once at a time, drops tracks already queued, and stops asking when the server has nothing more', async () => {
      const { player, api } = setup(member)
      api.stationNext.mockResolvedValueOnce(batch(stationTracks(1, 3)))
      const pending = deferred<StationBatch>()
      api.stationNext.mockReturnValueOnce(pending.promise)
      await player.startStation('genre:folk')
      // Two left: the refill starts at once; moving on does not send a second one.
      expect(player.getState().station?.loading).toBe(true)
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(api.stationNext).toHaveBeenCalledTimes(2)
      pending.resolve(batch([track(2), track(4)]))
      await vi.advanceTimersByTimeAsync(0)
      expect(ids(player.getState().queue)).toEqual(['t1', 't2', 't3', 't4'])
      api.stationNext.mockResolvedValue(batch([]))
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().station?.exhausted).toBe(true)
      const calls = api.stationNext.mock.calls.length
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().current?.id).toBe('t4')
      expect(player.hasNext()).toBe(false)
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(api.stationNext).toHaveBeenCalledTimes(calls)
    })

    it('tries again at the next track after a failed refill', async () => {
      const { player, api } = setup(member)
      api.stationNext.mockResolvedValueOnce(batch(stationTracks(1, 4)))
      api.stationNext.mockRejectedValueOnce(new ApiError(0, 'network', 'offline'))
      await player.startStation('genre:folk')
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().station).toMatchObject({ loading: false, exhausted: false })
      api.stationNext.mockResolvedValueOnce(batch(stationTracks(5, 2)))
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().queue).toHaveLength(6)
    })

    it('Next at the very end of a station waits for the next batch', async () => {
      const { player, api } = setup(member)
      api.stationNext.mockResolvedValueOnce(batch([track(1)]))
      const pending = deferred<StationBatch>()
      api.stationNext.mockReturnValueOnce(pending.promise)
      await player.startStation('genre:folk')
      expect(player.hasNext()).toBe(true)
      player.next()
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().current?.id).toBe('t1')
      pending.resolve(batch([track(2), track(3)]))
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().current?.id).toBe('t2')
    })

    it('a track that ends at the very end of a station plays the next batch', async () => {
      const { player, api, audio } = setup(member)
      api.stationNext.mockResolvedValueOnce(batch([track(1)]))
      const pending = deferred<StationBatch>()
      api.stationNext.mockReturnValueOnce(pending.promise)
      await player.startStation('genre:folk')
      audio.fire('ended')
      await vi.advanceTimersByTimeAsync(0)
      pending.resolve(batch([track(2)]))
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState()).toMatchObject({ index: 1, status: 'playing' })
    })

    it('playing anything else ends the station, and a late batch is dropped', async () => {
      const { player, api } = setup(member)
      player.toggleShuffle()
      api.stationNext.mockResolvedValueOnce(batch(stationTracks(1, 2)))
      const pending = deferred<StationBatch>()
      api.stationNext.mockReturnValueOnce(pending.promise)
      await player.startStation('genre:folk')
      await player.playQueue(tracks(4), 0)
      pending.resolve(batch(stationTracks(10, 3)))
      await vi.advanceTimersByTimeAsync(0)
      const s = player.getState()
      expect(s.station).toBeNull()
      expect(s.queue).toHaveLength(4)
      // The listener's shuffle applies again.
      expect(s.order).not.toEqual([0, 1, 2, 3])
      expect(sorted(s.order)).toEqual([0, 1, 2, 3])
    })

    it('a station that answers after something else started playing is dropped', async () => {
      const { player, api } = setup(member)
      const pending = deferred<StationBatch>()
      api.stationNext.mockReturnValueOnce(pending.promise)
      const started = player.startStation('genre:folk')
      await player.playQueue(tracks(2), 0)
      pending.resolve(batch(stationTracks(5, 5)))
      await started
      expect(player.getState().station).toBeNull()
      expect(player.getState().current?.id).toBe('t1')
    })

    it('fails without touching the queue when the station has nothing or cannot be reached', async () => {
      const { player, api } = setup(member)
      await player.playQueue(tracks(2), 0)
      api.stationNext.mockResolvedValueOnce(batch([]))
      await expect(player.startStation('genre:folk')).rejects.toThrow(/nothing to play/)
      api.stationNext.mockRejectedValueOnce(new ApiError(404, 'not_found', 'Not found.'))
      await expect(player.startStation('genre:nope')).rejects.toThrow('Not found.')
      expect(player.getState()).toMatchObject({ station: null, index: 0 })
      expect(player.getState().queue).toHaveLength(2)
    })

    it('repeat all loops the station tracks queued so far without refilling; repeat one replays; leaving repeat all refills', async () => {
      const { player, api, audio } = setup(member)
      api.stationNext.mockResolvedValueOnce(batch(stationTracks(1, 4)))
      await player.startStation('genre:folk')
      // Four queued, at most three ahead: the station would refill now, but the request is held.
      api.stationNext.mockClear()
      player.cycleRepeat()
      expect(player.getState().repeat).toBe('all')
      for (let i = 0; i < 3; i++) {
        audio.fire('ended')
        await vi.advanceTimersByTimeAsync(0)
      }
      expect(player.getState().index).toBe(3)
      expect(player.hasNext()).toBe(true)
      audio.fire('ended')
      await vi.advanceTimersByTimeAsync(0)
      // Back to the first station track, and nothing was fetched.
      expect(player.getState().index).toBe(0)
      expect(api.stationNext).not.toHaveBeenCalled()
      player.cycleRepeat()
      expect(player.getState().repeat).toBe('one')
      // Leaving repeat all lets the station refill again.
      expect(api.stationNext).toHaveBeenCalledTimes(1)
      audio.fire('ended')
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().index).toBe(0)
      player.cycleRepeat()
      expect(player.getState().repeat).toBe('off')
      audio.fire('ended')
      await vi.advanceTimersByTimeAsync(0)
      expect(player.getState().index).toBe(1)
      expect(activeShuffle({ shuffle: true, station: player.getState().station })).toBe(false)
    })

    it('tracks added by hand go after the station tracks and get no reason; removing tracks can bring the refill forward', async () => {
      const { player, api } = setup(member)
      api.stationNext.mockResolvedValueOnce(batch(stationTracks(1, 6)))
      await player.startStation('genre:folk')
      player.enqueue([track(20)])
      expect(ids(player.getState().queue).at(-1)).toBe('t20')
      expect(player.isStationTrack('t20')).toBe(false)
      expect(api.stationNext).toHaveBeenCalledTimes(1)
      api.stationNext.mockResolvedValueOnce(batch(stationTracks(7, 2)))
      // Five station tracks after the current one; removing two leaves three.
      player.removeFromQueue(5)
      player.removeFromQueue(4)
      await vi.advanceTimersByTimeAsync(0)
      expect(api.stationNext).toHaveBeenCalledTimes(2)
      expect(api.stationNext).toHaveBeenLastCalledWith('genre:folk', ['t1', 't2', 't3', 't4', 't5', 't6'])
      expect(ids(player.getState().queue)).toEqual(['t1', 't2', 't3', 't4', 't20', 't7', 't8'])
    })

    it('stop ends the station', async () => {
      const { player, api } = setup(member)
      api.stationNext.mockResolvedValueOnce(batch(stationTracks(1, 8)))
      await player.startStation('genre:folk')
      player.stop()
      expect(player.getState().station).toBeNull()
    })
  })
})
