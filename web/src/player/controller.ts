import { isApiError, type Api } from '../api/client'
import type { StationReason, StationSeed, StationSeedKind, Track, User } from '../api/types'
import { advance, insertInto, makeOrder, previousIn, removeFrom, type Random, type Repeat } from './order'
import { attachHls, PlaybackUnsupportedError, type HlsFatalReason, type HlsHandle } from './hls'
import { PlaySession } from './session'

export type PlayerNotice =
  | { kind: 'join'; message: string }
  | { kind: 'login'; message: string }
  | { kind: 'unsupported'; message: string }
  | { kind: 'error'; message: string }

/** A station: a queue that refills from the server as it nears its end. */
export type StationInfo = {
  seed: StationSeed
  kind: StationSeedKind
  /** The seed's name; the station is called "<title> radio". */
  title: string
  /** Every track id the station has queued, oldest first; the last ones go back as `exclude`. */
  ids: string[]
  /** Why each station track was chosen, by track id. Tracks added by hand have none. */
  reasons: Record<string, StationReason>
  /** A batch is being fetched. */
  loading: boolean
  /** The server had nothing more to add: the station ends when its queue does. */
  exhausted: boolean
}

export type PlayerState = {
  /** The tracks in the order they were given. */
  queue: Track[]
  /** The play order: queue indices, shuffled when `shuffle` is on. */
  order: number[]
  /** The queue index of the current track. */
  index: number
  current: Track | null
  status: 'idle' | 'loading' | 'playing' | 'paused' | 'error'
  /** `full` is a member stream; `preview` is the public 30-second clip. */
  mode: 'full' | 'preview' | null
  positionMs: number
  durationMs: number
  volume: number
  muted: boolean
  notice: PlayerNotice | null
  /** The listener's shuffle setting; a station plays in its own order whatever it is (see `activeShuffle`). */
  shuffle: boolean
  /** The listener's repeat setting; repeat all does not apply to a station (see `activeRepeat`). */
  repeat: Repeat
  station: StationInfo | null
}

/** Whether the play order is shuffled now: never during a station, which is varied already. */
export const activeShuffle = (s: Pick<PlayerState, 'shuffle' | 'station'>): boolean => s.shuffle && !s.station
/** The repeat mode in force: a station never ends, so repeat all counts as off. */
export const activeRepeat = (s: Pick<PlayerState, 'repeat' | 'station'>): Repeat => (s.station && s.repeat === 'all' ? 'off' : s.repeat)

/** Fetch the next batch when this many station tracks or fewer are left after the current one. */
export const STATION_REFILL_AT = 3
/** The server reads only the last 500 ids of `exclude`. */
const STATION_EXCLUDE = 500

const initial: PlayerState = {
  queue: [],
  order: [],
  index: -1,
  current: null,
  status: 'idle',
  mode: null,
  positionMs: 0,
  durationMs: 0,
  volume: 1,
  muted: false,
  notice: null,
  shuffle: false,
  repeat: 'off',
  station: null,
}

const PREVIEW_JOIN = 'This is a 30-second preview. Join to hear the whole track and send your subscription to the artists you play.'
const PREVIEW_LOGIN = 'This is a 30-second preview. Log in or join to hear the whole track.'
const VOLUME_KEY = 'radio.volume'
const SHUFFLE_KEY = 'radio.shuffle'
const REPEAT_KEY = 'radio.repeat'

const remember = (key: string, value: string): void => {
  try {
    globalThis.localStorage?.setItem(key, value)
  } catch {
    // Private mode: the setting is simply not remembered.
  }
}

export type PlayerDeps = {
  api: Pick<Api, 'play' | 'heartbeat' | 'endSession' | 'stationNext'>
  getUser: () => User | null
  /** Whether the listener holds an artist's access grant or redeemed code, as last loaded. */
  hasGrant?: (artistId: string) => boolean
  createAudio?: () => HTMLAudioElement
  attach?: typeof attachHls
  /** For shuffling; tests pass a repeatable one. */
  random?: Random
}

/**
 * The player: one audio element, a queue, and at most one server play session. It lives
 * outside React so that navigation never interrupts the music.
 */
export class PlayerController {
  private state: PlayerState = initial
  private listeners = new Set<() => void>()
  private audio: HTMLAudioElement | null = null
  private hls: HlsHandle | null = null
  private session: PlaySession | null = null
  /** Bumped on every track change; async steps check it to drop stale results. */
  private generation = 0
  private regrants = 0
  /** A seek made while the stream is still being set up, applied when it starts. */
  private pendingSeekMs: number | null = null
  /** Bumped whenever a station starts or ends; station requests check it to drop stale results. */
  private stationGen = 0
  private refilling: Promise<void> | null = null

  constructor(private readonly deps: PlayerDeps) {
    const store = globalThis.localStorage
    const saved = Number(store?.getItem(VOLUME_KEY))
    if (Number.isFinite(saved) && saved > 0 && saved <= 1) this.state = { ...this.state, volume: saved }
    if (store?.getItem(SHUFFLE_KEY) === '1') this.state = { ...this.state, shuffle: true }
    const repeat = store?.getItem(REPEAT_KEY)
    if (repeat === 'all' || repeat === 'one') this.state = { ...this.state, repeat }
  }

  private random = (): number => (this.deps.random ?? Math.random)()

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn)
    return () => this.listeners.delete(fn)
  }

  getState = (): PlayerState => this.state

  private set(patch: Partial<PlayerState>): void {
    this.state = { ...this.state, ...patch }
    for (const fn of this.listeners) fn()
  }

  private el(): HTMLAudioElement {
    if (this.audio) return this.audio
    const a = (this.deps.createAudio ?? (() => new Audio()))()
    a.preload = 'auto'
    a.volume = this.state.volume
    a.addEventListener('playing', () => {
      this.session?.setPlaying(true)
      this.set({ status: 'playing' })
    })
    a.addEventListener('pause', () => {
      this.session?.setPlaying(false)
      if (this.state.status === 'playing') this.set({ status: 'paused' })
    })
    // Buffering: the element is not paused, but no sound is coming out, so the clock stops.
    a.addEventListener('waiting', () => this.session?.setPlaying(false))
    a.addEventListener('stalled', () => this.session?.setPlaying(false))
    a.addEventListener('timeupdate', () => this.set({ positionMs: Math.round(a.currentTime * 1000) }))
    a.addEventListener('durationchange', () => {
      if (Number.isFinite(a.duration)) this.set({ durationMs: Math.round(a.duration * 1000) })
    })
    a.addEventListener('ended', () => {
      this.session?.setPlaying(false)
      void this.onEnded()
    })
    a.addEventListener('error', () => {
      // hls.js reports its own errors; this covers the plain preview file.
      if (this.state.mode === 'preview' && this.state.status !== 'idle') {
        this.set({ status: 'error', notice: { kind: 'error', message: 'The preview could not be loaded.' } })
      }
    })
    this.audio = a
    return a
  }

  /** Replaces the queue (ending any station) and starts playing `tracks[index]`; with shuffle on, the rest follow in random order. */
  playQueue(tracks: Track[], index = 0): Promise<void> {
    this.endStation()
    this.set({ station: null, queue: tracks, order: makeOrder(tracks.length, this.state.shuffle, index, this.random) })
    return this.playAt(index)
  }

  private endStation(): void {
    this.stationGen++
    this.refilling = null
  }

  /**
   * Starts a station: fetches its first batch, replaces the queue with it and plays it from the
   * top. A track station starts with that track; when it is the one already playing, it carries
   * on without starting over. Rejects (leaving the player as it was) when the batch cannot be
   * fetched or is empty; resolves without effect if something else was played meanwhile.
   */
  async startStation(seed: StationSeed, opts: { track?: Track } = {}): Promise<void> {
    this.endStation()
    const gen = this.stationGen
    const batch = await this.deps.api.stationNext(seed, [])
    if (gen !== this.stationGen) return
    let items = batch.items
    // The server leaves out what the listener played lately, which can include the seed track itself.
    const seedTrack = opts.track
    if (seedTrack && seed === `track:${seedTrack.id}` && items[0]?.track.id !== seedTrack.id) {
      items = [{ track: seedTrack, reason: { kind: 'seed' } }, ...items.filter((i) => i.track.id !== seedTrack.id)]
    }
    if (!items.length) throw new Error('There is nothing to play on this station yet.')
    const tracks = items.map((i) => i.track)
    const station: StationInfo = {
      seed,
      kind: batch.seed.kind,
      title: batch.seed.title,
      ids: tracks.map((t) => t.id),
      reasons: Object.fromEntries(items.map((i) => [i.track.id, i.reason])),
      loading: false,
      exhausted: false,
    }
    const { current, status } = this.state
    const order = makeOrder(tracks.length, false, 0, this.random)
    if (current?.id === tracks[0]!.id && (status === 'playing' || status === 'paused' || status === 'loading')) {
      this.set({ station, queue: tracks, order, index: 0 })
      this.maybeRefill()
      return
    }
    this.set({ station, queue: tracks, order })
    return this.playAt(0)
  }

  /** Whether the track came from the station that is playing. */
  isStationTrack(trackId: string): boolean {
    return !!this.state.station?.reasons[trackId]
  }

  /** Fetches the next batch when few station tracks are left after the current one. */
  private maybeRefill(): void {
    const { station, order, index, queue } = this.state
    if (!station || station.exhausted) return
    const at = order.indexOf(index)
    const ahead = order.slice(at + 1).filter((i) => station.reasons[queue[i]?.id ?? '']).length
    if (ahead <= STATION_REFILL_AT) void this.refill()
  }

  /** Appends the station's next batch to the queue; one request at a time. A failure is tried again at the next track. */
  private refill(): Promise<void> {
    const station = this.state.station
    if (!station || station.exhausted) return Promise.resolve()
    if (this.refilling) return this.refilling
    const gen = this.stationGen
    this.set({ station: { ...station, loading: true } })
    const request: Promise<void> = this.deps.api
      .stationNext(station.seed, station.ids.slice(-STATION_EXCLUDE))
      .then(
        (batch) => {
          const st = this.state.station
          if (gen !== this.stationGen || !st) return
          const queued = new Set(this.state.queue.map((t) => t.id))
          const fresh = batch.items.filter((i) => !queued.has(i.track.id))
          const { queue, order } = this.state
          this.set({
            queue: [...queue, ...fresh.map((i) => i.track)],
            order: [...order, ...fresh.map((_, i) => queue.length + i)],
            station: {
              ...st,
              ids: [...st.ids, ...fresh.map((i) => i.track.id)],
              reasons: { ...st.reasons, ...Object.fromEntries(fresh.map((i) => [i.track.id, i.reason])) },
              loading: false,
              exhausted: fresh.length === 0,
            },
          })
        },
        () => {
          const st = this.state.station
          if (gen === this.stationGen && st) this.set({ station: { ...st, loading: false } })
        },
      )
      .finally(() => {
        if (this.refilling === request) this.refilling = null
      })
    this.refilling = request
    return request
  }

  /**
   * Adds tracks to the end of the queue; with shuffle on, they are mixed into what has not played yet.
   * During a station they go after the station tracks queued so far, and the station keeps going.
   */
  enqueue(tracks: Track[]): void {
    const { queue: old, order: oldOrder, index } = this.state
    const shuffle = activeShuffle(this.state)
    const queue = [...old, ...tracks]
    const added = tracks.map((_, i) => old.length + i)
    const order = index < 0 ? makeOrder(queue.length, shuffle, -1, this.random) : insertInto(oldOrder, index, added, shuffle, this.random)
    this.set({ queue, order })
    if (index < 0 && queue.length) void this.playAt(order[0]!)
  }

  removeFromQueue(index: number): void {
    const { queue, order, index: cur } = this.state
    if (index === cur || index < 0 || index >= queue.length) return
    this.set({ queue: queue.filter((_, i) => i !== index), order: removeFrom(order, index), index: index < cur ? cur - 1 : cur })
    this.maybeRefill()
  }

  /** Turns shuffle on (the current track keeps playing, the rest are shuffled after it) or off (back to the queue's order). */
  toggleShuffle(): void {
    // A station keeps its own order.
    if (this.state.station) return
    const shuffle = !this.state.shuffle
    this.set({ shuffle, order: makeOrder(this.state.queue.length, shuffle, this.state.index, this.random) })
    remember(SHUFFLE_KEY, shuffle ? '1' : '0')
  }

  /** Cycles repeat: off, all, one; during a station, where repeat all does not apply, off and one. */
  cycleRepeat(): void {
    const now = activeRepeat(this.state)
    const repeat: Repeat = this.state.station ? (now === 'one' ? 'off' : 'one') : now === 'off' ? 'all' : now === 'all' ? 'one' : 'off'
    this.set({ repeat })
    remember(REPEAT_KEY, repeat)
  }

  /** Whether Next has somewhere to go. */
  hasNext(): boolean {
    const { order, index, station } = this.state
    if (activeRepeat(this.state) === 'all') return order.length > 0
    const at = order.indexOf(index)
    // A station that can still refill always has somewhere to go.
    return (at >= 0 && at + 1 < order.length) || (!!station && !station.exhausted)
  }

  /**
   * Moves the play order on to the track after the current one (starting a new round, and
   * reshuffling it, under repeat all) and returns its queue index, or null if nothing follows.
   */
  private following(): number | null {
    const { order, index } = this.state
    const step = advance(order, index, activeShuffle(this.state), activeRepeat(this.state), this.random)
    if (!step) return null
    this.set({ order: step.order })
    return step.index
  }

  /**
   * Like `following`, but at the end of a station's queue it waits for the next batch first.
   * Returns null when nothing follows, or when the listener moved on while it waited.
   */
  private async followingOrRefill(): Promise<number | null> {
    const next = this.following()
    if (next !== null || !this.state.station || this.state.station.exhausted) return next
    const gen = this.generation
    await this.refill()
    return gen === this.generation ? this.following() : null
  }

  async playAt(index: number, startAtMs = 0): Promise<void> {
    const track = this.state.queue[index]
    if (!track) return
    const gen = ++this.generation
    this.pendingSeekMs = null
    if (startAtMs === 0) this.regrants = 0
    this.teardown()
    const audio = this.el()
    this.set({
      index,
      current: track,
      status: 'loading',
      mode: null,
      positionMs: startAtMs,
      durationMs: track.durationMs,
      notice: null,
    })
    this.maybeRefill()

    const user = this.deps.getUser()
    // Artists hear their own music in full without a membership; those plays earn them nothing.
    const ownMusic = !!user?.artistId && track.artist.id === user.artistId
    // A Twitch subscriber may play an artist's music in full; the server decides, and a 402 falls back to the preview.
    const twitch = !!user?.twitch?.canCheckSubscriptions
    // Likewise a patron who pledges enough on Patreon.
    const patreon = !!user?.patreon?.canCheckMemberships
    // Or a listener the artist gave access to, by address or with a code.
    const granted = !!user && !!this.deps.hasGrant?.(track.artist.id)
    if (user?.membership?.active || ownMusic || twitch || patreon || granted) {
      try {
        const grant = await this.deps.api.play(track.id, { device: 'web' })
        if (gen !== this.generation) {
          // The listener moved on while the grant was in flight: close the unused session.
          void this.deps.api.endSession(grant.sessionId).catch(() => undefined)
          return
        }
        const session = new PlaySession(this.deps.api, grant, {
          position: () => ({ positionMs: Math.round(audio.currentTime * 1000), segment: this.hls?.segment() ?? -1 }),
          onRejected: (e) => this.onSessionRejected(gen, e),
        })
        this.session = session
        const handle = await (this.deps.attach ?? attachHls)(
          audio,
          grant.playlistUrl,
          () => session.token,
          { onFatal: (reason, detail) => this.onHlsFatal(gen, reason, detail) },
          (this.pendingSeekMs ?? startAtMs) / 1000,
        )
        if (gen !== this.generation) {
          handle.destroy()
          return
        }
        this.hls = handle
        this.pendingSeekMs = null
        this.set({ mode: 'full' })
        await this.start(audio, gen)
        return
      } catch (e) {
        if (gen !== this.generation) return
        this.teardown()
        if (e instanceof PlaybackUnsupportedError) {
          this.set({ status: 'error', notice: { kind: 'unsupported', message: e.message } })
          return
        }
        if (isApiError(e, 'membership_required')) return this.playPreview(track, gen, { kind: 'join', message: PREVIEW_JOIN })
        if (isApiError(e, 'unauthenticated')) return this.playPreview(track, gen, { kind: 'login', message: PREVIEW_LOGIN })
        if (isApiError(e, 'rate_limited')) {
          this.set({ status: 'error', notice: { kind: 'error', message: 'Your account is already playing on another device. Stop it there, wait a moment, then press play here.' } })
          return
        }
        const message = e instanceof Error ? e.message : 'Playback failed.'
        this.set({ status: 'error', notice: { kind: 'error', message } })
        return
      }
    }
    return this.playPreview(track, gen, user ? { kind: 'join', message: PREVIEW_JOIN } : { kind: 'login', message: PREVIEW_LOGIN })
  }

  private async playPreview(track: Track, gen: number, notice: PlayerNotice): Promise<void> {
    if (!track.previewUrl) {
      this.set({ status: 'error', mode: 'preview', notice: { ...notice, message: `No preview is available for this track. ${notice.kind === 'login' ? 'Log in or join' : 'Join'} to hear it.` } })
      return
    }
    const audio = this.el()
    audio.src = track.previewUrl
    if (this.pendingSeekMs != null) audio.currentTime = this.pendingSeekMs / 1000
    this.pendingSeekMs = null
    this.set({ mode: 'preview', notice, durationMs: 0 })
    await this.start(audio, gen)
  }

  private async start(audio: HTMLAudioElement, gen: number): Promise<void> {
    try {
      await audio.play()
    } catch (e) {
      if (gen !== this.generation) return
      // Autoplay was blocked or the load was interrupted: leave it ready for a press of play.
      if (e instanceof DOMException && e.name === 'NotAllowedError') this.set({ status: 'paused' })
      else if (!(e instanceof DOMException && e.name === 'AbortError')) this.set({ status: 'paused' })
    }
  }

  private onSessionRejected(gen: number, e: unknown): void {
    if (gen !== this.generation) return
    const track = this.state.current
    this.teardown()
    if (isApiError(e, 'membership_required')) {
      this.set({ status: 'error', notice: { kind: 'join', message: 'Your membership is not active, so playback stopped. Join again to keep listening.' } })
    } else if (isApiError(e, 'unauthenticated')) {
      this.set({ status: 'error', notice: { kind: 'login', message: 'You have been signed out, so playback stopped. Log in to keep listening.' } })
    } else if (isApiError(e, 'not_found')) {
      // The track stopped being playable (withdrawn or taken down): say so and move on.
      const title = track?.title ?? 'That track'
      const next = this.following()
      if (next !== null && next !== this.state.index) {
        // playAt clears the notice before its first await, so set this one straight after.
        void this.playAt(next)
        this.set({ notice: { kind: 'error', message: `“${title}” is no longer available, so it was skipped.` } })
      } else {
        this.set({ status: 'error', notice: { kind: 'error', message: `“${title}” is no longer available.` } })
      }
    } else if (track && this.regrants < 1) {
      // The session has ended on the server (409, for example after a long pause or a
      // failover): start a new one and carry on from the same place.
      this.regrants++
      void this.playAt(this.state.index, this.state.positionMs)
    } else {
      this.set({ status: 'error', notice: { kind: 'error', message: 'Playback stopped. Press play to try again.' } })
    }
  }

  private onHlsFatal(gen: number, reason: HlsFatalReason, detail: string): void {
    if (gen !== this.generation) return
    if (reason === 'auth' && this.regrants < 1) {
      // The edge answered 401 (most likely the token expired while paused): start a new play
      // session, once, and resume from the same place.
      this.regrants++
      void this.playAt(this.state.index, this.state.positionMs)
      return
    }
    this.teardown()
    const message =
      reason === 'network'
        ? 'The connection dropped and the track could not continue. Press play to try again.'
        : reason === 'busy'
          ? 'Playback was slowed down because too much was requested at once. Wait a moment, then press play.'
        : `This track could not be played (${detail}).`
    this.set({ status: 'error', notice: { kind: 'error', message } })
  }

  private async onEnded(): Promise<void> {
    // Repeat one: play it again, as a new play session, like any replay.
    if (activeRepeat(this.state) === 'one') return this.playAt(this.state.index)
    const gen = this.generation
    const next = await this.followingOrRefill()
    if (gen !== this.generation) return
    if (next !== null) return this.playAt(next)
    this.teardown()
    this.set({ status: 'idle', positionMs: 0 })
  }

  /** Stops loading, ends the server session and releases the stream. Keeps the queue. */
  private teardown(opts: { keepalive?: boolean } = {}): void {
    const session = this.session
    this.session = null
    if (session) void session.end(opts)
    this.hls?.destroy()
    this.hls = null
    if (this.audio) {
      this.audio.pause()
      this.audio.removeAttribute('src')
      this.audio.load()
    }
  }

  toggle(): void {
    const { status, index, queue } = this.state
    if (status === 'playing' || status === 'loading') return this.pause()
    if (status === 'paused' && this.audio) {
      void this.start(this.audio, this.generation)
      return
    }
    // After an error or the end of the queue, play the current (or first) track again.
    if (queue.length) void this.playAt(index >= 0 ? index : 0)
  }

  pause(): void {
    this.audio?.pause()
    if (this.state.status === 'loading') this.set({ status: 'paused' })
  }

  /** The next track in play order (also under repeat one, which only replays a track that ends). */
  next(): void {
    const next = this.following()
    if (next !== null) {
      void this.playAt(next)
      return
    }
    // At the end of a station's queue (skipping fast): wait for the next batch.
    const gen = this.generation
    void this.followingOrRefill().then((after) => {
      if (after !== null && gen === this.generation) void this.playAt(after)
    })
  }

  /** Like most players: restarts the track unless it has only just begun or is first in play order. */
  previous(): void {
    const prev = previousIn(this.state.order, this.state.index)
    if (this.state.positionMs > 3000 || prev === null) this.seek(0)
    else void this.playAt(prev)
  }

  /** With `fast`, a quick approximate seek where the browser has one (the OS scrubbing a position bar). */
  seek(ms: number, opts: { fast?: boolean } = {}): void {
    if (!this.audio || this.state.status === 'idle') return
    const max = this.state.durationMs || Number.MAX_SAFE_INTEGER
    const to = Math.min(Math.max(0, ms), max)
    if (this.state.status === 'loading' && this.state.mode === null) {
      // Nothing is attached yet: start there once it is.
      this.pendingSeekMs = to
      this.set({ positionMs: to })
      return
    }
    if (opts.fast && typeof this.audio.fastSeek === 'function') this.audio.fastSeek(to / 1000)
    else this.audio.currentTime = to / 1000
    this.set({ positionMs: to })
  }

  seekBy(deltaMs: number): void {
    this.seek(this.state.positionMs + deltaMs)
  }

  setVolume(volume: number): void {
    const v = Math.min(1, Math.max(0, volume))
    if (this.audio) {
      this.audio.volume = v
      this.audio.muted = false
    }
    this.set({ volume: v, muted: false })
    try {
      globalThis.localStorage?.setItem(VOLUME_KEY, String(v))
    } catch {
      // Private mode: the volume is simply not remembered.
    }
  }

  toggleMute(): void {
    const muted = !this.state.muted
    if (this.audio) this.audio.muted = muted
    this.set({ muted })
  }

  /** Stops playback and clears the queue (used on sign-out and account deletion). */
  stop(): void {
    this.generation++
    this.endStation()
    this.teardown()
    this.set({ ...initial, volume: this.state.volume, muted: this.state.muted, shuffle: this.state.shuffle, repeat: this.state.repeat })
  }

  dismissNotice(): void {
    this.set({ notice: null })
  }

  /**
   * Page is going away: end the session with a request that outlives the page. `fetch` with
   * `keepalive` is used instead of `sendBeacon` because a beacon cannot carry the
   * `X-Requested-With` header the API requires on writes.
   */
  handlePageHide(): void {
    const session = this.session
    this.session = null
    if (session) void session.end({ keepalive: true })
  }
}
