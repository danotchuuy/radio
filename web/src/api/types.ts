// Mirrors docs/api.md exactly. Change that file first, then this one.

export type Site = {
  name: string
  tagline: string
  baseUrl: string
  supportEmail: string
  copyrightEmail: string
  legalEntityName: string
  accentColor: string
  logoUrl: string
  iconUrl: string
  mediaBaseUrl: string
  termsVersion: string
  signInMethods: SignInMethod[]
  /** Artists may ask the server to suggest lyric times (`api.artist.startAutosync`). */
  lyricsAutoSync?: boolean
  /** Patreon is configured: accounts may link it for patron access. Never a way to sign in. */
  patreon: boolean
  minimumAge: number
  membershipPriceCents: number | null
  currency: string
}

export type SignInMethod = 'email' | 'google' | 'discord' | 'apple' | 'twitch'
/** A sign-in service: everything but email links. */
export type OAuthProvider = Exclude<SignInMethod, 'email'>
/** An account that can be linked: the sign-in methods, and Patreon, which is linked only for patron access. */
export type LinkedProvider = SignInMethod | 'patreon'

export type Membership = {
  status: 'incomplete' | 'active' | 'past_due' | 'canceled'
  active: boolean
  currentPeriodEnd: string | null
  cancelAtPeriodEnd: boolean
}

export type User = {
  id: string
  email: string
  displayName: string
  isAdmin: boolean
  artistId: string | null
  membership: Membership | null
  /** Until when this session counts as freshly confirmed (see "fresh" routes), or null. */
  freshUntil: string | null
  /** Null when no Twitch account is linked. */
  twitch: null | TwitchLink
  /** Null when no Patreon account is linked. */
  patreon: null | PatreonLink
}

/** `canCheckSubscriptions` is false when Twitch was linked before subscriber access: linking again grants it. */
export type TwitchLink = { canCheckSubscriptions: boolean }

/** The lowest Twitch subscription tier that unlocks an artist's music. */
export type TwitchTier = 1 | 2 | 3

/** `canCheckMemberships` is false when Patreon no longer lets us read the listener's memberships: linking again grants it. */
export type PatreonLink = { canCheckMemberships: boolean }

export type Me = { user: null | User }

export type Identity = { provider: LinkedProvider; linkedAt: string }

export type Session = { id: string; device: string; createdAt: string; lastUsedAt: string; current: boolean }

export type LinkPurpose = 'sign_in' | 'confirm' | 'email_change_old' | 'email_change_new' | 'sign_up'

/**
 * A new account from a sign-in service, waiting for its address to be confirmed. `app`: it was
 * started by the native app (this page is in its sign-in sheet), so another address is confirmed
 * with an emailed code, and the account is handed to the app at the end.
 */
export type PendingSignup = { provider: OAuthProvider; email: string; name: string; app?: boolean }

/** How a sign-up started by the app ends: the page sends the sheet to the app with this URL. */
export type AppRedirect = { appRedirect: string }

/** `pending` is true on the first of the two email-change links. */
export type LinkResult = { me: Me; purpose: LinkPurpose; next: string; pending?: boolean }

/** Worked out by the server from a link's address on every read; ignored when sent. */
export type Platform = 'twitch' | 'youtube' | 'instagram' | 'tiktok' | 'bandcamp' | 'soundcloud' | 'spotify' | 'bluesky' | 'website'

/** A link on an artist's page. A known platform sent with an empty label is saved with the platform's name. */
export type ProfileLink = { label: string; url: string; platform: Platform }

/** A link as it is sent: the server works out `platform` itself. */
export type ProfileLinkInput = { label: string; url: string }

/** The artist's own Twitch channel, for adding to their links. */
export type TwitchChannel = { login: string; displayName: string; url: string }

export type ArtistProfile = {
  id: string
  slug: string
  name: string
  bio: string
  links: ProfileLink[]
  imageUrl: string | null
  termsAcceptedAt: string | null
  stripeConnected: boolean
  payoutsEnabled: boolean
  payoutsPaused: boolean
  /** The account has a Twitch account linked. */
  twitchLinked: boolean
  /** Lowest Twitch tier that unlocks the music; null: subscriber access off. */
  twitchTier: TwitchTier | null
  /** The account has a Patreon account linked. */
  patreonLinked: boolean
  /** Lowest pledge in cents that unlocks the music (1: any paying patron); null: patron access off. */
  patreonMinCents: number | null
}

/** A tier on the artist's Patreon page. */
export type PatreonTier = { id: string; title: string; amountCents: number }

/** Artists with patron access whose Patreon page the listener actively supports, as last checked. */
export type PatreonMemberships = { items: { artist: ArtistCard; amountCents: number }[]; checkedAt: string | null }

/** Artists the listener subscribes to on Twitch, as last checked (`checkedAt` null before the first check). */
export type TwitchSubscriptions = { items: { artist: ArtistCard; tier: TwitchTier }[]; checkedAt: string | null }

export type AuditEntry = {
  id: number
  actor: string
  actorUserId: string | null
  action: string
  subjectType: string
  subjectId: string
  details: object
  createdAt: string
}

export type ArtistCard = { id: string; slug: string; name: string; imageUrl: string | null }

/**
 * `tracks`: live tracks that are in no release. `genres`: genre ids of the artist's releases, most used first.
 * `upcoming`: the artist's scheduled releases, soonest first, without tracks.
 */
/** `imageColor`: the photo's most prominent colour, `#rrggbb`, like `Release.artworkColor`. */
export type ArtistPage = ArtistCard & { imageColor?: string; bio: string; links: ProfileLink[]; releases: Release[]; tracks: Track[]; genres: string[]; upcoming: Upcoming[] }

/** A scheduled release as the public artist page teases it. `publishAt`: RFC 3339 UTC. */
export type Upcoming = { id: string; title: string; kind: ReleaseKind; artworkUrl: string | null; artworkColor?: string; publishAt: string }

export type ReleaseKind = 'album' | 'ep' | 'single'

export type Release = {
  id: string
  artist: ArtistCard
  title: string
  kind: ReleaseKind
  artworkUrl: string | null
  /** The cover's most prominent colour, `#rrggbb`; absent without artwork or until the server has worked it out. */
  artworkColor?: string
  /** `YYYY-MM-DD` */
  releaseDate: string | null
  tracks: Track[]
  /** Twitch subscriber access: 0 members only, null the artist's default. */
  twitchTier: 0 | TwitchTier | null
  /** Patron access: 0 members only, null the artist's rule, otherwise the lowest pledge in cents. */
  patreonMinCents: number | null
  /** Up to 3 genre ids (from `GET /api/genres`), each once, in the artist's order. */
  genres: string[]
  /** When a scheduled release goes public (RFC 3339 UTC); null once out or if not scheduled. */
  publishAt: string | null
  /** The release's UPC or EAN barcode number, 12 or 13 digits; left out when not set. */
  upc?: string
}

export type Genre = { id: string; name: string }

/** `releases`: how many releases the public can see in the genre. */
export type GenreCount = Genre & { releases: number }

/** Best match first: up to 8 artists, 8 releases and 20 tracks. */
export type SearchResults = { artists: ArtistCard[]; releases: Release[]; tracks: Track[] }

/** `held`: converted, but kept back for an admin because it sounds like another artist's track or a taken-down one. */
export type TrackStatus = 'pending_upload' | 'processing' | 'live' | 'failed' | 'taken_down' | 'held'

export type Credit = { role: string; name: string }

export type Track = {
  id: string
  artist: ArtistCard
  releaseId: string | null
  title: string
  position: number
  durationMs: number
  credits: Credit[]
  status: TrackStatus
  previewUrl: string | null
  /** The track's own artwork if it has one, else its release's. */
  artworkUrl: string | null
  /** The cover's most prominent colour, `#rrggbb`; absent without artwork or until the server has worked it out. */
  artworkColor?: string
  /** Whether `artworkUrl` is the track's own. */
  ownArtwork?: boolean
  /** Whether the track has lyrics (`api.lyrics`). */
  hasLyrics?: boolean
  /** The recording's ISRC, 12 characters without dashes (`formatISRC` adds them); left out when not set. */
  isrc?: string
}

/** A member's playlist as lists show it. `trackCount` and `durationMs` count only the tracks shown. */
export type PlaylistSummary = {
  id: string
  name: string
  trackCount: number
  durationMs: number
  /** Up to 4 different covers, from the first tracks. */
  artworkUrls: string[]
  createdAt: string
  updatedAt: string
}

/** A playlist with its items in order. An item has its own id: a track may appear more than once. */
export type Playlist = PlaylistSummary & { items: PlaylistItem[] }

export type PlaylistItem = { id: string; track: Track }

/** One line of lyrics; an empty `text` is a gap between verses. `timeMs` is when it starts. */
export type LyricLine = { text: string; timeMs: number | null }
/** `synced`: every line with words has a time, so the player can highlight along. */
export type Lyrics = { lines: LyricLine[]; synced: boolean }
/** A suggested line start; `sure: false` asks the artist to check it. */
export type LineSuggestion = { timeMs: number | null; sure: boolean }
/** The newest automatic sync of a track: `suggestions`, one per line sent, once `done`. */
export type Autosync = {
  status: 'queued' | 'running' | 'done' | 'failed'
  /** `tags` when the site asked, for lyrics found in the uploaded file; `artist` otherwise. */
  source: 'artist' | 'tags'
  lines: string[]
  suggestions?: LineSuggestion[]
  error?: string
  requestedAt: string
  finishedAt?: string
}

/** Lyrics found in an uploaded file's tags, waiting for the artist: not shown to listeners. */
export type TagLyrics = { lines: LyricLine[]; synced: boolean }
/** A track whose upload had lyrics in its tags, with the newest automatic sync of the track. */
export type LyricsToConfirm = TagLyrics & { track: Track; foundAt: string; autosync: Autosync | null }

/** A one-time storage link. Send every header in `headers` and a body of exactly `sizeBytes`. */
export type UploadLink = { uploadUrl: string; method: 'PUT'; headers: Record<string, string>; expiresAt: string }

/** Image links also carry the storage `key`, which is passed to the matching `complete` route. */
export type ImageUploadLink = UploadLink & { key: string }

/** An artist's upload limits and storage use (`GET /api/artist/limits`). Sizes are bytes. */
export type UploadLimits = {
  maxFileBytes: number
  maxMinutes: number
  tracksPerDay: number
  /** The storage allowance. */
  storageBytes: number
  /** Fixed by an admin rather than earned through plays. */
  storageSet: boolean
  tracksToday: number
  usedBytes: number
  /** Older files not measured yet; they are counted once measured. */
  unmeasured: number
  countedPlays: number
  /** Counted plays at which the allowance grows next; null when it is fixed or at the most. */
  nextStepPlays: number | null
  /** The allowance then. */
  nextStepBytes: number | null
}

/** One artist's overrides; null (or missing) keeps the site setting. */
export type LimitsOverride = {
  maxFileMb?: number | null
  maxMinutes?: number | null
  tracksPerDay?: number | null
  storageMb?: number | null
  note?: string
}

export type AdminLimits = {
  /** The artist's name. */
  artist: string
  effective: Pick<UploadLimits, 'maxFileBytes' | 'maxMinutes' | 'tracksPerDay' | 'storageBytes' | 'storageSet'>
  override: LimitsOverride
  usedBytes: number
}

export type PlayGrant = {
  sessionId: string
  playlistUrl: string
  token: string
  /** For segment URLs (`?st=`) in native players, which cannot send a header there. The web player ignores it. */
  segmentToken?: string
  expiresAt: string
  heartbeatSeconds: number
}

export type HeartbeatResult = { token?: string; segmentToken?: string; expiresAt?: string }

export type ConnectStatus = { connected: boolean; payoutsEnabled: boolean; detailsSubmitted: boolean }

export type MemberMonth = {
  month: string
  closed: boolean
  feeCents: number
  processingCents: number
  siteShareCents: number
  distributedCents: number
  artists: { artist: ArtistCard; seconds: number; amountCents: number }[]
}

export type ArtistDashboard = {
  month: string
  closed: boolean
  plays: number
  listeners: number
  seconds: number
  /** Plays of 30 s or more by Twitch subscribers without a membership; not paid from memberships. */
  subscriberPlays: number
  /** The same for patrons let in by Patreon. */
  patronPlays: number
  /** The same for listeners let in by the artist's access grants and codes. */
  invitedPlays: number
  earnedCents: number
  heldCents: number
  balanceCents: number
  tracks: { trackId: string; title: string; plays: number; seconds: number }[]
  history: { month: string; earnedCents: number; listeners: number }[]
}

export type Payout = {
  id: string
  month: string
  amountCents: number
  status: 'pending' | 'paid' | 'failed'
  paidAt: string | null
}

/** `needsReview`: pending for over 20 hours, so a person has to settle it. */
export type AdminPayout = Payout & {
  artist: ArtistCard
  needsReview: boolean
  failureReason: string | null
  stripeTransferId: string | null
  createdAt: string
}

export type FraudFlag = {
  id: string
  month: string
  userId: string | null
  artist: ArtistCard | null
  reason: string
  details: object
  status: 'open' | 'cleared' | 'confirmed'
  createdAt: string
}

// docs/api.md gives only `{month,closedAt,summary}`; the nullability of closedAt and the
// shape of summary are assumptions.
export type AdminMonth = { month: string; closedAt: string | null; summary: object | null }

/** How many of each kind of thing wait for a person (`GET /api/admin/review`). */
export type ReviewCounts = {
  /** Takedown notices not acted on. */
  takedowns: number
  /** Open fraud flags. */
  flags: number
  /** Payouts whose outcome is unknown. */
  payouts: number
  /** Uploads held by the duplicate check. */
  heldUploads: number
  /** Artists with music out that no admin has reviewed. */
  newArtists: number
}

/** An artist with music out that no admin has reviewed, with their first five live tracks. */
export type NewArtist = {
  id: string
  slug: string
  name: string
  joinedAt: string
  firstLiveAt: string
  liveTracks: number
  tracks: { id: string; title: string; durationMs: number; previewUrl: string | null; publishedAt: string | null }[]
}

export type TakedownStatus = 'received' | 'removed' | 'rejected' | 'counter_noticed' | 'restored'

export type Takedown = {
  id: string
  track: Track
  claimantName: string
  noticeText: string
  receivedAt: string
  status: TakedownStatus
  actionNote: string
  counterNotice: string | null
}

/** A track in the duplicate check. */
export type MatchTrack = {
  id: string
  title: string
  status: TrackStatus
  previewUrl: string | null
  artistId: string
  artistSlug: string
  artistName: string
}

/** A held upload and the track it sounds like. */
export type UploadMatch = {
  id: string
  /** The held upload. */
  track: MatchTrack
  /** The track it sounds like. */
  matched: MatchTrack
  /** 0.6–1; 1 is identical. */
  score: number
  /** `other_artist`: like another artist's track. `taken_down`: like a track that was taken down. */
  reason: 'other_artist' | 'taken_down'
  /** When the upload was held. */
  createdAt: string
}

/** A code an artist shares; redeeming it gives `accessDays` of access to their music. */
export type AccessCode = {
  id: string
  /** "ABCDE-FGHJK": 10 characters, never 0 O 1 I L. */
  code: string
  label: string
  maxUses: number
  uses: number
  /** How long access lasts from redeeming, 1–365. */
  accessDays: number
  /** The last moment it can be redeemed. */
  expiresAt: string
  revokedAt: string | null
  createdAt: string
  state: 'open' | 'used_up' | 'expired' | 'revoked'
}

/** Access an artist gave: to an address, or to whoever redeemed a code (whose address is not shown). */
export type AccessGrant = {
  id: string
  email: string | null
  code: string | null
  codeLabel: string | null
  note: string
  expiresAt: string
  revokedAt: string | null
  createdAt: string
}

/** An artist the listener can hear in full through a grant or a code. */
export type MyAccess = { artist: ArtistCard; expiresAt: string }

// Stations

export type StationSeedKind = 'track' | 'artist' | 'release' | 'genre'
/** Where a station starts: `track:<id>`, `artist:<slug>`, `release:<id>` or `genre:<id>`. */
export type StationSeed = `${StationSeedKind}:${string}`
/** Why the station chose a track: where it started, the genres it shares, a thumbs up, or something different. */
export type StationReason = { kind: 'seed' | 'shared_genres' | 'liked' | 'discovery'; genres?: string[] }
export type StationBatch = {
  seed: { kind: StationSeedKind; id: string; title: string; genres: string[] }
  items: { track: Track; reason: StationReason }[]
}
/** 1 thumbs up, -1 thumbs down; 0 (only sent) clears it. */
export type Rating = 1 | -1 | 0
/** How much listening the last `days` hold, for listener-behaviour matching later. */
export type StationsData = {
  days: number
  members: number
  plays: number
  skips: number
  ratings: number
  /** Tracks with at least `minListeners` distinct members listening. */
  tracksWithListeners: number
  minListeners: number
  behaviourMatching: boolean
}

export type List<T> = { items: T[]; next: string }

export type ErrorCode =
  | 'unauthenticated'
  | 'membership_required'
  | 'forbidden'
  | 'confirmation_required'
  | 'not_found'
  | 'conflict'
  | 'invalid'
  | 'rate_limited'
  | 'billing_unconfigured'
  | 'storage_full'
  | (string & {})

export type ErrorBody = { error: { code: ErrorCode; message: string } }
