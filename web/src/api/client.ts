import type * as T from './types'

/** An error response from the API, or a network failure (status 0, code `network`). */
export class ApiError extends Error {
  readonly status: number
  readonly code: T.ErrorCode
  constructor(status: number, code: T.ErrorCode, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

export const isApiError = (e: unknown, code?: T.ErrorCode): e is ApiError =>
  e instanceof ApiError && (code === undefined || e.code === code)

/** The CSRF guard header every state-changing request must carry. */
export const WRITE_HEADER = { 'X-Requested-With': 'radio' } as const

type Query = Record<string, string | number | undefined | null>

export type RequestOptions = {
  body?: unknown
  query?: Query
  signal?: AbortSignal
  /** Lets the request outlive the page (used for ending a play session on unload). */
  keepalive?: boolean
}

export type Page = { cursor?: string; limit?: number }

const STATUS_CODES: Record<number, T.ErrorCode> = {
  401: 'unauthenticated',
  402: 'membership_required',
  403: 'forbidden',
  404: 'not_found',
  409: 'conflict',
  422: 'invalid',
  429: 'rate_limited',
}

export function buildUrl(path: string, query?: Query): string {
  if (!query) return path
  const params = new URLSearchParams()
  for (const [k, v] of Object.entries(query)) {
    if (v !== undefined && v !== null && v !== '') params.set(k, String(v))
  }
  const qs = params.toString()
  return qs ? `${path}?${qs}` : path
}

export type FetchLike = (input: string, init: RequestInit) => Promise<Response>

export type ApiOptions = {
  fetch?: FetchLike
  /**
   * Called when a "fresh" route answers 403 `confirmation_required`. It should get the session
   * freshly confirmed (email a link, wait for it to be opened) and resolve; the request is then
   * sent once more. Rejecting (the person cancelled) fails the request with the original error.
   */
  onConfirmationRequired?: () => Promise<void>
}

export function createApi(options: ApiOptions = {}) {
  const fetchImpl: FetchLike = options.fetch ?? ((input, init) => fetch(input, init))
  let confirmHandler = options.onConfirmationRequired

  async function request<R>(method: string, path: string, opts: RequestOptions = {}): Promise<R> {
    try {
      return await send<R>(method, path, opts)
    } catch (e) {
      if (!isApiError(e, 'confirmation_required') || !confirmHandler) throw e
      try {
        await confirmHandler()
      } catch {
        throw e
      }
      return send<R>(method, path, opts)
    }
  }

  async function send<R>(method: string, path: string, opts: RequestOptions): Promise<R> {
    const headers: Record<string, string> = { Accept: 'application/json' }
    const write = method !== 'GET' && method !== 'HEAD'
    if (write) Object.assign(headers, WRITE_HEADER)
    let body: string | undefined
    if (opts.body !== undefined) {
      headers['Content-Type'] = 'application/json'
      body = JSON.stringify(opts.body)
    }
    let res: Response
    try {
      res = await fetchImpl(buildUrl(path, opts.query), {
        method,
        headers,
        body,
        credentials: 'same-origin',
        signal: opts.signal,
        keepalive: opts.keepalive,
      })
    } catch (e) {
      if (e instanceof DOMException && e.name === 'AbortError') throw e
      throw new ApiError(0, 'network', 'Could not reach the server. Check your connection and try again.')
    }
    if (res.ok) {
      // 202 and 204 carry no body, and a heartbeat may answer 200 with nothing to say.
      const text = res.status === 204 ? '' : await res.text()
      return (text ? JSON.parse(text) : undefined) as R
    }
    let code: T.ErrorCode = STATUS_CODES[res.status] ?? 'error'
    let message = `Request failed (${res.status})`
    try {
      const data = (await res.json()) as Partial<T.ErrorBody>
      if (data.error?.code) code = data.error.code
      if (data.error?.message) message = data.error.message
    } catch {
      // Not JSON (for example a proxy error page): keep the defaults.
    }
    throw new ApiError(res.status, code, message)
  }

  const get = <R>(path: string, query?: Query, signal?: AbortSignal) => request<R>('GET', path, { query, signal })
  const post = <R>(path: string, body?: unknown) => request<R>('POST', path, { body })
  const patch = <R>(path: string, body: unknown) => request<R>('PATCH', path, { body })
  const put = <R>(path: string, body: unknown) => request<R>('PUT', path, { body })
  const del = <R = void>(path: string, body?: unknown) => request<R>('DELETE', path, { body })
  const list = <I>(path: string, query?: Query, signal?: AbortSignal) => get<T.List<I>>(path, query, signal)
  const id = encodeURIComponent

  return {
    request,
    /** Installs (or removes) the fresh-confirmation handler; the UI does this once it is mounted. */
    setConfirmationHandler(handler: (() => Promise<void>) | undefined) {
      confirmHandler = handler
    },

    // Site, sign-in and accounts
    site: (signal?: AbortSignal) => get<T.Site>('/api/site', undefined, signal),
    me: (signal?: AbortSignal) => get<T.Me>('/api/me', undefined, signal),
    emailStart: (body: { email: string; next?: string }) => post<void>('/api/auth/email/start', body),
    emailFinish: (token: string) => post<T.LinkResult>('/api/auth/email/finish', { token }),
    confirmStart: (body: { next?: string } = {}) => post<void>('/api/auth/confirm/start', body),
    pendingSignup: (signal?: AbortSignal) => get<T.PendingSignup>('/api/auth/signup', undefined, signal),
    /** The provider's address creates the account (a `LinkResult`); another one is emailed a link (`{sentTo}`). */
    finishSignup: (email: string) => post<T.LinkResult | T.AppRedirect | { sentTo: string; code?: boolean }>('/api/auth/signup', { email }),
    /** Finishes a sign-up from the app at another address, with the code emailed to it. */
    finishSignupCode: (email: string, code: string) => post<T.AppRedirect>('/api/auth/signup/code', { email, code }),
    logout: () => post<void>('/api/auth/logout'),
    updateMe: (body: { displayName?: string }) => patch<T.Me>('/api/me', body),
    deleteMe: () => del('/api/me'),
    /** Sends two links (202, no body); a development instance changes the address at once (`{me}`). */
    changeEmail: (newEmail: string) => post<{ me: T.Me } | undefined>('/api/me/email', { newEmail }),
    identities: (signal?: AbortSignal) => get<{ items: T.Identity[] }>('/api/me/identities', undefined, signal),
    unlinkIdentity: (provider: T.LinkedProvider) => del(`/api/me/identities/${id(provider)}`),
    sessions: (signal?: AbortSignal) => get<{ items: T.Session[] }>('/api/me/sessions', undefined, signal),
    endLoginSession: (sessionId: string) => del(`/api/me/sessions/${id(sessionId)}`),
    createArtist: (body: { name: string; slug: string; acceptTerms: true }) => post<T.ArtistProfile>('/api/artist', body),
    artistProfile: (signal?: AbortSignal) => get<T.ArtistProfile>('/api/artist', undefined, signal),
    /**
     * `twitchTier` null turns subscriber access off; 409 when no Twitch account is linked.
     * `patreonMinCents` null turns patron access off; 409 when Patreon is not linked or has no creator page.
     */
    updateArtist: (body: { name?: string; bio?: string; links?: T.ProfileLinkInput[]; twitchTier?: T.TwitchTier | null; patreonMinCents?: number | null }) =>
      patch<T.ArtistProfile>('/api/artist', body),
    twitchSubscriptions: (signal?: AbortSignal) => get<T.TwitchSubscriptions>('/api/me/twitch/subscriptions', undefined, signal),
    /** Asks Twitch again (at most once a minute); 409 without the Twitch permission. */
    refreshTwitchSubscriptions: () => post<T.TwitchSubscriptions>('/api/me/twitch/subscriptions/refresh'),
    patreonMemberships: (signal?: AbortSignal) => get<T.PatreonMemberships>('/api/me/patreon/memberships', undefined, signal),
    /** Asks Patreon again (at most once a minute); 409 without the Patreon permission. */
    refreshPatreonMemberships: () => post<T.PatreonMemberships>('/api/me/patreon/memberships/refresh'),
    /** The tiers on the artist's Patreon page; 409 when Patreon is not linked or has no creator page, 502 when Patreon cannot be reached. */
    patreonTiers: (signal?: AbortSignal) => get<{ items: T.PatreonTier[] }>('/api/artist/patreon/tiers', undefined, signal),
    /** The artist's own Twitch channel, asked of Twitch each time; 409 when Twitch is not linked with permission to ask, 502 when Twitch cannot be reached. */
    twitchChannel: (signal?: AbortSignal) => get<T.TwitchChannel>('/api/artist/twitch/channel', undefined, signal),
    // Access grants and codes
    accessCodes: (signal?: AbortSignal) => get<{ items: T.AccessCode[] }>('/api/artist/access/codes', undefined, signal),
    /** 409 with 20 open codes. */
    createAccessCode: (body: { label?: string; maxUses: number; accessDays: number; expiresAt: string }) =>
      post<T.AccessCode>('/api/artist/access/codes', body),
    /** Also ends the access the code gave. */
    revokeAccessCode: (codeId: string) => del<T.AccessCode>(`/api/artist/access/codes/${id(codeId)}`),
    /** Live grants, or with `ended` all of them, newest first. */
    accessGrants: (ended: boolean, signal?: AbortSignal) =>
      get<{ items: T.AccessGrant[] }>('/api/artist/access/grants', { ended: ended ? 1 : undefined }, signal),
    /** 409 past 1,000 live addresses. */
    grantAccess: (body: { emails: string[]; note?: string; expiresAt: string }) =>
      post<{ added: number; updated: number }>('/api/artist/access/grants', body),
    revokeAccessGrant: (grantId: string) => del(`/api/artist/access/grants/${id(grantId)}`),
    /** 404 for a code that does not work, 429 after 10 wrong codes in an hour, 409 for the artist's own code. */
    redeemCode: (code: string) => post<T.MyAccess>('/api/me/access/redeem', { code }),
    myAccess: (signal?: AbortSignal) => get<{ items: T.MyAccess[] }>('/api/me/access', undefined, signal),
    audit: (page?: Page, signal?: AbortSignal) => list<T.AuditEntry>('/api/admin/audit', page, signal),

    // Catalog
    artists: (q: Page & { q?: string }, signal?: AbortSignal) => list<T.ArtistCard>('/api/artists', q, signal),
    artistPage: (slug: string, signal?: AbortSignal) => get<T.ArtistPage>(`/api/artists/${id(slug)}`, undefined, signal),
    release: (releaseId: string, signal?: AbortSignal) =>
      get<T.Release>(`/api/releases/${id(releaseId)}`, undefined, signal),
    track: (trackId: string, signal?: AbortSignal) => get<T.Track>(`/api/tracks/${id(trackId)}`, undefined, signal),
    /** Newest first; only one genre's when `genre` is given (422 for an unknown id). */
    recent: (q?: Page & { genre?: string }, signal?: AbortSignal) => list<T.Release>('/api/browse/recent', q, signal),
    /** A query under 2 characters finds nothing. */
    search: (q: string, signal?: AbortSignal) => get<T.SearchResults>('/api/search', { q }, signal),
    /** The fixed genre list, in display order, with how many public releases each has. */
    genres: (signal?: AbortSignal) => get<{ items: T.GenreCount[] }>('/api/genres', undefined, signal),
    myReleases: (page?: Page, signal?: AbortSignal) => list<T.Release>('/api/artist/releases', page, signal),
    createRelease: (body: { title: string; kind: T.ReleaseKind; releaseDate?: string; twitchTier?: T.Release['twitchTier']; patreonMinCents?: number | null; genres?: string[]; publishAt?: string }) =>
      post<T.Release>('/api/artist/releases', body),
    /** `twitchTier: null` and `patreonMinCents: null` go back to the artist's default. `genres` replaces the list; `[]` clears it. `upc: null` clears it. */
    updateRelease: (releaseId: string, body: { title?: string; kind?: T.ReleaseKind; releaseDate?: string; twitchTier?: T.Release['twitchTier']; patreonMinCents?: number | null; genres?: string[]; publishAt?: string | null; upc?: string | null }) =>
      patch<T.Release>(`/api/artist/releases/${id(releaseId)}`, body),
    deleteRelease: (releaseId: string) => del(`/api/artist/releases/${id(releaseId)}`),
    createTrack: (body: { title: string; releaseId?: string; position?: number; credits?: T.Credit[] }) =>
      post<T.Track>('/api/artist/tracks', body),
    /** `isrc` may have dashes or spaces; null clears it. 409 when another track on the site has it. */
    updateTrack: (
      trackId: string,
      body: { title?: string; releaseId?: string; position?: number; credits?: T.Credit[]; isrc?: string | null },
    ) => patch<T.Track>(`/api/artist/tracks/${id(trackId)}`, body),
    deleteTrack: (trackId: string) => del(`/api/artist/tracks/${id(trackId)}`),
    /** A new single holding just this track; its own artwork moves to the release. */
    releaseAsSingle: (trackId: string, body: { title?: string; releaseDate?: string }) =>
      post<T.Release>(`/api/artist/tracks/${id(trackId)}/single`, body),
    myTracks: (page?: Page, signal?: AbortSignal) => list<T.Track>('/api/artist/tracks', page, signal),
    /** Own track in any status; used to poll conversion. */
    myTrack: (trackId: string, signal?: AbortSignal) =>
      get<T.Track>(`/api/artist/tracks/${id(trackId)}`, undefined, signal),

    // Library
    favorites: (page?: Page, signal?: AbortSignal) => list<T.Track>('/api/me/favorites', page, signal),
    favoriteIds: (signal?: AbortSignal) => get<{ ids: string[] }>('/api/me/favorites/ids', undefined, signal),
    /** 204 also when it already is a favorite; 404 when the public cannot see the track. */
    addFavorite: (trackId: string) => put<void>(`/api/me/favorites/${id(trackId)}`, undefined),
    removeFavorite: (trackId: string) => del(`/api/me/favorites/${id(trackId)}`),
    playlists: (page?: Page, signal?: AbortSignal) => list<T.PlaylistSummary>('/api/me/playlists', page, signal),
    createPlaylist: (body: { name: string; trackIds?: string[] }) => post<T.Playlist>('/api/me/playlists', body),
    playlist: (playlistId: string, signal?: AbortSignal) => get<T.Playlist>(`/api/me/playlists/${id(playlistId)}`, undefined, signal),
    renamePlaylist: (playlistId: string, name: string) => patch<T.Playlist>(`/api/me/playlists/${id(playlistId)}`, { name }),
    deletePlaylist: (playlistId: string) => del(`/api/me/playlists/${id(playlistId)}`),
    /** Appends in the order given; 422 when a track is not visible, 409 past the item limit. */
    addToPlaylist: (playlistId: string, trackIds: string[]) => post<T.Playlist>(`/api/me/playlists/${id(playlistId)}/items`, { trackIds }),
    removeFromPlaylist: (playlistId: string, itemId: string) => del<T.Playlist>(`/api/me/playlists/${id(playlistId)}/items/${id(itemId)}`),
    /** Every shown item id, each once, in the new order. */
    reorderPlaylist: (playlistId: string, itemIds: string[]) => put<T.Playlist>(`/api/me/playlists/${id(playlistId)}/order`, { itemIds }),

    // Media
    /** The artist's upload limits and how much storage they use. */
    artistLimits: (signal?: AbortSignal) => get<T.UploadLimits>('/api/artist/limits', undefined, signal),
    /** One artist's limits as an admin sees them; 404 for an unknown slug. */
    adminArtistLimits: (slug: string, signal?: AbortSignal) => get<T.AdminLimits>(`/api/admin/artists/${id(slug)}/limits`, undefined, signal),
    /** Replaces the artist's overrides; `{}` returns them to the site settings. 422 out of range. */
    setAdminArtistLimits: (slug: string, body: T.LimitsOverride) => put<T.AdminLimits>(`/api/admin/artists/${id(slug)}/limits`, body),
    /** 422 over the artist's file size limit; 409 `storage_full` when the file does not fit their storage. */
    trackUpload: (trackId: string, body: { contentType: string; sizeBytes: number }) =>
      post<T.UploadLink>(`/api/artist/tracks/${id(trackId)}/upload`, body),
    trackUploadComplete: (trackId: string) => post<T.Track>(`/api/artist/tracks/${id(trackId)}/upload/complete`),
    artworkUpload: (releaseId: string, body: { contentType: string; sizeBytes: number }) =>
      post<T.ImageUploadLink>(`/api/artist/releases/${id(releaseId)}/artwork`, body),
    artworkComplete: (releaseId: string, key: string) =>
      post<{ artworkUrl: string }>(`/api/artist/releases/${id(releaseId)}/artwork/complete`, { key }),
    trackArtworkUpload: (trackId: string, body: { contentType: string; sizeBytes: number }) =>
      post<T.ImageUploadLink>(`/api/artist/tracks/${id(trackId)}/artwork`, body),
    trackArtworkComplete: (trackId: string, key: string) => post<T.Track>(`/api/artist/tracks/${id(trackId)}/artwork/complete`, { key }),
    /** Removes the track's own artwork; it shows its release's again. */
    removeTrackArtwork: (trackId: string) => del<T.Track>(`/api/artist/tracks/${id(trackId)}/artwork`),
    /** Lyrics of a track the public can see; 404 when it has none. */
    lyrics: (trackId: string, signal?: AbortSignal) => get<T.Lyrics>(`/api/tracks/${id(trackId)}/lyrics`, undefined, signal),
    /** Lyrics of one of the artist's own tracks, whatever its status. */
    ownLyrics: (trackId: string, signal?: AbortSignal) => get<T.Lyrics>(`/api/artist/tracks/${id(trackId)}/lyrics`, undefined, signal),
    saveLyrics: (trackId: string, lines: T.LyricLine[]) => put<T.Lyrics>(`/api/artist/tracks/${id(trackId)}/lyrics`, { lines }),
    deleteLyrics: (trackId: string) => del(`/api/artist/tracks/${id(trackId)}/lyrics`),
    /** Ask the server to listen to the track and suggest when each of these lines starts. */
    startAutosync: (trackId: string, lines: string[]) => post<T.Autosync>(`/api/artist/tracks/${id(trackId)}/lyrics/autosync`, { lines }),
    /** The newest automatic sync of the track; 404 when there has been none. */
    autosync: (trackId: string, signal?: AbortSignal) => get<T.Autosync>(`/api/artist/tracks/${id(trackId)}/lyrics/autosync`, undefined, signal),
    /** Lyrics found in the artist's uploads that wait for them to confirm or dismiss, newest first. */
    lyricsToConfirm: (signal?: AbortSignal) => get<{ items: T.LyricsToConfirm[] }>('/api/artist/lyrics/to-confirm', undefined, signal),
    /** The lyrics found in a track's uploaded file; 404 when none wait (none found, dismissed, or the track has lyrics). */
    tagLyrics: (trackId: string, signal?: AbortSignal) => get<T.TagLyrics>(`/api/artist/tracks/${id(trackId)}/lyrics/from-tags`, undefined, signal),
    /** The artist does not want the lyrics found in the file. Saving lyrics confirms them instead. */
    dismissTagLyrics: (trackId: string) => del(`/api/artist/tracks/${id(trackId)}/lyrics/from-tags`),
    imageUpload: (body: { contentType: string; sizeBytes: number }) =>
      post<T.ImageUploadLink>('/api/artist/image', body),
    imageComplete: (key: string) => post<{ imageUrl: string }>('/api/artist/image/complete', { key }),
    play: (trackId: string, body: { device?: string } = {}) => post<T.PlayGrant>(`/api/play/${id(trackId)}`, body),
    heartbeat: (sessionId: string, body: { positionMs: number; segment: number }) =>
      post<T.HeartbeatResult | undefined>(`/api/play/sessions/${id(sessionId)}/heartbeat`, body),
    endSession: (sessionId: string, opts: { keepalive?: boolean } = {}) =>
      request<void>('POST', `/api/play/sessions/${id(sessionId)}/end`, { keepalive: opts.keepalive }),

    // Billing
    checkout: () => post<{ url: string }>('/api/billing/checkout'),
    portal: () => post<{ url: string }>('/api/billing/portal'),
    connectStart: () => post<{ url: string }>('/api/artist/connect'),
    connectStatus: (signal?: AbortSignal) => get<T.ConnectStatus>('/api/artist/connect', undefined, signal),

    // Payouts and reports
    allocations: (month?: string, signal?: AbortSignal) => get<T.MemberMonth>('/api/me/allocations', { month }, signal),
    dashboard: (month?: string, signal?: AbortSignal) =>
      get<T.ArtistDashboard>('/api/artist/dashboard', { month }, signal),
    payouts: (page?: Page, signal?: AbortSignal) => list<T.Payout>('/api/artist/payouts', page, signal),
    adminMonths: (page?: Page, signal?: AbortSignal) => list<T.AdminMonth>('/api/admin/months', page, signal),
    adminPayouts: (q: Page & { status?: T.Payout['status']; month?: string }, signal?: AbortSignal) =>
      list<T.AdminPayout>('/api/admin/payouts', q, signal),
    /** Settles a transfer whose outcome is unknown; `paid` needs `transferId`. */
    resolvePayout: (payoutId: string, body: { outcome: 'paid' | 'failed'; transferId?: string }) =>
      post<T.Payout>(`/api/admin/payouts/${id(payoutId)}/resolve`, body),
    reconcileBilling: () => post<{ queued: boolean } | undefined>('/api/admin/billing/reconcile'),
    runMonth: (month: string) => post<void>(`/api/admin/months/${id(month)}/run`),
    flags: (q: Page & { status?: T.FraudFlag['status'] }, signal?: AbortSignal) =>
      list<T.FraudFlag>('/api/admin/flags', q, signal),
    resolveFlag: (flagId: string, outcome: 'cleared' | 'confirmed') =>
      post<T.FraudFlag>(`/api/admin/flags/${id(flagId)}/resolve`, { outcome }),

    // Stations
    /** The next batch of a station (up to 20); send every track id already queued in `exclude`. 404 for a seed the public cannot see. */
    stationNext: (seed: T.StationSeed, exclude: string[] = []) => post<T.StationBatch>('/api/stations/next', { seed, exclude }),
    /** 0 clears it; 404 when the public cannot see the track. */
    rate: (trackId: string, rating: T.Rating) => put<void>(`/api/me/ratings/${id(trackId)}`, { rating }),
    /** Up to 100 ids; unrated tracks are absent. */
    ratings: (ids: string[], signal?: AbortSignal) => get<{ ratings: Record<string, 1 | -1> }>('/api/me/ratings', { ids: ids.join(',') }, signal),
    adminStationsData: (signal?: AbortSignal) => get<T.StationsData>('/api/admin/stations/data', undefined, signal),
    // Moderation
    reviewCounts: (signal?: AbortSignal) => get<T.ReviewCounts>('/api/admin/review', undefined, signal),
    newArtists: (signal?: AbortSignal) => get<{ items: T.NewArtist[] }>('/api/admin/new-artists', undefined, signal),
    /** 409 when another admin has already reviewed the artist. */
    markArtistReviewed: (artistId: string, body: { note?: string }) =>
      post<void>(`/api/admin/new-artists/${id(artistId)}/reviewed`, body),
    submitTakedown: (body: {
      trackId: string
      claimantName: string
      claimantEmail: string
      noticeText: string
      swornStatement: true
    }) => post<void>('/api/takedowns', body),
    adminTakedowns: (q: Page & { status?: T.TakedownStatus }, signal?: AbortSignal) =>
      list<T.Takedown>('/api/admin/takedowns', q, signal),
    takedownAction: (takedownId: string, body: { action: 'remove' | 'reject' | 'restore'; note: string }) =>
      post<T.Takedown>(`/api/admin/takedowns/${id(takedownId)}/action`, body),
    /** Held uploads, oldest first (up to 200; not paged). */
    duplicates: (signal?: AbortSignal) => get<{ items: T.UploadMatch[] }>('/api/admin/duplicates', undefined, signal),
    /** `release` publishes the held upload; `reject` takes it down and counts a strike against its artist. 409 once decided. */
    resolveDuplicate: (matchId: string, body: { action: 'release' | 'reject'; note?: string }) =>
      post<void>(`/api/admin/duplicates/${id(matchId)}/resolve`, body),
    myTakedowns: (page?: Page, signal?: AbortSignal) => list<T.Takedown>('/api/artist/takedowns', page, signal),
    counterNotice: (takedownId: string, text: string) =>
      post<T.Takedown>(`/api/artist/takedowns/${id(takedownId)}/counter-notice`, { text }),
  }
}

export type Api = ReturnType<typeof createApi>

export const api = createApi()

/** Where a sign-in with Google, Discord, Apple or Twitch starts, or a Patreon link (`link` only). A plain navigation, not a fetch. */
export function oauthStartUrl(provider: T.OAuthProvider | 'patreon', opts: { next?: string; link?: boolean } = {}): string {
  return buildUrl(`/api/auth/oauth/${provider}/start`, { next: opts.next, link: opts.link ? 1 : undefined })
}

/** Only same-site paths are accepted as a place to go after signing in. */
export function safeNext(next: string | null | undefined, fallback = '/browse'): string {
  if (!next || !next.startsWith('/') || next.startsWith('//') || next.startsWith('/\\')) return fallback
  return next
}
