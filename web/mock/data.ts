// Fixture data for the mock back end. Shapes follow src/api/types.ts (docs/api.md).
import { randomUUID } from 'node:crypto'
import type * as T from '../src/api/types.ts'
import { isSung } from '../src/lib/lyrics.ts'
import { platformOf } from '../src/lib/platforms.ts'
import { STREAM_MS } from './media.ts'

const now = Date.now()
const iso = (offsetDays = 0) => new Date(now + offsetDays * 86_400_000).toISOString()
export const month = (delta: number) => {
  const d = new Date()
  const m = new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth() + delta, 1))
  return `${m.getUTCFullYear()}-${String(m.getUTCMonth() + 1).padStart(2, '0')}`
}

export const site: T.Site = {
  name: 'Demo Listening Room',
  tagline: 'Your membership pays the artists you play',
  baseUrl: 'http://localhost:5173',
  supportEmail: 'support@mock.test',
  copyrightEmail: 'copyright@mock.test',
  legalEntityName: 'Demo Music Operator LLC',
  accentColor: '#3b6fd4',
  logoUrl: '',
  iconUrl: '/mock-media/art/site-icon.svg',
  mediaBaseUrl: '/mock-media',
  termsVersion: '0.1-draft',
  signInMethods: ['email', 'google', 'discord', 'apple', 'twitch'],
  patreon: true,
  lyricsAutoSync: true,
  minimumAge: 13,
  membershipPriceCents: 500,
  currency: 'USD',
}

/**
 * `twitchScopes`: the Twitch link allows subscription checks (false for a link made before subscriber
 * access). `twitchSubs`: the Twitch channels, by artist, the person subscribes to, as Twitch would answer.
 * `patreonScopes`: the Patreon link may read memberships. `patreonPledges`: the person's active pledges,
 * by artist, in cents, as Patreon would answer.
 */
export type MockUser = Omit<T.User, 'freshUntil' | 'twitch' | 'patreon'> & {
  identities: T.Identity[]
  twitchScopes?: boolean
  twitchSubs?: { artistId: string; tier: T.TwitchTier }[]
  twitchCheckedAt?: string | null
  patreonScopes?: boolean
  patreonPledges?: { artistId: string; amountCents: number }[]
  patreonCheckedAt?: string | null
}

/** The user as `Me` shows it. */
export const publicUser = (u: MockUser, freshUntil: string | null): T.User => {
  const { identities, twitchScopes, twitchSubs: _subs, twitchCheckedAt: _checked, patreonScopes, patreonPledges: _pledges, patreonCheckedAt: _pChecked, ...rest } = u
  const twitch = identities.some((i) => i.provider === 'twitch') ? { canCheckSubscriptions: !!twitchScopes } : null
  const patreon = identities.some((i) => i.provider === 'patreon') ? { canCheckMemberships: !!patreonScopes } : null
  return { ...rest, freshUntil, twitch, patreon }
}

export const membership = (status: T.Membership['status'], active: boolean): T.Membership => ({ status, active, currentPeriodEnd: iso(18), cancelAtPeriodEnd: false })

export const artists: T.ArtistCard[] = [
  { id: 'a1000000-0000-4000-8000-000000000001', slug: 'harbour-lights', name: 'Harbour Lights', imageUrl: '/mock-media/art/harbour-lights.svg' },
  { id: 'a1000000-0000-4000-8000-000000000002', slug: 'ines-moreau', name: 'Inès Moreau', imageUrl: '/mock-media/art/ines-moreau.svg' },
  { id: 'a1000000-0000-4000-8000-000000000003', slug: 'the-quiet-tens', name: 'The Quiet Tens', imageUrl: null },
]

export const users: MockUser[] = [
  { id: 'u1000000-0000-4000-8000-000000000001', email: 'member@mock.test', displayName: 'Morgan Member', isAdmin: false, artistId: null, membership: membership('active', true), identities: [{ provider: 'email', linkedAt: iso(-200) }, { provider: 'google', linkedAt: iso(-90) }] },
  { id: 'u1000000-0000-4000-8000-000000000002', email: 'artist@mock.test', displayName: 'Harbour Lights', isAdmin: false, artistId: artists[0]!.id, membership: membership('active', true), identities: [{ provider: 'email', linkedAt: iso(-300) }, { provider: 'twitch', linkedAt: iso(-280) }, { provider: 'patreon', linkedAt: iso(-270) }], twitchScopes: true, twitchSubs: [], twitchCheckedAt: iso(-1), patreonScopes: true, patreonPledges: [], patreonCheckedAt: iso(-1) },
  { id: 'u1000000-0000-4000-8000-000000000003', email: 'admin@mock.test', displayName: 'Ada Admin', isAdmin: true, artistId: null, membership: null, identities: [{ provider: 'email', linkedAt: iso(-400) }] },
  { id: 'u1000000-0000-4000-8000-000000000004', email: 'pastdue@mock.test', displayName: 'Pat Pastdue', isAdmin: false, artistId: null, membership: membership('past_due', false), identities: [{ provider: 'email', linkedAt: iso(-100) }] },
  { id: 'u1000000-0000-4000-8000-000000000005', email: 'visitor@mock.test', displayName: 'Vic Visitor', isAdmin: false, artistId: null, membership: null, identities: [{ provider: 'email', linkedAt: iso(-10) }] },
  // No membership; subscribes on Twitch to Inès Moreau (whose access is on) and Harbour Lights (off until the artist turns it on).
  { id: 'u1000000-0000-4000-8000-000000000006', email: 'twitch@mock.test', displayName: 'Tess Twitch', isAdmin: false, artistId: null, membership: null, identities: [{ provider: 'email', linkedAt: iso(-60) }, { provider: 'twitch', linkedAt: iso(-60) }], twitchScopes: true, twitchSubs: [{ artistId: artists[1]!.id, tier: 1 }, { artistId: artists[0]!.id, tier: 2 }], twitchCheckedAt: iso(-0.2) },
  // Twitch linked before subscriber access: the account page offers to link it again.
  { id: 'u1000000-0000-4000-8000-000000000007', email: 'oldtwitch@mock.test', displayName: 'Olly Oldlink', isAdmin: false, artistId: null, membership: null, identities: [{ provider: 'email', linkedAt: iso(-150) }, { provider: 'twitch', linkedAt: iso(-140) }], twitchScopes: false, twitchSubs: [{ artistId: artists[1]!.id, tier: 3 }], twitchCheckedAt: null },
  // No membership; pledges $5 to Harbour Lights (patron access off until the artist turns it on) and $1 to Inès Moreau (any paying patron).
  { id: 'u1000000-0000-4000-8000-000000000008', email: 'patron@mock.test', displayName: 'Pia Patron', isAdmin: false, artistId: null, membership: null, identities: [{ provider: 'email', linkedAt: iso(-45) }, { provider: 'patreon', linkedAt: iso(-44) }], patreonScopes: true, patreonPledges: [{ artistId: artists[0]!.id, amountCents: 500 }, { artistId: artists[1]!.id, amountCents: 100 }], patreonCheckedAt: iso(-0.1) },
  // Patreon linked, but its permission to read memberships is gone: the account page offers to link it again.
  { id: 'u1000000-0000-4000-8000-000000000009', email: 'oldpatron@mock.test', displayName: 'Otto Oldpatron', isAdmin: false, artistId: null, membership: null, identities: [{ provider: 'email', linkedAt: iso(-120) }, { provider: 'patreon', linkedAt: iso(-110) }], patreonScopes: false, patreonPledges: [{ artistId: artists[1]!.id, amountCents: 300 }], patreonCheckedAt: null },
]

/** Links with `platform` worked out from the address, as the server does on every read. */
export const withPlatforms = (links: { label: string; url: string }[]): T.ProfileLink[] => links.map((l) => ({ label: l.label, url: l.url, platform: platformOf(l.url) }))

export const profiles = new Map<string, T.ArtistProfile>(
  artists.map((a, i) => [
    a.id,
    {
      ...a,
      bio: ['Four friends, two guitars and a drum machine found in a skip.\nRecorded in a boat shed.', 'Songs in two languages, mostly about weather.', 'Slow instrumental music for long drives.'][i]!,
      // No Twitch or YouTube link yet: the browser test adds them.
      links: withPlatforms(
        i === 0
          ? [
              { label: 'Buy our records', url: 'https://harbourlights.bandcamp.com/' },
              { label: 'Instagram', url: 'https://www.instagram.com/harbourlights.mock/' },
              { label: 'Spotify', url: 'https://open.spotify.com/artist/0mockharbourlights' },
              { label: 'Website', url: 'https://harbour-lights.mock.test' },
            ]
          : [],
      ),
      termsAcceptedAt: iso(-300),
      stripeConnected: i !== 0,
      payoutsEnabled: i !== 0,
      payoutsPaused: false,
      // Inès Moreau has no mock account, so her Twitch link is set here; the others follow their account.
      twitchLinked: i === 1,
      twitchTier: i === 1 ? 1 : null,
      // Likewise her Patreon link: any paying patron may play.
      patreonLinked: i === 1,
      patreonMinCents: i === 1 ? 1 : null,
    },
  ]),
)

/** The tiers of each artist's Patreon creator page. An artist with Patreon linked but no entry here has no creator page. */
export const patreonPages = new Map<string, T.PatreonTier[]>([
  [
    artists[0]!.id,
    [
      { id: 'pt-1001', title: 'Deckhand', amountCents: 300 },
      { id: 'pt-1002', title: 'Crew', amountCents: 500 },
      { id: 'pt-1003', title: 'Captain', amountCents: 1000 },
    ],
  ],
  [artists[1]!.id, [{ id: 'pt-2001', title: 'Umbrella', amountCents: 100 }]],
])

/** The profile with `twitchLinked` and `patreonLinked` taken from its owner's linked accounts. */
export const profileOf = (artistId: string): T.ArtistProfile | undefined => {
  const p = profiles.get(artistId)
  if (!p) return undefined
  const owner = users.find((u) => u.artistId === artistId)
  if (owner) p.twitchLinked = owner.identities.some((i) => i.provider === 'twitch')
  if (!p.twitchLinked) p.twitchTier = null
  if (owner) p.patreonLinked = owner.identities.some((i) => i.provider === 'patreon')
  if (!p.patreonLinked) p.patreonMinCents = null
  p.links = withPlatforms(p.links)
  return p
}

/** The lowest pledge in cents that unlocks a track, or null when patrons cannot play it. */
export const patreonMinFor = (t: T.Track): number | null => {
  const p = profileOf(t.artist.id)
  if (p?.patreonMinCents === null || p?.patreonMinCents === undefined) return null
  const r = t.releaseId ? releases.find((x) => x.id === t.releaseId) : undefined
  const min = r?.patreonMinCents ?? p.patreonMinCents
  return min === 0 ? null : min
}

/** The artists with patron access on whose page the person actively supports. */
export const patreonMemberships = (u: MockUser): T.PatreonMemberships => ({
  items: (u.patreonPledges ?? []).flatMap((s) => {
    const artist = artists.find((a) => a.id === s.artistId)
    const on = profileOf(s.artistId)?.patreonMinCents
    return artist && on !== null && on !== undefined ? [{ artist, amountCents: s.amountCents }] : []
  }),
  checkedAt: u.patreonCheckedAt ?? null,
})

/** The lowest Twitch tier that unlocks a track, or null when Twitch subscribers cannot play it. */
export const twitchTierFor = (t: T.Track): T.TwitchTier | null => {
  const p = profileOf(t.artist.id)
  if (!p?.twitchTier) return null
  const r = t.releaseId ? releases.find((x) => x.id === t.releaseId) : undefined
  const tier = r?.twitchTier ?? p.twitchTier
  return tier === 0 ? null : tier
}

export const twitchSubscriptions = (u: MockUser): T.TwitchSubscriptions => ({
  items: (u.twitchSubs ?? []).flatMap((s) => {
    const artist = artists.find((a) => a.id === s.artistId)
    return artist ? [{ artist, tier: s.tier }] : []
  }),
  checkedAt: u.twitchCheckedAt ?? null,
})

let trackSeq = 0
export const mkTrack = (artist: T.ArtistCard, releaseId: string | null, title: string, position: number, status: T.TrackStatus = 'live'): T.Track => {
  const id = `t1000000-0000-4000-8000-${String(++trackSeq).padStart(12, '0')}`
  return {
    id,
    artist,
    releaseId,
    title,
    position,
    durationMs: status === 'live' || status === 'taken_down' || status === 'held' ? STREAM_MS : 0,
    credits: position === 1 ? [{ role: 'Written by', name: artist.name }] : [],
    status,
    previewUrl: status === 'live' || status === 'held' ? `/mock-media/previews/${id}.wav` : null,
    artworkUrl: releaseId ? `/mock-media/art/${releaseId}.svg` : artist.imageUrl,
  }
}

/** The same list, ids and order as internal/catalog/genres.go. */
export const genres: T.Genre[] = [
  { id: 'ambient', name: 'Ambient' },
  { id: 'blues', name: 'Blues' },
  { id: 'chiptune', name: 'Chiptune and game music' },
  { id: 'classical', name: 'Classical' },
  { id: 'country', name: 'Country' },
  { id: 'electronic', name: 'Electronic' },
  { id: 'experimental', name: 'Experimental' },
  { id: 'folk', name: 'Folk' },
  { id: 'hip-hop', name: 'Hip-hop' },
  { id: 'indie', name: 'Indie' },
  { id: 'jazz', name: 'Jazz' },
  { id: 'latin', name: 'Latin' },
  { id: 'lo-fi', name: 'Lo-fi' },
  { id: 'metal', name: 'Metal' },
  { id: 'pop', name: 'Pop' },
  { id: 'punk', name: 'Punk' },
  { id: 'r-and-b', name: 'R&B and soul' },
  { id: 'reggae', name: 'Reggae' },
  { id: 'rock', name: 'Rock' },
  { id: 'singer-songwriter', name: 'Singer-songwriter' },
  { id: 'soundtrack', name: 'Soundtrack' },
  { id: 'world', name: 'World' },
]

/**
 * A release as stored. `publishAt` is kept after it passes (as the server keeps `publish_at`): responses
 * show it only while it is ahead. `createdAt` orders releases that were never scheduled.
 */
export type MockRelease = Omit<T.Release, 'tracks'> & { createdAt: string }
export const releases: MockRelease[] = []
export const tracks: T.Track[] = []

/** Whether the release is scheduled and its time has not come: hidden from everyone but its artist. */
export const scheduled = (r: { publishAt: string | null }) => !!r.publishAt && Date.parse(r.publishAt) > Date.now()
/** When the release came out (or will): its publish time, else when it was created. */
export const outAt = (r: MockRelease) => r.publishAt ?? r.createdAt

const mkRelease = (artist: T.ArtistCard, n: number, title: string, kind: T.ReleaseKind, date: string, titles: (string | [string, T.TrackStatus])[], genres: string[], twitchTier: T.Release['twitchTier'] = null, patreonMinCents: number | null = null, publishAt: string | null = null) => {
  const id = `r1000000-0000-4000-8000-${String(n).padStart(12, '0')}`
  releases.push({ id, artist, title, kind, artworkUrl: `/mock-media/art/${id}.svg`, releaseDate: date, twitchTier, patreonMinCents, genres, publishAt, createdAt: `${date}T12:00:00.000Z` })
  titles.forEach((t, i) => tracks.push(typeof t === 'string' ? mkTrack(artist, id, t, i + 1) : mkTrack(artist, id, t[0], i + 1, t[1])))
}

mkRelease(artists[0]!, 1, 'Low Tide Radio', 'album', '2026-10-02', ['Slipway', 'Low Tide Radio', 'Salt on the Dial', 'Night Ferry', ['Unfinished Demo', 'pending_upload'], ['Borrowed Chorus', 'taken_down']], ['indie', 'folk'])
mkRelease(artists[0]!, 2, 'Harbour Lights EP', 'ep', '2025-05-17', ['Lamp Room', 'Breakwater', 'Signal Flags'], ['folk'])
mkRelease(artists[1]!, 3, 'Pluie Fine', 'album', '2026-11-20', ['Pluie Fine', 'Small Hours', 'Le Vent Tourne', 'Umbrella Song'], ['jazz', 'singer-songwriter'])
mkRelease(artists[1]!, 4, 'Orage', 'single', '2026-08-01', ['Orage'], ['electronic'], 0, 0)
mkRelease(artists[2]!, 5, 'Mile Markers', 'album', '2026-06-09', ['Mile 1', 'Mile 40', 'Mile 212', 'Last Exit'], ['rock', 'indie'])
{
  // Scheduled four days ahead, on the hour, so the artist page teases it under "Coming soon".
  const at = new Date(now + 4 * 86_400_000)
  at.setUTCMinutes(0, 0, 0)
  mkRelease(artists[0]!, 6, 'Foghorn Choir', 'single', at.toISOString().slice(0, 10), ['Foghorn Choir'], ['folk'], null, null, at.toISOString())
}
tracks.push(mkTrack(artists[0]!, null, 'Shed Session (live)', 1))
// Held by the duplicate check (see `uploadMatches`). Added last so the other tracks keep their ids.
tracks.push(mkTrack(artists[0]!, 'r1000000-0000-4000-8000-000000000002', 'Tidewater', 4, 'held'), mkTrack(artists[2]!, 'r1000000-0000-4000-8000-000000000005', 'Chorus, Borrowed', 5, 'held'))
// Standard identifiers on another artist's work, so Harbour Lights can try a taken ISRC.
tracks.find((t) => t.title === 'Pluie Fine')!.isrc = 'FRZ032600001'
releases.find((r) => r.title === 'Pluie Fine')!.upc = '4006381333931'

export const releaseWithTracks = ({ createdAt: _, ...r }: MockRelease, all: boolean): T.Release => ({
  ...r,
  publishAt: scheduled(r) ? r.publishAt : null,
  tracks: tracks.filter((t) => t.releaseId === r.id && (all || t.status === 'live')).sort((a, b) => a.position - b.position),
})

/** Whether the public can see the track: live, and not on a release that is still scheduled. */
export const publicTrack = (t: T.Track) => {
  if (t.status !== 'live') return false
  const r = t.releaseId ? releases.find((x) => x.id === t.releaseId) : undefined
  return !r || !scheduled(r)
}

export const memberMonth = (m: string, user: MockUser | null): T.MemberMonth => {
  const closed = m < month(0)
  const charged = !!user?.membership && user.membership.status !== 'incomplete'
  if (!charged) return { month: m, closed, feeCents: 0, processingCents: 0, siteShareCents: 0, distributedCents: 0, artists: [] }
  return {
    month: m,
    closed,
    feeCents: 500,
    processingCents: 45,
    siteShareCents: 68,
    distributedCents: 387,
    artists:
      m === month(-2)
        ? []
        : [
            { artist: artists[0]!, seconds: 6 * 3600, amountCents: 218 },
            { artist: artists[1]!, seconds: 3 * 3600 + 1200, amountCents: 121 },
            { artist: artists[2]!, seconds: 4020, amountCents: 48 },
          ],
  }
}

export const dashboard = (m: string, artistId: string): T.ArtistDashboard => {
  const own = tracks.filter((t) => t.artist.id === artistId && t.status === 'live')
  const closed = m < month(0)
  return {
    month: m,
    closed,
    plays: 1284,
    listeners: 61,
    seconds: 262_800,
    subscriberPlays: 37,
    patronPlays: 22,
    invitedPlays: 14,
    earnedCents: closed ? 14_230 : 9870,
    heldCents: 640,
    balanceCents: closed ? 0 : 9870,
    tracks: own.map((t, i) => ({ trackId: t.id, title: t.title, plays: 410 - i * 47, seconds: (410 - i * 47) * 205 })),
    history: [-6, -5, -4, -3, -2, -1, 0].map((d, i) => ({ month: month(d), earnedCents: [3120, 5480, 7910, 9040, 12_660, 14_230, 9870][i]!, listeners: [14, 22, 31, 38, 52, 58, 61][i]! })),
  }
}

export const payouts: T.Payout[] = [
  { id: randomUUID(), month: month(-1), amountCents: 14_230, status: 'pending', paidAt: null },
  { id: randomUUID(), month: month(-2), amountCents: 12_660, status: 'paid', paidAt: iso(-25) },
  { id: randomUUID(), month: month(-3), amountCents: 9040, status: 'paid', paidAt: iso(-56) },
  { id: randomUUID(), month: month(-4), amountCents: 7910, status: 'failed', paidAt: null },
]

const takenDown = tracks.find((t) => t.status === 'taken_down')!
export const takedowns: T.Takedown[] = [
  { id: randomUUID(), track: takenDown, claimantName: 'Rights Holder Ltd', noticeText: 'The chorus of this track reproduces our recording “Original Chorus” (1998) without a licence. We own the master and the composition.\n\n1 Sample Street, Sample Town. +1 555 0100.', receivedAt: iso(-6), status: 'removed', actionNote: 'Notice complete and specific; track removed.', counterNotice: null },
  { id: randomUUID(), track: tracks.find((t) => t.title === 'Orage')!, claimantName: 'J. Claimant', noticeText: 'I wrote the lyrics to this song in 2019 and did not give permission for this recording.\n\n22 Sample Road. +1 555 0101.', receivedAt: iso(-1), status: 'received', actionNote: '', counterNotice: null },
  { id: randomUUID(), track: tracks.find((t) => t.title === 'Mile 40')!, claimantName: 'Somebody Else', noticeText: 'This sounds like my song.', receivedAt: iso(-30), status: 'rejected', actionNote: 'Notice did not identify the work or the claimant’s rights.', counterNotice: null },
]

/**
 * The duplicate check's open and decided matches (upload_matches). Harbour Lights' "Tidewater" sounds
 * like Inès Moreau's "Umbrella Song"; The Quiet Tens' "Chorus, Borrowed" like the taken-down "Borrowed Chorus".
 */
export type MockUploadMatch = { id: string; trackId: string; matchedTrackId: string; score: number; reason: T.UploadMatch['reason']; createdAt: string; resolvedAt: string | null; resolution: 'released' | 'rejected' | null; note: string }
export const uploadMatches: MockUploadMatch[] = []
{
  const byTitle = (title: string) => tracks.find((t) => t.title === title)!.id
  uploadMatches.push(
    { id: 'd1000000-0000-4000-8000-000000000001', trackId: byTitle('Tidewater'), matchedTrackId: byTitle('Umbrella Song'), score: 0.912, reason: 'other_artist', createdAt: iso(-2), resolvedAt: null, resolution: null, note: '' },
    { id: 'd1000000-0000-4000-8000-000000000002', trackId: byTitle('Chorus, Borrowed'), matchedTrackId: takenDown.id, score: 0.968, reason: 'taken_down', createdAt: iso(-1), resolvedAt: null, resolution: null, note: '' },
  )
}
/** Strikes by artist id, as upheld notices and rejected duplicates count them (artists.strikes). */
export const strikes = new Map<string, number>()

export const flags: T.FraudFlag[] = [
  { id: randomUUID(), month: month(-1), userId: users[4]!.id, artist: artists[2]!, reason: 'single_artist_round_the_clock', details: { hoursPerDay: 23.4, days: 27 }, status: 'open', createdAt: iso(-3) },
  { id: randomUUID(), month: month(-1), userId: null, artist: artists[1]!, reason: 'income_from_few_new_accounts', details: { accounts: 4, shareOfIncome: 0.81 }, status: 'open', createdAt: iso(-3) },
  { id: randomUUID(), month: month(-2), userId: users[0]!.id, artist: artists[0]!, reason: 'many_accounts_one_address', details: { accounts: 6 }, status: 'cleared', createdAt: iso(-34) },
]

export const months: T.AdminMonth[] = [
  { month: month(0), closedAt: null, summary: null },
  { month: month(-1), closedAt: null, summary: { members: 97, heldCents: 640 } },
  { month: month(-2), closedAt: iso(-25), summary: { members: 94, distributedCents: 36_378, siteShareCents: 6392, transfers: 11, carriedForward: 3 } },
  { month: month(-3), closedAt: iso(-56), summary: { members: 88, distributedCents: 34_056, siteShareCents: 5984, transfers: 10, carriedForward: 4 } },
]

export const audit: T.AuditEntry[] = [
  { id: 4, actor: 'Ada Admin', actorUserId: users[2]!.id, action: 'takedown.remove', subjectType: 'track', subjectId: takenDown.id, details: { note: 'Notice complete and specific; track removed.' }, createdAt: iso(-6) },
  { id: 3, actor: 'system', actorUserId: null, action: 'payout.run', subjectType: 'month', subjectId: month(-2), details: { transfers: 11 }, createdAt: iso(-25) },
  { id: 2, actor: 'Ada Admin', actorUserId: users[2]!.id, action: 'flag.clear', subjectType: 'fraud_flag', subjectId: flags[2]!.id, details: {}, createdAt: iso(-30) },
  { id: 1, actor: 'system', actorUserId: null, action: 'payout.run', subjectType: 'month', subjectId: month(-3), details: { transfers: 10 }, createdAt: iso(-56) },
]

/** When each artist joined. Artists made through the mock are added when they are made. */
export const artistJoinedAt = new Map<string, string>([
  [artists[0]!.id, iso(-400)],
  [artists[1]!.id, '2026-07-20T09:30:00.000Z'],
  [artists[2]!.id, '2026-05-30T16:10:00.000Z'],
])
/** Artists an admin has reviewed (internal/moderation's artist_reviews). Harbour Lights is; the other two wait. */
export const artistReviews = new Map<string, { reviewedBy: string; note: string; at: string }>([[artists[0]!.id, { reviewedBy: users[2]!.id, note: '', at: iso(-390) }]])

export const adminPayouts: T.AdminPayout[] = [
  { id: randomUUID(), month: month(-1), amountCents: 14_230, status: 'pending', paidAt: null, artist: artists[0]!, needsReview: true, failureReason: null, stripeTransferId: null, createdAt: iso(-2) },
  { id: randomUUID(), month: month(-1), amountCents: 8120, status: 'pending', paidAt: null, artist: artists[1]!, needsReview: false, failureReason: null, stripeTransferId: null, createdAt: iso(0) },
  { id: randomUUID(), month: month(-2), amountCents: 12_660, status: 'paid', paidAt: iso(-25), artist: artists[0]!, needsReview: false, failureReason: null, stripeTransferId: 'tr_mock_0001', createdAt: iso(-25) },
  { id: randomUUID(), month: month(-2), amountCents: 2310, status: 'failed', paidAt: null, artist: artists[2]!, needsReview: false, failureReason: 'The payout account is restricted.', stripeTransferId: null, createdAt: iso(-25) },
]

/** Lyrics by track id. "Pluie Fine" has synced lines across the mock stream; "Small Hours" has plain ones. */
export const lyrics = new Map<string, T.LyricLine[]>()
{
  const step = Math.floor(STREAM_MS / 10)
  const pluie = tracks.find((t) => t.title === 'Pluie Fine')!
  // Marked the way Suno writes lyrics: [Section] labels, a [cue] and (backing vocals).
  const words = ['[Verse 1]', 'Rain on the window', 'Counting the drops', '', 'Fine rain, falling (falling)', 'Over the rooftops', 'Grey on the river', '', '[Chorus]', '[softly] Pluie fine', 'All through the night', 'Until the morning']
  let n = 0
  lyrics.set(
    pluie.id,
    words.map((text) => ({ text, timeMs: isSung({ text }) ? n++ * step + 500 : null })),
  )
  pluie.hasLyrics = true
  const small = tracks.find((t) => t.title === 'Small Hours')!
  lyrics.set(small.id, [{ text: 'Small hours, small lights', timeMs: null }, { text: 'Nobody else awake', timeMs: null }])
  small.hasLyrics = true
}

/** Favorites by user id, newest first. */
export const favorites = new Map<string, { trackId: string; at: string }[]>()
/** Thumbs up (1) and down (-1) by user id, then track id. */
export const ratings = new Map<string, Map<string, 1 | -1>>()
/** What the stations data page adds to the mock's own plays and thumbs, so it looks like a site in use. */
export const stationsDataBase = { members: 412, plays: 18_236, skips: 4_121, ratings: 963, tracksWithListeners: 37 }
/** Playlists, any owner. Items keep their rows when a track is hidden; lists leave those out. */
export type MockPlaylist = { id: string; userId: string; name: string; items: { id: string; trackId: string }[]; createdAt: string; updatedAt: string }
export const playlists: MockPlaylist[] = []
export const LIMITS = { favorites: 5000, playlists: 200, items: 1000 }
{
  // Morgan Member has a few of each; one favorite and one playlist item are the taken-down track,
  // which the lists leave out. Everyone else starts with none, for the empty states.
  const byTitle = (title: string) => tracks.find((t) => t.title === title)!.id
  const member = users[0]!.id
  favorites.set(member, ['Small Hours', 'Borrowed Chorus', 'Breakwater', 'Mile 40', 'Slipway'].map((t, i) => ({ trackId: byTitle(t), at: iso(-i - 1) })))
  const item = (title: string) => ({ id: randomUUID(), trackId: byTitle(title) })
  playlists.push(
    { id: 'p1000000-0000-4000-8000-000000000001', userId: member, name: 'Rainy day', items: ['Pluie Fine', 'Night Ferry', 'Borrowed Chorus', 'Mile 212', 'Lamp Room', 'Umbrella Song'].map(item), createdAt: iso(-20), updatedAt: iso(-2) },
    { id: 'p1000000-0000-4000-8000-000000000002', userId: member, name: 'Long drive', items: ['Mile 1', 'Last Exit'].map(item), createdAt: iso(-12), updatedAt: iso(-5) },
  )
}

/** Access codes an artist shares. `code` is stored without the dash, as the server keeps it. */
export type MockAccessCode = { id: string; artistId: string; code: string; label: string; maxUses: number; uses: number; accessDays: number; expiresAt: string; revokedAt: string | null; createdAt: string }
/** Access an artist gave: to an address (`email`), or to the account that redeemed a code (`userId`, `codeId`). */
export type MockAccessGrant = { id: string; artistId: string; email: string | null; userId: string | null; codeId: string | null; note: string; expiresAt: string; revokedAt: string | null; createdAt: string }
export const accessCodes: MockAccessCode[] = []
export const accessGrants: MockAccessGrant[] = []
/** Wrong codes tried, by user id: the times, for the hourly limit. */
export const accessAttempts = new Map<string, number[]>()
{
  // Harbour Lights made a code last autumn and revoked it, and gave one address access by hand.
  const hl = artists[0]!.id
  const old = { id: randomUUID(), artistId: hl, code: 'KQ7RWX3MPT', label: 'Kick subscribers, autumn', maxUses: 25, uses: 9, accessDays: 30, expiresAt: iso(-40), revokedAt: iso(-60), createdAt: iso(-90) }
  accessCodes.push(old)
  accessGrants.push({ id: randomUUID(), artistId: hl, email: 'crew-chief@mock.test', userId: null, codeId: null, note: 'YouTube member since 2024', expiresAt: iso(120), revokedAt: null, createdAt: iso(-12) })
}

// Upload limits and storage (internal/media/limits.go). The site settings are the Go defaults.
const MB = 1 << 20
export const SITE_LIMITS = { maxFileMb: 500, maxMinutes: 20, tracksPerDay: 10, storageBaseMb: 2048, storageMbPer1000Plays: 1024, storageMaxMb: 51200 }
/** Per-artist overrides an admin set; a missing field keeps the site setting. */
export const artistLimits = new Map<string, T.LimitsOverride>()
/** Counted plays by paying members, which raise the allowance. */
export const countedPlays = new Map<string, number>([[artists[0]!.id, 1450], [artists[1]!.id, 4200], [artists[2]!.id, 300]])
/** Bytes each track takes: its original (null: not measured yet) and its streaming copies. */
export const trackBytes = new Map<string, { original: number | null; streams: number }>()
/** When tracks were created through the mock, for the daily limit. Seeded tracks are older. */
export const trackCreatedAt = new Map<string, number>()
tracks.forEach((t, i) => {
  if (t.status === 'pending_upload') return
  const original = (48 + ((i * 17) % 40)) * MB + i * 4099
  trackBytes.set(t.id, { original: t.title === 'Signal Flags' ? null : original, streams: Math.round(original * 0.18) })
})

/** The allowance for a number of counted plays: the base plus a step per full 1,000, up to the most. */
export const earnedStorageMb = (plays: number) => {
  const { storageBaseMb: base, storageMbPer1000Plays: per, storageMaxMb: most } = SITE_LIMITS
  if (per <= 0 || plays < 1000) return base
  return Math.min(base + Math.floor(plays / 1000) * per, most)
}

/** Storage in use: originals of every track, streams while the track can be streamed. */
export const storageUsed = (artistId: string, exceptId?: string) => {
  let used = 0
  let unmeasured = 0
  for (const t of tracks) {
    if (t.artist.id !== artistId || t.id === exceptId) continue
    const b = trackBytes.get(t.id)
    if (!b) continue
    if (b.original === null) unmeasured++
    used += (b.original ?? 0) + (t.status === 'live' || t.status === 'held' ? b.streams : 0)
  }
  return { used, unmeasured }
}

export const limitsFor = (artistId: string) => {
  const o = artistLimits.get(artistId) ?? {}
  const storageSet = o.storageMb !== null && o.storageMb !== undefined
  return {
    maxFileBytes: (o.maxFileMb ?? SITE_LIMITS.maxFileMb) * MB,
    maxMinutes: o.maxMinutes ?? SITE_LIMITS.maxMinutes,
    tracksPerDay: o.tracksPerDay ?? SITE_LIMITS.tracksPerDay,
    storageBytes: (storageSet ? o.storageMb! : earnedStorageMb(countedPlays.get(artistId) ?? 0)) * MB,
    storageSet,
  }
}

/** New tracks since midnight UTC. */
export const tracksToday = (artistId: string) => {
  const midnight = new Date().setUTCHours(0, 0, 0, 0)
  return tracks.filter((t) => t.artist.id === artistId && (trackCreatedAt.get(t.id) ?? 0) >= midnight).length
}

export const uploadLimits = (artistId: string): T.UploadLimits => {
  const l = limitsFor(artistId)
  const { used, unmeasured } = storageUsed(artistId)
  const plays = countedPlays.get(artistId) ?? 0
  let nextStepPlays: number | null = null
  let nextStepBytes: number | null = null
  if (!l.storageSet && SITE_LIMITS.storageMbPer1000Plays > 0 && l.storageBytes < SITE_LIMITS.storageMaxMb * MB) {
    nextStepPlays = (Math.floor(plays / 1000) + 1) * 1000
    nextStepBytes = earnedStorageMb(nextStepPlays) * MB
  }
  return { ...l, tracksToday: tracksToday(artistId), usedBytes: used, unmeasured, countedPlays: plays, nextStepPlays, nextStepBytes }
}
