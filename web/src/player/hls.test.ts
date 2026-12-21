import { beforeEach, describe, expect, it, vi } from 'vitest'

// hls.js is replaced by a fake that records how it was configured and lets the test fire its events.
type Handler = (event: string, data: unknown) => void
const made: FakeHls[] = []
let supported = true

class FakeHls {
  static isSupported = () => supported
  static Events = { FRAG_CHANGED: 'fragChanged', ERROR: 'error' }
  static ErrorTypes = { NETWORK_ERROR: 'networkError', MEDIA_ERROR: 'mediaError' }
  handlers = new Map<string, Handler>()
  loadSource = vi.fn()
  attachMedia = vi.fn()
  startLoad = vi.fn()
  recoverMediaError = vi.fn()
  destroy = vi.fn()
  constructor(readonly config: { xhrSetup: (xhr: XMLHttpRequest, url: string) => void; startPosition: number }) {
    made.push(this)
  }
  on(event: string, h: Handler) {
    this.handlers.set(event, h)
  }
  emit(event: string, data: unknown) {
    this.handlers.get(event)?.(event, data)
  }
}
vi.mock('hls.js', () => ({ default: FakeHls }))

const { attachHls, authConfig, PlaybackUnsupportedError, sameOrigin } = await import('./hls')

const PLAYLIST = 'https://media.test/hls/t1/index.m3u8'
type Setup = (xhr: XMLHttpRequest, url: string) => void
const setupOf = (playlistUrl: string, getToken: () => string) => authConfig(playlistUrl, getToken).xhrSetup as unknown as Setup
const fakeXhr = () => ({ setRequestHeader: vi.fn() }) as unknown as XMLHttpRequest & { setRequestHeader: ReturnType<typeof vi.fn> }

describe('authConfig', () => {
  it('adds the bearer token to playlist, key and segment requests', () => {
    const setup = setupOf(PLAYLIST, () => 'tok-1')
    for (const url of [PLAYLIST, 'https://media.test/hls/t1/key', 'https://media.test/hls/t1/seg0.ts']) {
      const xhr = fakeXhr()
      setup(xhr, url)
      expect(xhr.setRequestHeader).toHaveBeenCalledWith('Authorization', 'Bearer tok-1')
    }
  })

  it('reads the token for every request, so a refreshed token is used at once', () => {
    let token = 'tok-1'
    const setup = setupOf(PLAYLIST, () => token)
    const a = fakeXhr()
    setup(a, 'https://media.test/hls/t1/seg0.ts')
    token = 'tok-2'
    const b = fakeXhr()
    setup(b, 'https://media.test/hls/t1/seg1.ts')
    expect(a.setRequestHeader).toHaveBeenCalledWith('Authorization', 'Bearer tok-1')
    expect(b.setRequestHeader).toHaveBeenCalledWith('Authorization', 'Bearer tok-2')
  })

  it('never sends the token to another origin', () => {
    const xhr = fakeXhr()
    setupOf(PLAYLIST, () => 'tok-1')(xhr, 'https://elsewhere.test/hls/t1/seg0.ts')
    expect(xhr.setRequestHeader).not.toHaveBeenCalled()
    expect(sameOrigin('/hls/t1/key', '/hls/t1/index.m3u8', 'https://site.test/app')).toBe(true)
    expect(sameOrigin('not a url', PLAYLIST, undefined)).toBe(false)
  })
})

describe('attachHls', () => {
  const audio = {} as HTMLMediaElement
  beforeEach(() => {
    made.length = 0
    supported = true
    vi.useRealTimers()
  })

  it('loads the playlist through hls.js with the auth setup, and reports the playing segment', async () => {
    const h = await attachHls(audio, PLAYLIST, () => 'tok-1', { onFatal: vi.fn() }, 12)
    const hls = made[0]!
    expect(hls.loadSource).toHaveBeenCalledWith(PLAYLIST)
    expect(hls.attachMedia).toHaveBeenCalledWith(audio)
    expect(hls.config.startPosition).toBe(12)
    const xhr = fakeXhr()
    hls.config.xhrSetup(xhr, 'https://media.test/hls/t1/key')
    expect(xhr.setRequestHeader).toHaveBeenCalledWith('Authorization', 'Bearer tok-1')
    expect(h.segment()).toBe(-1)
    hls.emit('fragChanged', { frag: { sn: 4 } })
    expect(h.segment()).toBe(4)
    h.destroy()
    expect(hls.destroy).toHaveBeenCalled()
  })

  it('refuses clearly where Media Source Extensions are missing', async () => {
    supported = false
    await expect(attachHls(audio, PLAYLIST, () => 't', { onFatal: vi.fn() })).rejects.toBeInstanceOf(PlaybackUnsupportedError)
    expect(made).toHaveLength(0)
  })

  it('reports a 401 from the edge as an auth failure and a 403 as final', async () => {
    const onFatal = vi.fn()
    await attachHls(audio, PLAYLIST, () => 't', { onFatal })
    made[0]!.emit('error', { fatal: true, type: 'networkError', details: 'fragLoadError', response: { code: 401 } })
    made[0]!.emit('error', { fatal: true, type: 'networkError', details: 'keyLoadError', response: { code: 403 } })
    expect(onFatal.mock.calls).toEqual([
      ['auth', 'fragLoadError'],
      ['other', 'keyLoadError'],
    ])
  })

  it('ignores non-fatal errors, retries network errors, then gives up', async () => {
    const onFatal = vi.fn()
    await attachHls(audio, PLAYLIST, () => 't', { onFatal })
    const hls = made[0]!
    hls.emit('error', { fatal: false, type: 'networkError', details: 'fragLoadError' })
    expect(hls.startLoad).not.toHaveBeenCalled()
    for (let i = 0; i < 3; i++) hls.emit('error', { fatal: true, type: 'networkError', details: 'fragLoadError' })
    expect(hls.startLoad).toHaveBeenCalledTimes(3)
    expect(onFatal).not.toHaveBeenCalled()
    hls.emit('error', { fatal: true, type: 'networkError', details: 'fragLoadError' })
    expect(onFatal).toHaveBeenCalledWith('network', 'fragLoadError')
  })

  it('backs off when the edge answers 429', async () => {
    vi.useFakeTimers()
    const onFatal = vi.fn()
    await attachHls(audio, PLAYLIST, () => 't', { onFatal })
    const hls = made[0]!
    hls.emit('error', { fatal: true, type: 'networkError', details: 'fragLoadError', response: { code: 429 } })
    expect(hls.startLoad).not.toHaveBeenCalled()
    vi.advanceTimersByTime(2000)
    expect(hls.startLoad).toHaveBeenCalledTimes(1)
    hls.emit('error', { fatal: true, type: 'networkError', details: 'fragLoadError', response: { code: 429 } })
    vi.advanceTimersByTime(3999)
    expect(hls.startLoad).toHaveBeenCalledTimes(1)
    vi.advanceTimersByTime(1)
    expect(hls.startLoad).toHaveBeenCalledTimes(2)
    hls.emit('error', { fatal: true, type: 'networkError', details: 'fragLoadError', response: { code: 429 } })
    hls.emit('error', { fatal: true, type: 'networkError', details: 'fragLoadError', response: { code: 429 } })
    expect(onFatal).toHaveBeenCalledWith('busy', 'fragLoadError')
  })
})
