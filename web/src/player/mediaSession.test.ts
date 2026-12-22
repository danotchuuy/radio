import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Track, User } from '../api/types'
import { PlayerController, type PlayerDeps } from './controller'
import { artworkOf, connectMediaSession, playbackStateOf, positionState, trackMetadata } from './mediaSession'

const artist = { id: 'a1', slug: 'a', name: 'Artist A', imageUrl: null }
const track = (n: number, artworkUrl: string | null = `https://media.test/art/${n}.jpg`): Track => ({ id: `t${n}`, artist, releaseId: 'r1', title: `Track ${n}`, position: n, durationMs: 180_000, credits: [], status: 'live', previewUrl: `https://media.test/previews/t${n}.mp3`, artworkUrl })
const member: User = { id: 'u1', email: 'm@x.y', displayName: 'M', isAdmin: false, artistId: null, freshUntil: null, twitch: null, patreon: null, membership: { status: 'active', active: true, currentPeriodEnd: null, cancelAtPeriodEnd: false } }

describe('artworkOf', () => {
  it('lists the image as is, with a type only when the file name gives one', () => {
    expect(artworkOf('https://m.test/art/x.jpg')).toEqual([{ src: 'https://m.test/art/x.jpg', type: 'image/jpeg' }])
    expect(artworkOf('https://m.test/art/x.PNG?v=2')).toEqual([{ src: 'https://m.test/art/x.PNG?v=2', type: 'image/png' }])
    expect(artworkOf('https://m.test/art/x.webp')).toEqual([{ src: 'https://m.test/art/x.webp', type: 'image/webp' }])
    expect(artworkOf('https://m.test/art/x')).toEqual([{ src: 'https://m.test/art/x' }])
    expect(artworkOf('/mock-media/art/x.svg')).toEqual([{ src: '/mock-media/art/x.svg' }])
    expect(artworkOf(null)).toEqual([])
    expect(artworkOf('')).toEqual([])
  })
})

describe('trackMetadata', () => {
  it('has the title, artist, album and artwork', () => {
    expect(trackMetadata(track(1), 'Site')).toEqual({ title: 'Track 1', artist: 'Artist A', album: 'Site', artwork: [{ src: 'https://media.test/art/1.jpg', type: 'image/jpeg' }] })
    expect(trackMetadata(track(2, null), 'Site').artwork).toEqual([])
  })
})

describe('positionState', () => {
  it('converts to seconds', () => {
    expect(positionState(180_000, 30_500)).toEqual({ duration: 180, playbackRate: 1, position: 30.5 })
    expect(positionState(30_000, 0, 1.5)).toEqual({ duration: 30, playbackRate: 1.5, position: 0 })
  })
  it('is null while the duration is unknown', () => {
    for (const d of [0, -1, Number.NaN, Number.POSITIVE_INFINITY]) expect(positionState(d, 0)).toBeNull()
  })
  it('keeps the position within the track and the rate positive', () => {
    expect(positionState(10_000, 12_000)?.position).toBe(10)
    expect(positionState(10_000, -5)?.position).toBe(0)
    expect(positionState(10_000, Number.NaN)?.position).toBe(0)
    expect(positionState(10_000, 0, 0)?.playbackRate).toBe(1)
  })
})

describe('playbackStateOf', () => {
  it('maps the player status', () => {
    const t = track(1)
    expect(playbackStateOf({ current: null, status: 'idle' })).toBe('none')
    expect(playbackStateOf({ current: t, status: 'playing' })).toBe('playing')
    expect(playbackStateOf({ current: t, status: 'loading' })).toBe('playing')
    expect(playbackStateOf({ current: t, status: 'paused' })).toBe('paused')
    expect(playbackStateOf({ current: t, status: 'error' })).toBe('paused')
    expect(playbackStateOf({ current: t, status: 'idle' })).toBe('paused')
  })
})

/** A stand-in for HTMLAudioElement that lets the test fire media events. */
class FakeAudio extends EventTarget {
  src = ''
  currentTime = 0
  duration = Number.NaN
  volume = 1
  muted = false
  preload = ''
  paused = true
  fastSeek?: (t: number) => void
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
  timeTo(seconds: number) {
    this.currentTime = seconds
    this.dispatchEvent(new Event('timeupdate'))
  }
  durationTo(seconds: number) {
    this.duration = seconds
    this.dispatchEvent(new Event('durationchange'))
  }
}

/** A stand-in for navigator.mediaSession that checks position states the way browsers do. */
class FakeSession {
  metadata: MediaMetadataInit | null = null
  playbackState: MediaSessionPlaybackState = 'none'
  handlers = new Map<MediaSessionAction, MediaSessionActionHandler | null>()
  positions: (MediaPositionState | undefined)[] = []
  setActionHandler(action: MediaSessionAction, fn: MediaSessionActionHandler | null) {
    this.handlers.set(action, fn)
  }
  setPositionState(s?: MediaPositionState) {
    if (s && !(s.duration !== undefined && Number.isFinite(s.duration) && s.duration > 0 && s.position! >= 0 && s.position! <= s.duration && s.playbackRate !== 0)) throw new TypeError('bad position state')
    this.positions.push(s)
  }
  act(action: MediaSessionAction, details: Partial<MediaSessionActionDetails> = {}) {
    const fn = this.handlers.get(action)
    if (!fn) throw new Error(`no ${action} handler`)
    fn({ action, ...details })
  }
}
class FakeMetadata {
  constructor(init: MediaMetadataInit) {
    Object.assign(this, init)
  }
}

function setup(user: User | null = member) {
  const audio = new FakeAudio()
  const api = {
    play: vi.fn(async (trackId: string) => ({ sessionId: 's1', playlistUrl: `https://media.test/hls/${trackId}/index.m3u8`, token: 'tok', expiresAt: 'later', heartbeatSeconds: 30 })),
    heartbeat: vi.fn(async () => ({})),
    endSession: vi.fn(async () => undefined),
  }
  const attach = vi.fn(async () => ({ segment: () => 0, destroy: vi.fn() }))
  const player = new PlayerController({ api, getUser: () => user, createAudio: () => audio as unknown as HTMLAudioElement, attach, random: () => 0.5 } as unknown as PlayerDeps)
  const session = new FakeSession()
  let clock = 1000
  const disconnect = connectMediaSession(player, { album: 'Site', session: session as unknown as MediaSession, Metadata: FakeMetadata as unknown as typeof MediaMetadata, now: () => clock })
  const tick = (seconds: number) => (clock += seconds)
  return { player, audio, session, disconnect, tick }
}

describe('connectMediaSession', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    localStorage.clear()
  })
  afterEach(() => vi.useRealTimers())

  it('does nothing until a track is loaded', () => {
    const { session } = setup()
    expect(session.metadata).toBeNull()
    expect(session.handlers.size).toBe(0)
    expect(session.positions).toEqual([])
  })

  it('does nothing without the API', () => {
    const player = new PlayerController({ api: {}, getUser: () => null } as unknown as PlayerDeps)
    expect(() => connectMediaSession(player, { album: 'Site', session: undefined, Metadata: undefined })()).not.toThrow()
  })

  it('sets metadata, play state and position for the track, and follows track changes', async () => {
    const { player, session } = setup()
    await player.playQueue([track(1), track(2, null)], 0)
    expect(session.metadata).toEqual({ title: 'Track 1', artist: 'Artist A', album: 'Site', artwork: [{ src: 'https://media.test/art/1.jpg', type: 'image/jpeg' }] })
    expect(session.playbackState).toBe('playing')
    expect(session.positions.at(-1)).toEqual({ duration: 180, playbackRate: 1, position: 0 })
    player.next()
    await vi.advanceTimersByTimeAsync(0)
    expect(session.metadata).toMatchObject({ title: 'Track 2', artwork: [] })
    expect(session.positions.at(-1)).toEqual({ duration: 180, playbackRate: 1, position: 0 })
  })

  it('reports position on play, pause and seeks, but not on every time update', async () => {
    const { player, audio, session, tick } = setup()
    await player.playQueue([track(1)], 0)
    const n = session.positions.length
    for (let s = 1; s <= 20; s++) {
      tick(1)
      audio.timeTo(s)
    }
    expect(session.positions.length).toBe(n)
    player.pause()
    expect(session.playbackState).toBe('paused')
    expect(session.positions.at(-1)).toEqual({ duration: 180, playbackRate: 1, position: 20 })
    // Paused: the position does not move, so a seek of any size past the threshold is reported.
    player.seek(60_000)
    expect(session.positions.at(-1)?.position).toBe(60)
    player.toggle()
    await vi.advanceTimersByTimeAsync(0)
    expect(session.playbackState).toBe('playing')
    const m = session.positions.length
    tick(1)
    audio.timeTo(61)
    expect(session.positions.length).toBe(m)
    // A seek while playing is told apart from playback.
    player.seekBy(-10_000)
    expect(session.positions.at(-1)?.position).toBe(51)
  })

  it('uses the preview duration in preview mode, and never the full one', async () => {
    const { player, audio, session } = setup(null)
    await player.playQueue([track(1)], 0)
    expect(player.getState().mode).toBe('preview')
    expect(session.positions.every((p) => p === undefined)).toBe(true)
    audio.durationTo(30)
    expect(session.positions.at(-1)).toEqual({ duration: 30, playbackRate: 1, position: 0 })
    audio.timeTo(45)
    expect(session.positions.every((p) => !p || p.position! <= p.duration!)).toBe(true)
  })

  it('handles the OS actions', async () => {
    const { player, audio, session } = setup()
    await player.playQueue([track(1), track(2), track(3)], 0)
    session.act('pause')
    expect(player.getState().status).toBe('paused')
    session.act('play')
    await vi.advanceTimersByTimeAsync(0)
    expect(player.getState().status).toBe('playing')
    // Play while playing does not pause.
    session.act('play')
    expect(player.getState().status).toBe('playing')
    session.act('stop')
    expect(player.getState()).toMatchObject({ status: 'paused', index: 0 })
    expect(player.getState().queue).toHaveLength(3)
    session.act('play')
    await vi.advanceTimersByTimeAsync(0)
    session.act('seekto', { seekTime: 42 })
    expect(audio.currentTime).toBe(42)
    session.act('seekforward', {})
    expect(audio.currentTime).toBe(52)
    session.act('seekbackward', { seekOffset: 5 })
    expect(audio.currentTime).toBe(47)
    session.act('seekto', { seekTime: Number.NaN })
    expect(audio.currentTime).toBe(47)
    session.act('nexttrack')
    await vi.advanceTimersByTimeAsync(0)
    expect(player.getState().current?.id).toBe('t2')
    session.act('previoustrack')
    await vi.advanceTimersByTimeAsync(0)
    expect(player.getState().current?.id).toBe('t1')
    // On the first track, previous restarts it.
    audio.timeTo(20)
    session.act('previoustrack')
    expect(audio.currentTime).toBe(0)
  })

  it('uses fastSeek when the OS asks for it and the browser has it', async () => {
    const { player, audio, session } = setup()
    await player.playQueue([track(1)], 0)
    audio.fastSeek = vi.fn((t: number) => {
      audio.currentTime = t
    })
    session.act('seekto', { seekTime: 30, fastSeek: true })
    expect(audio.fastSeek).toHaveBeenCalledWith(30)
    session.act('seekto', { seekTime: 40 })
    expect(audio.fastSeek).toHaveBeenCalledTimes(1)
    expect(audio.currentTime).toBe(40)
  })

  it('greys out next on the last track unless repeat all is on', async () => {
    const { player, session } = setup()
    await player.playQueue([track(1), track(2)], 0)
    expect(session.handlers.get('nexttrack')).toBeTypeOf('function')
    expect(session.handlers.get('previoustrack')).toBeTypeOf('function')
    player.next()
    await vi.advanceTimersByTimeAsync(0)
    expect(session.handlers.get('nexttrack')).toBeNull()
    expect(session.handlers.get('previoustrack')).toBeTypeOf('function')
    player.cycleRepeat()
    expect(player.getState().repeat).toBe('all')
    expect(session.handlers.get('nexttrack')).toBeTypeOf('function')
    session.act('nexttrack')
    await vi.advanceTimersByTimeAsync(0)
    expect(player.getState().current?.id).toBe('t1')
    player.cycleRepeat()
    player.cycleRepeat()
    expect(player.getState().repeat).toBe('off')
    expect(session.handlers.get('nexttrack')).toBeTypeOf('function')
  })

  it('clears everything when the player stops, and on disconnect', async () => {
    const { player, session, disconnect } = setup()
    await player.playQueue([track(1)], 0)
    player.stop()
    expect(session.metadata).toBeNull()
    expect(session.playbackState).toBe('none')
    expect(session.positions.at(-1)).toBeUndefined()
    expect([...session.handlers.values()].every((h) => h === null)).toBe(true)
    await player.playQueue([track(2)], 0)
    expect(session.metadata).toMatchObject({ title: 'Track 2' })
    expect(session.handlers.get('pause')).toBeTypeOf('function')
    disconnect()
    expect(session.metadata).toBeNull()
    expect([...session.handlers.values()].every((h) => h === null)).toBe(true)
    // Disconnected: later changes are not reported.
    await player.playQueue([track(3)], 0)
    expect(session.metadata).toBeNull()
  })

  it('shows the rest when the browser refuses the artwork', async () => {
    const { player } = setup()
    const session = new FakeSession()
    class Picky extends FakeMetadata {
      constructor(init: MediaMetadataInit) {
        if (init.artwork?.length) throw new TypeError('bad artwork URL')
        super(init)
      }
    }
    connectMediaSession(player, { album: 'Site', session: session as unknown as MediaSession, Metadata: Picky as unknown as typeof MediaMetadata })
    await player.playQueue([track(1)], 0)
    expect(session.metadata).toMatchObject({ title: 'Track 1', artwork: [] })
  })
})
