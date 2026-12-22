import type { Track } from '../api/types'
import type { PlayerController, PlayerState } from './controller'

// The Media Session API is what the operating system reads for its media controls: Windows'
// transport controls and media keys, phone lock screens, headphone buttons and now-playing tools.

/** How far the OS "seek backward / forward" buttons move when they do not say. */
export const SEEK_STEP_S = 10

/** A position report further than this from where the last one has since moved to counts as a seek. */
const JUMP_S = 1.5

const imageTypes: Record<string, string> = { jpg: 'image/jpeg', jpeg: 'image/jpeg', png: 'image/png', webp: 'image/webp' }

/**
 * The artwork list for a track. Artwork is square but its pixel size varies with the upload,
 * so no `sizes` is given (the browser then measures the image itself). The type is given only
 * when the file name says it; the server only stores .jpg, .png and .webp under those types.
 */
export function artworkOf(url: string | null | undefined): MediaImage[] {
  if (!url) return []
  const ext = /\.([a-z0-9]+)(?:[?#]|$)/i.exec(url)?.[1]?.toLowerCase()
  const type = ext ? imageTypes[ext] : undefined
  return [type ? { src: url, type } : { src: url }]
}

/** What the OS shows for a track. Tracks do not carry their release title yet, so the album is the site name. */
export function trackMetadata(track: Pick<Track, 'title' | 'artist' | 'artworkUrl'>, album: string): MediaMetadataInit {
  return { title: track.title, artist: track.artist.name, album, artwork: artworkOf(track.artworkUrl) }
}

/** A position state with every field given. */
export type PositionState = Required<MediaPositionState>

/**
 * A position state the API accepts, or null while the duration is unknown. The browser throws on
 * a duration that is not finite and positive, or a position outside [0, duration].
 */
export function positionState(durationMs: number, positionMs: number, playbackRate = 1): PositionState | null {
  if (!Number.isFinite(durationMs) || durationMs <= 0) return null
  const duration = durationMs / 1000
  const position = Number.isFinite(positionMs) ? Math.min(Math.max(positionMs / 1000, 0), duration) : 0
  const rate = Number.isFinite(playbackRate) && playbackRate > 0 ? playbackRate : 1
  return { duration, playbackRate: rate, position }
}

/** The OS play/pause state. Loading counts as playing, as on the play button; a loaded track that stopped is paused. */
export function playbackStateOf(s: Pick<PlayerState, 'current' | 'status'>): MediaSessionPlaybackState {
  if (!s.current) return 'none'
  return s.status === 'playing' || s.status === 'loading' ? 'playing' : 'paused'
}

export type MediaSessionPlayer = Pick<PlayerController, 'subscribe' | 'getState' | 'hasNext' | 'toggle' | 'pause' | 'previous' | 'next' | 'seek' | 'seekBy'>

export type MediaSessionOptions = {
  /** Shown as the album. */
  album: string
  /** Defaults to `navigator.mediaSession`; tests pass a fake. */
  session?: MediaSession
  /** Defaults to the global `MediaMetadata`. */
  Metadata?: typeof MediaMetadata
  /** Seconds, for telling seeks from playback; defaults to `performance.now()`. */
  now?: () => number
}

const allActions: MediaSessionAction[] = ['play', 'pause', 'stop', 'previoustrack', 'nexttrack', 'seekto', 'seekbackward', 'seekforward']

/**
 * Keeps the media session in step with the player: metadata, play state, position and the
 * actions. Returns a function that disconnects and clears it all.
 */
export function connectMediaSession(player: MediaSessionPlayer, opts: MediaSessionOptions): () => void {
  const ms = opts.session ?? (typeof navigator !== 'undefined' ? navigator.mediaSession : undefined)
  const Metadata = opts.Metadata ?? (typeof MediaMetadata !== 'undefined' ? MediaMetadata : undefined)
  if (!ms || !Metadata) return () => undefined
  const now = opts.now ?? (() => performance.now() / 1000)

  const setHandler = (action: MediaSessionAction, fn: MediaSessionActionHandler | null) => {
    try {
      ms.setActionHandler(action, fn)
    } catch {
      // This browser does not know the action.
    }
  }
  const setPosition = (state?: MediaPositionState) => {
    try {
      ms.setPositionState(state)
    } catch {
      // Not supported, or a value the browser refused: the OS just shows no progress.
    }
  }

  let active = false
  let metaKey = ''
  let playback: MediaSessionPlaybackState | null = null
  let hasNext: boolean | null = null
  let status: PlayerState['status'] | null = null
  // The last position report, and when it was made, to tell a seek from playback.
  let last: { key: string; state: PositionState | null; at: number } | null = null

  const clear = () => {
    active = false
    metaKey = ''
    playback = hasNext = status = last = null
    ms.metadata = null
    for (const a of allActions) setHandler(a, null)
    setPosition()
    ms.playbackState = 'none'
  }

  const update = () => {
    const s = player.getState()
    const track = s.current
    if (!track) {
      if (active) clear()
      return
    }
    if (!active) {
      active = true
      setHandler('play', () => {
        const st = player.getState().status
        if (st !== 'playing' && st !== 'loading') player.toggle()
      })
      setHandler('pause', () => player.pause())
      // Stop pauses and keeps the queue, so play carries on from there.
      setHandler('stop', () => player.pause())
      // Always available: it restarts the track when there is nothing before it.
      setHandler('previoustrack', () => player.previous())
      setHandler('seekto', (d) => {
        if (d.seekTime == null || !Number.isFinite(d.seekTime)) return
        player.seek(d.seekTime * 1000, { fast: !!d.fastSeek })
      })
      setHandler('seekbackward', (d) => player.seekBy(-(d.seekOffset ?? SEEK_STEP_S) * 1000))
      setHandler('seekforward', (d) => player.seekBy((d.seekOffset ?? SEEK_STEP_S) * 1000))
    }

    const key = `${track.id}\n${track.title}\n${track.artist.name}\n${track.artworkUrl ?? ''}`
    const trackChanged = key !== metaKey
    if (trackChanged) {
      metaKey = key
      const init = trackMetadata(track, opts.album)
      try {
        ms.metadata = new Metadata(init)
      } catch {
        // An artwork URL the browser cannot parse: show the rest.
        ms.metadata = new Metadata({ ...init, artwork: [] })
      }
    }

    const ps = playbackStateOf(s)
    if (ps !== playback) ms.playbackState = playback = ps

    // No next track: a null handler greys the OS button out.
    const next = player.hasNext()
    if (next !== hasNext) {
      hasNext = next
      setHandler('nexttrack', next ? () => player.next() : null)
    }

    // Position: on a new track, a known duration, play and pause, and seeks. Between those the
    // OS moves the position on by itself. Until a stream is chosen the duration is not known: a
    // preview is shorter than the track.
    const pos = s.mode ? positionState(s.durationMs, s.positionMs) : null
    const posKey = `${key}\n${s.mode ?? ''}\n${pos?.duration ?? ''}`
    const statusChanged = s.status !== status
    status = s.status
    const t = now()
    let report = !last || last.key !== posKey || statusChanged
    if (!report && pos && last?.state) {
      const moved = s.status === 'playing' ? (t - last.at) * last.state.playbackRate : 0
      const expected = Math.min(last.state.position + moved, last.state.duration)
      report = Math.abs(pos.position - expected) > JUMP_S
    }
    if (report) {
      // A cleared state stays cleared until there is something to show.
      if (pos || last?.state || trackChanged) setPosition(pos ?? undefined)
      last = { key: posKey, state: pos, at: t }
    }
  }

  update()
  const unsubscribe = player.subscribe(update)
  return () => {
    unsubscribe()
    if (active) clear()
  }
}
