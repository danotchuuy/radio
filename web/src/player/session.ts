import { isApiError, type Api } from '../api/client'
import type { PlayGrant } from '../api/types'

export type SessionApi = Pick<Api, 'heartbeat' | 'endSession'>

export type SessionOptions = {
  /** Where playback is now. Sent for information; the server counts time from heartbeat arrivals. */
  position: () => { positionMs: number; segment: number }
  /** The server no longer accepts this session (signed out, membership lapsed, session gone). */
  onRejected?: (error: unknown) => void
  now?: () => number
}

/**
 * One server play session: holds the current media token and posts heartbeats.
 *
 * Heartbeats are sent every `heartbeatSeconds` of *playing* time. Pausing stops the clock and
 * keeps the time already played, so a listener who pauses and resumes is not short-changed and
 * a paused tab reports nothing.
 */
export class PlaySession {
  readonly sessionId: string
  private currentToken: string
  private expiresAt: string
  private readonly intervalMs: number
  private playing = false
  private ended = false
  private playedMs = 0
  private resumedAt = 0
  private timer: ReturnType<typeof setTimeout> | null = null
  private readonly now: () => number

  constructor(
    private readonly api: SessionApi,
    grant: PlayGrant,
    private readonly opts: SessionOptions,
  ) {
    this.sessionId = grant.sessionId
    this.currentToken = grant.token
    this.expiresAt = grant.expiresAt
    this.intervalMs = Math.max(1, grant.heartbeatSeconds) * 1000
    this.now = opts.now ?? (() => Date.now())
  }

  /** The token to put in the Authorization header. Read it per request: it changes. */
  get token(): string {
    return this.currentToken
  }

  get tokenExpiresAt(): string {
    return this.expiresAt
  }

  get isEnded(): boolean {
    return this.ended
  }

  /** Call with true when audio starts producing sound and false when it stops for any reason. */
  setPlaying(playing: boolean): void {
    if (this.ended || playing === this.playing) return
    this.playing = playing
    if (playing) {
      this.resumedAt = this.now()
      this.schedule()
    } else {
      this.playedMs += this.now() - this.resumedAt
      this.clear()
    }
  }

  /** Ends the session on the server. `keepalive` lets the request finish during page unload. */
  async end(opts: { keepalive?: boolean } = {}): Promise<void> {
    if (this.ended) return
    this.ended = true
    this.playing = false
    this.clear()
    try {
      await this.api.endSession(this.sessionId, opts)
    } catch {
      // Best effort: the server also closes sessions that stop sending heartbeats.
    }
  }

  private clear(): void {
    if (this.timer !== null) clearTimeout(this.timer)
    this.timer = null
  }

  private schedule(): void {
    this.clear()
    const wait = Math.max(0, this.intervalMs - this.playedMs)
    this.timer = setTimeout(() => void this.beat(), wait)
  }

  private async beat(): Promise<void> {
    this.timer = null
    if (this.ended || !this.playing) return
    this.playedMs = 0
    this.resumedAt = this.now()
    this.schedule()
    try {
      const res = await this.api.heartbeat(this.sessionId, this.opts.position())
      if (this.ended) return
      if (res?.token) {
        this.currentToken = res.token
        if (res.expiresAt) this.expiresAt = res.expiresAt
      }
    } catch (e) {
      if (this.ended) return
      // 401 signed out, 402 membership lapsed, 403 not allowed, 404 the track stopped being
      // playable, 409 the session has already ended.
      const rejected = isApiError(e) && [401, 402, 403, 404, 409].includes(e.status)
      if (rejected) {
        this.ended = true
        this.playing = false
        this.clear()
        this.opts.onRejected?.(e)
      }
      // Anything else (network trouble, a 5xx during a failover) is ignored: the token is still
      // good at the edge, so the song keeps playing and the next heartbeat tries again.
    }
  }
}
