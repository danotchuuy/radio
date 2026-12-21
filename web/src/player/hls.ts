import type Hls from 'hls.js'
import type { ErrorData, HlsConfig } from 'hls.js'

export class PlaybackUnsupportedError extends Error {
  constructor() {
    super(
      'This browser cannot play full tracks here. Protected streaming needs Media Source Extensions, ' +
        'which this browser does not offer. Try a current version of Chrome, Firefox, Edge or Safari.',
    )
    this.name = 'PlaybackUnsupportedError'
  }
}

export type HlsHandle = {
  /** Sequence number of the segment being played, or -1 before the first one. */
  segment: () => number
  destroy: () => void
}

/** `auth`: the edge answered 401 (missing or bad token). `busy`: it kept answering 429. */
export type HlsFatalReason = 'auth' | 'busy' | 'network' | 'media' | 'other'

export type HlsCallbacks = {
  /** Playback cannot continue. */
  onFatal: (reason: HlsFatalReason, detail: string) => void
}

/** True when `url` is served from the same origin as the playlist (the edge Worker). */
export function sameOrigin(url: string, playlistUrl: string, base = globalThis.location?.href): boolean {
  try {
    return new URL(url, base).origin === new URL(playlistUrl, base).origin
  } catch {
    return false
  }
}

/**
 * The hls.js settings that carry the token. `xhrSetup` runs for every playlist, key and
 * segment request, and reads the token each time so a refreshed one is picked up at once.
 * The header is sent only to the playlist's own origin, never to another host a playlist
 * might point at.
 */
export function authConfig(playlistUrl: string, getToken: () => string): Partial<HlsConfig> {
  return {
    xhrSetup(xhr, url) {
      if (sameOrigin(url, playlistUrl)) xhr.setRequestHeader('Authorization', `Bearer ${getToken()}`)
    },
  }
}

/**
 * Plays an encrypted HLS playlist through hls.js. Native HLS (Safari) is deliberately not
 * used even where it exists, because a media element cannot add the Authorization header.
 */
export async function attachHls(
  audio: HTMLMediaElement,
  playlistUrl: string,
  getToken: () => string,
  cb: HlsCallbacks,
  startAtSeconds = 0,
): Promise<HlsHandle> {
  const { default: HlsCtor } = await import('hls.js')
  if (!HlsCtor.isSupported()) throw new PlaybackUnsupportedError()

  const hls: Hls = new HlsCtor({
    ...authConfig(playlistUrl, getToken),
    startPosition: startAtSeconds > 0 ? startAtSeconds : -1,
    // Stay close to real time: the edge slows and flags accounts that fetch far ahead.
    maxBufferLength: 20,
    maxMaxBufferLength: 30,
  })
  let segment = -1
  let mediaRecoveries = 0
  let networkRetries = 0
  let retryTimer: ReturnType<typeof setTimeout> | undefined

  hls.on(HlsCtor.Events.FRAG_CHANGED, (_e, data) => {
    if (typeof data.frag.sn === 'number') segment = data.frag.sn
    networkRetries = 0
  })
  hls.on(HlsCtor.Events.ERROR, (_e, data: ErrorData) => {
    if (!data.fatal) return
    const code = data.response?.code
    if (code === 401) return cb.onFatal('auth', data.details)
    // 403 is a token for another track: a new token for this session would not help.
    if (code === 403) return cb.onFatal('other', data.details)
    if (code === 429) {
      // The edge is rate-limiting this account: back off, longer each time, then give up.
      if (networkRetries >= 3) return cb.onFatal('busy', data.details)
      networkRetries++
      retryTimer = setTimeout(() => hls.startLoad(), 2000 * 2 ** (networkRetries - 1))
      return
    }
    if (data.type === HlsCtor.ErrorTypes.NETWORK_ERROR && networkRetries < 3) {
      networkRetries++
      hls.startLoad()
      return
    }
    if (data.type === HlsCtor.ErrorTypes.MEDIA_ERROR && mediaRecoveries < 2) {
      mediaRecoveries++
      hls.recoverMediaError()
      return
    }
    cb.onFatal(
      data.type === HlsCtor.ErrorTypes.NETWORK_ERROR ? 'network' : data.type === HlsCtor.ErrorTypes.MEDIA_ERROR ? 'media' : 'other',
      data.details,
    )
  })

  hls.loadSource(playlistUrl)
  hls.attachMedia(audio)
  return {
    segment: () => segment,
    destroy: () => {
      if (retryTimer) clearTimeout(retryTimer)
      hls.destroy()
    },
  }
}
