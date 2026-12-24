// A mock back end for development without the Go server: `npm run dev:mock`.
//
// It is a Vite dev-server middleware, loaded only by vite.config.ts when VITE_MOCK=1 and the
// command is `serve`. Nothing under mock/ is imported by src/, so none of it can reach the
// production bundle. It follows docs/api.md closely enough to click through every screen,
// including the CSRF header check, cookie sessions, emailed links, fresh confirmation, upload
// links, encrypted HLS with a token on every request, heartbeats and token rotation.
//
// "Emails" are not sent: every link is printed in the terminal and listed at /api/_mock/outbox.
// Sign in as member@, artist@, admin@, pastdue@ or visitor@mock.test, or any other address
// for a brand-new account. twitch@mock.test has no membership but subscribes to artists on Twitch;
// oldtwitch@mock.test linked Twitch before subscriber access, so it is asked to link it again.
// patron@mock.test has no membership but pledges to artists on Patreon; oldpatron@mock.test's Patreon
// link has lost its permission to read memberships, so it is asked to link it again.
// member@mock.test has a few favorites and two playlists; the others start with none.
// artist@mock.test (Harbour Lights) has a revoked code and one address granted on its Access page.
import { randomBytes, randomUUID } from 'node:crypto'
import type { IncomingMessage, ServerResponse } from 'node:http'
import type { Plugin } from 'vite'
import type * as T from '../src/api/types.ts'
import { formatBytes } from '../src/lib/limits.ts'
import { cleanISRC, cleanUPC } from '../src/lib/identifiers.ts'
import { isSung, isSynced, parseTagLyrics } from '../src/lib/lyrics.ts'
import { PLATFORM_NAMES, platformOf } from '../src/lib/platforms.ts'
import { foldText, searchable } from '../src/lib/search.ts'
import * as db from './data.ts'
import { artColor, artSvg, encryptedSegment, withArtworkColors, playlist, previewWav, SEGMENT_COUNT, solidPng, STREAM_MS, trackKey } from './media.ts'

type Sess = { id: string; userId: string; device: string; createdAt: string; lastUsedAt: string; freshUntil: number }
type MailLink = { token: string; to: string; purpose: T.LinkPurpose; next: string; userId?: string; sessionId?: string; changeId?: string; signupId?: string; code?: string; used: boolean; at: string }

// First sign-ins with a provider wait here, keyed by the browser's mock_signup cookie, until the address is confirmed.
type PendingSignup = T.PendingSignup & { id: string; next: string }
// The app's callback scheme in the mock (APP_AUTH_CALLBACK_SCHEME on a real server).
const APP_SCHEME = 'com.example.radio'
const signups = new Map<string, PendingSignup>()
const signupOf = (req: IncomingMessage) => signups.get(/(?:^|;\s*)mock_signup=([^;]+)/.exec(req.headers.cookie ?? '')?.[1] ?? '')
const providerNameOf: Record<T.OAuthProvider, string> = { google: 'Google', discord: 'Discord', apple: 'Apple', twitch: 'Twitch' }
type Play = { id: string; userId: string; trackId: string; tokens: Map<string, number>; beats: number; ended: boolean }

const sessions = new Map<string, Sess>()
const outbox: MailLink[] = []
const plays = new Map<string, Play>()
// head: the start of an uploaded track, where its tags are, for the lyrics in them.
const uploads = new Map<string, { kind: 'track' | 'artwork' | 'image'; id: string; size: number; received: number; head?: Buffer }>()
const emailChanges = new Map<string, { userId: string; newEmail: string; old: boolean; new: boolean }>()
// Counters the browser tests read from /api/_mock/state.
const stats = { heartbeats: [] as { sessionId: string; positionMs: number; segment: number; at: number }[], ended: [] as string[], mediaOk: 0, mediaDenied: 0, tokensIssued: 0, csrfRejected: 0, uploadsBytes: 0, trackLinks: 0, grants: 0, lastUpload: null as null | { kind: string; contentType: string; size: number; head: string } }

class HttpError extends Error {
  constructor(readonly status: number, readonly code: string, message: string) {
    super(message)
  }
}
const fail = (status: number, code: string, message: string): never => {
  throw new HttpError(status, code, message)
}

const cookieOf = (req: IncomingMessage) => /(?:^|;\s*)radio_session=([^;]+)/.exec(req.headers.cookie ?? '')?.[1]
const sessionOf = (req: IncomingMessage) => {
  const s = sessions.get(cookieOf(req) ?? '')
  if (s) s.lastUsedAt = new Date().toISOString()
  return s
}
const userOf = (req: IncomingMessage) => db.users.find((u) => u.id === sessionOf(req)?.userId) ?? null
const need = (req: IncomingMessage) => userOf(req) ?? fail(401, 'unauthenticated', 'Sign in to continue.')
const needArtist = (req: IncomingMessage) => {
  const u = need(req)
  if (!u.artistId) fail(403, 'forbidden', 'This is for artists.')
  return { user: u, artistId: u.artistId!, card: db.artists.find((a) => a.id === u.artistId)! }
}
const needAdmin = (req: IncomingMessage) => {
  const u = need(req)
  if (!u.isAdmin) fail(403, 'forbidden', 'This is for administrators.')
  return u
}
const needFresh = (req: IncomingMessage) => {
  need(req)
  if ((sessionOf(req)?.freshUntil ?? 0) < Date.now()) fail(403, 'confirmation_required', 'Confirm this action through the link we email you.')
}
const me = (req: IncomingMessage): T.Me => {
  const u = userOf(req)
  const s = sessionOf(req)
  if (!u || !s) return { user: null }
  return { user: db.publicUser(u, s.freshUntil > Date.now() ? new Date(s.freshUntil).toISOString() : null) }
}

const list = <I>(items: I[], url: URL): T.List<I> => {
  const limit = Math.min(Number(url.searchParams.get('limit')) || 50, 200)
  const start = Number(url.searchParams.get('cursor')) || 0
  return { items: items.slice(start, start + limit), next: start + limit < items.length ? String(start + limit) : '' }
}

const readBody = (req: IncomingMessage) =>
  new Promise<Buffer>((resolve, reject) => {
    const chunks: Buffer[] = []
    req.on('data', (c: Buffer) => chunks.push(c))
    req.on('end', () => resolve(Buffer.concat(chunks)))
    req.on('error', reject)
  })

function signIn(res: ServerResponse, userId: string, device: string): Sess {
  const s: Sess = { id: randomBytes(18).toString('hex'), userId, device, createdAt: new Date().toISOString(), lastUsedAt: new Date().toISOString(), freshUntil: 0 }
  sessions.set(s.id, s)
  res.setHeader('Set-Cookie', `radio_session=${s.id}; Path=/; HttpOnly; SameSite=Lax`)
  return s
}

const deviceOf = (req: IncomingMessage) => {
  const ua = req.headers['user-agent'] ?? ''
  const browser = /Firefox/.test(ua) ? 'Firefox' : /Edg\//.test(ua) ? 'Edge' : /Chrome/.test(ua) ? 'Chrome' : /Safari/.test(ua) ? 'Safari' : 'Browser'
  const os = /Windows/.test(ua) ? 'Windows' : /Mac OS/.test(ua) ? 'macOS' : /Android/.test(ua) ? 'Android' : /Linux/.test(ua) ? 'Linux' : 'unknown system'
  return `${browser} on ${os}`
}

function mail(link: Omit<MailLink, 'token' | 'used' | 'at'>, origin: string): MailLink {
  const m: MailLink = { ...link, token: randomBytes(16).toString('hex'), used: false, at: new Date().toISOString() }
  outbox.unshift(m)
  console.log(`\n  [mock mail] to ${m.to} (${m.purpose}): ${origin}/auth/link?token=${m.token}\n`)
  return m
}

const findUser = (email: string) => db.users.find((u) => u.email.toLowerCase() === email.toLowerCase())
const createUser = (email: string, displayName = ''): db.MockUser => {
  const u: db.MockUser = { id: randomUUID(), email, displayName, isAdmin: false, artistId: null, membership: null, identities: [{ provider: 'email', linkedAt: new Date().toISOString() }] }
  db.users.push(u)
  return u
}

const page = (title: string, body: string) =>
  `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>${title}</title><style>body{font:16px/1.5 system-ui;max-width:640px;margin:48px auto;padding:0 16px}a.b,button{display:inline-block;margin:6px 8px 6px 0;padding:10px 18px;border-radius:8px;border:1px solid #888;background:#f4f4f4;color:#111;text-decoration:none;font:inherit;cursor:pointer}code{background:#eee;padding:2px 6px;border-radius:4px}li{margin:10px 0}</style><h1>${title}</h1><p><em>Mock page. In production this is the payment provider or your mailbox.</em></p>${body}`

const lyricsOf = (trackId: string): T.Lyrics => {
  const lines = db.lyrics.get(trackId) ?? fail(404, 'not_found', 'This track has no lyrics.')
  return { lines, synced: isSynced(lines) }
}
const ownTrack = (artistId: string, id: string) => db.tracks.find((t) => t.id === id && t.artist.id === artistId) ?? fail(404, 'not_found', 'Track not found.')
const ownRelease = (artistId: string, id: string) => db.releases.find((r) => r.id === id && r.artist.id === artistId) ?? fail(404, 'not_found', 'Release not found.')

function uploadLink(origin: string, kind: 'track' | 'artwork' | 'image', id: string, body: { contentType?: string; sizeBytes?: number }): T.ImageUploadLink {
  if (!body.contentType || !body.sizeBytes) fail(422, 'invalid', 'contentType and sizeBytes are required.')
  const key = randomBytes(12).toString('hex')
  uploads.set(key, { kind, id, size: body.sizeBytes!, received: -1 })
  return { uploadUrl: `${origin}/api/_mock/upload/${key}`, method: 'PUT', headers: { 'Content-Type': body.contentType!, 'x-amz-meta-kind': kind }, expiresAt: new Date(Date.now() + 15 * 60_000).toISOString(), key }
}
const uploaded = (key: unknown, kind: string, id: string) => {
  const u = uploads.get(String(key))
  if (!u || u.kind !== kind || u.id !== id || u.received < 0) fail(409, 'conflict', 'Nothing has been uploaded for this link.')
}

type Ctx = { req: IncomingMessage; res: ServerResponse; url: URL; body: Record<string, unknown>; origin: string }
type Handler = (c: Ctx, ...params: string[]) => unknown | Promise<unknown>
const routes: [string, RegExp, Handler][] = []
const on = (method: string, path: string, h: Handler) => routes.push([method, new RegExp('^' + path.replace(/\{[a-z]+\}/gi, '([^/]+)') + '$'), h])
const send = (status: number, value?: unknown) => ({ __status: status, value })

// Site, sign-in and accounts
on('GET', '/api/site', () => db.site)
on('GET', '/api/me', (c) => me(c.req))
on('POST', '/api/auth/email/start', (c) => {
  const email = String(c.body.email ?? '').trim()
  if (!/^\S+@\S+\.\S+$/.test(email)) fail(422, 'invalid', 'That is not an email address.')
  if (email.startsWith('ratelimit')) fail(429, 'rate_limited', 'Too many requests.')
  mail({ to: email, purpose: 'sign_in', next: String(c.body.next ?? '/browse') }, c.origin)
  return send(202)
})
on('POST', '/api/auth/email/finish', (c) => {
  const m = outbox.find((x) => x.token === c.body.token)
  if (!m || m.used || Date.now() - Date.parse(m.at) > 15 * 60_000) return fail(422, 'invalid', 'This link is unknown, used or expired.')
  m.used = true
  if (m.purpose === 'sign_in') {
    const u = findUser(m.to) ?? createUser(m.to)
    signIn(c.res, u.id, deviceOf(c.req))
    return { me: { user: db.publicUser(u, null) }, purpose: m.purpose, next: m.next } satisfies T.LinkResult
  }
  if (m.purpose === 'sign_up') {
    const p = signupOf(c.req)
    if (!p || p.id !== m.signupId) {
      m.used = false
      return fail(422, 'invalid', 'Open this link in the browser where you started creating your account.')
    }
    if (findUser(m.to)) return fail(409, 'conflict', 'That email address already has an account.')
    const u = createUser(m.to, p.name)
    u.identities.push({ provider: p.provider, linkedAt: new Date().toISOString() })
    signups.delete(p.id)
    signIn(c.res, u.id, deviceOf(c.req))
    return { me: { user: db.publicUser(u, null) }, purpose: m.purpose, next: m.next } satisfies T.LinkResult
  }
  if (m.purpose === 'confirm') {
    const s = sessions.get(m.sessionId ?? '')
    if (s) s.freshUntil = Date.now() + 5 * 60_000
    return { me: me(c.req), purpose: m.purpose, next: m.next } satisfies T.LinkResult
  }
  const ch = emailChanges.get(m.changeId ?? '') ?? fail(422, 'invalid', 'This change is no longer pending.')
  ch[m.purpose === 'email_change_old' ? 'old' : 'new'] = true
  const done = ch.old && ch.new
  if (done) {
    const u = db.users.find((x) => x.id === ch.userId)
    if (u) u.email = ch.newEmail
  }
  return { me: me(c.req), purpose: m.purpose, next: '/account', pending: !done } satisfies T.LinkResult
})
on('POST', '/api/auth/logout', (c) => {
  sessions.delete(cookieOf(c.req) ?? '')
  c.res.setHeader('Set-Cookie', 'radio_session=; Path=/; Max-Age=0')
  return send(204)
})
on('POST', '/api/auth/confirm/start', (c) => {
  const u = need(c.req)
  mail({ to: u.email, purpose: 'confirm', next: String(c.body.next ?? '/account'), sessionId: sessionOf(c.req)!.id }, c.origin)
  return send(202)
})
on('GET', '/api/auth/signup', (c) => {
  const p = signupOf(c.req) ?? fail(404, 'not_found', 'There is no sign-up in progress in this browser.')
  return { provider: p.provider, email: p.email, name: p.name, ...(p.app ? { app: true } : {}) } satisfies T.PendingSignup
})
// The app finishes a sign-up at another address with the emailed code; it gets a one-time code back.
on('POST', '/api/auth/signup/code', (c) => {
  const p = signupOf(c.req)
  if (!p?.app) return fail(404, 'not_found', 'There is no sign-up in progress in this browser.')
  const email = String(c.body.email ?? '').trim().toLowerCase()
  const m = outbox.find((x) => x.to === email && x.purpose === 'sign_up' && x.signupId === p.id && !x.used)
  if (!m || m.code !== String(c.body.code ?? '')) return fail(422, 'invalid', 'That code is wrong or has expired. Check the latest email, or ask for a new code.')
  m.used = true
  const u = createUser(email, p.name)
  u.identities.push({ provider: p.provider, linkedAt: new Date().toISOString() })
  signups.delete(p.id)
  return { appRedirect: `${APP_SCHEME}://auth/callback?code=${randomBytes(16).toString('hex')}` } satisfies T.AppRedirect
})
on('POST', '/api/auth/signup', (c) => {
  const p = signupOf(c.req) ?? fail(404, 'not_found', 'There is no sign-up in progress in this browser.')
  const email = String(c.body.email ?? '').trim().toLowerCase()
  if (!/^\S+@\S+\.\S+$/.test(email)) fail(422, 'invalid', 'Enter a valid email address.')
  if (email === p.email.toLowerCase()) {
    const u = createUser(p.email, p.name)
    u.identities.push({ provider: p.provider, linkedAt: new Date().toISOString() })
    signups.delete(p.id)
    if (p.app) return { appRedirect: `${APP_SCHEME}://auth/callback?code=${randomBytes(16).toString('hex')}` } satisfies T.AppRedirect
    signIn(c.res, u.id, deviceOf(c.req))
    return { me: { user: db.publicUser(u, null) }, purpose: 'sign_up', next: p.next } satisfies T.LinkResult
  }
  if (findUser(email)) fail(409, 'conflict', `That email address already has an account. Log in with it, then link ${providerNameOf[p.provider]} from your account settings.`)
  if (p.app) {
    mail({ to: email, purpose: 'sign_up', next: p.next, signupId: p.id, code: String(100000 + Math.floor(Math.random() * 900000)) }, c.origin)
    return send(202, { sentTo: email, code: true })
  }
  mail({ to: email, purpose: 'sign_up', next: p.next, signupId: p.id }, c.origin)
  return send(202, { sentTo: email })
})
on('GET', '/api/auth/oauth/{provider}/start', (c, provider) => {
  // Patreon is only ever linked, never a way to sign in.
  if (provider === 'patreon' && !c.url.searchParams.get('link')) return fail(404, 'not_found', 'Not found.')
  if (provider !== 'google' && provider !== 'discord' && provider !== 'apple' && provider !== 'twitch' && provider !== 'patreon') return fail(404, 'not_found', 'Not configured.')
  const app = c.url.searchParams.get('app') === '1'
  const next = c.url.searchParams.get('next') || '/browse'
  const go = (to: string) => {
    c.res.statusCode = 302
    c.res.setHeader('Location', to)
    c.res.end()
    return send(0)
  }
  if (c.url.searchParams.get('fail')) return go(`/auth/error?code=${c.url.searchParams.get('fail')}`)
  if (c.url.searchParams.get('link')) {
    const u = userOf(c.req)
    if (!u) return go('/auth/error?code=unauthenticated')
    const already = u.identities.some((i) => i.provider === provider)
    // Linking Twitch or Patreon again grants the permissions a link lacks.
    if (already && provider !== 'twitch' && provider !== 'patreon') return go('/auth/error?code=conflict')
    if (!already) u.identities.push({ provider, linkedAt: new Date().toISOString() })
    if (provider === 'twitch') {
      u.twitchScopes = true
      u.twitchSubs ??= []
      u.twitchCheckedAt = new Date().toISOString()
    }
    if (provider === 'patreon') {
      u.patreonScopes = true
      u.patreonPledges ??= []
      u.patreonCheckedAt = new Date().toISOString()
    }
    return go(next)
  }
  if (provider === 'patreon') return fail(404, 'not_found', 'Not found.')
  // The mock's provider account for each service is "<provider>.person@mock.test".
  const email = `${provider}.person@mock.test`
  // Twitch signs in to the account it was linked to most recently.
  const linkedAt = (u: db.MockUser) => u.identities.find((i) => i.provider === provider)?.linkedAt ?? ''
  const linked = db.users
    .filter((u) => u.identities.some((i) => i.provider === provider) && (provider === 'twitch' || u.email === email))
    .sort((a, b) => linkedAt(b).localeCompare(linkedAt(a)))[0]
  if (linked) {
    if (app) return go(`${APP_SCHEME}://auth/callback?code=${randomBytes(16).toString('hex')}`)
    signIn(c.res, linked.id, deviceOf(c.req))
    return go(next)
  }
  // Twitch only signs in to accounts it was linked to.
  if (provider === 'twitch') return go('/auth/error?code=not_linked')
  const existing = findUser(email)
  if (existing) {
    existing.identities.push({ provider, linkedAt: new Date().toISOString() })
    if (app) return go(`${APP_SCHEME}://auth/callback?code=${randomBytes(16).toString('hex')}`)
    signIn(c.res, existing.id, deviceOf(c.req))
    return go(next)
  }
  // A new account: nothing is created until the address is confirmed on /auth/welcome.
  const id = randomUUID()
  signups.set(id, { id, provider, email, name: `${providerNameOf[provider]} Person`, next, ...(app ? { app: true } : {}) })
  c.res.setHeader('Set-Cookie', `mock_signup=${id}; Path=/api/auth; HttpOnly; SameSite=Lax`)
  return go('/auth/welcome')
})
on('PATCH', '/api/me', (c) => {
  const u = need(c.req)
  if (typeof c.body.displayName === 'string') {
    if (!c.body.displayName.trim()) fail(422, 'invalid', 'The display name cannot be empty.')
    u.displayName = c.body.displayName.trim()
  }
  return me(c.req)
})
on('DELETE', '/api/me', (c) => {
  needFresh(c.req)
  const u = need(c.req)
  db.users.splice(db.users.indexOf(u), 1)
  db.favorites.delete(u.id)
  db.ratings.delete(u.id)
  for (let i = db.playlists.length - 1; i >= 0; i--) if (db.playlists[i]!.userId === u.id) db.playlists.splice(i, 1)
  for (const [k, s] of sessions) if (s.userId === u.id) sessions.delete(k)
  return send(204)
})
on('POST', '/api/me/email', (c) => {
  needFresh(c.req)
  const u = need(c.req)
  const newEmail = String(c.body.newEmail ?? '').trim()
  if (!/^\S+@\S+\.\S+$/.test(newEmail)) fail(422, 'invalid', 'That is not an email address.')
  if (findUser(newEmail)) fail(409, 'conflict', 'That address cannot be used.')
  const changeId = randomUUID()
  emailChanges.set(changeId, { userId: u.id, newEmail, old: false, new: false })
  mail({ to: u.email, purpose: 'email_change_old', next: '/account', changeId }, c.origin)
  mail({ to: newEmail, purpose: 'email_change_new', next: '/account', changeId }, c.origin)
  return send(202)
})
on('GET', '/api/me/identities', (c) => ({ items: need(c.req).identities }))
on('DELETE', '/api/me/identities/{provider}', (c, provider) => {
  const u = need(c.req)
  if (!u.identities.some((i) => i.provider === provider)) fail(404, 'not_found', 'Not linked.')
  // Patreon is not a way to sign in, so it can always be removed, and it does not count towards the last one.
  if (provider !== 'patreon' && u.identities.filter((i) => i.provider !== 'patreon').length <= 1) fail(409, 'conflict', 'The last sign-in method cannot be removed.')
  u.identities = u.identities.filter((i) => i.provider !== provider)
  if (provider === 'twitch') {
    // Unlinking Twitch drops its permissions and turns the artist's subscriber access off.
    u.twitchScopes = false
    if (u.artistId) db.profileOf(u.artistId)
  }
  if (provider === 'patreon') {
    // Likewise for Patreon and the artist's patron access.
    u.patreonScopes = false
    if (u.artistId) db.profileOf(u.artistId)
  }
  return send(204)
})
on('GET', '/api/me/sessions', (c) => {
  const u = need(c.req)
  const cur = cookieOf(c.req)
  const real = [...sessions.values()].filter((s) => s.userId === u.id).map((s): T.Session => ({ id: s.id.slice(0, 12), device: s.device, createdAt: s.createdAt, lastUsedAt: s.lastUsedAt, current: s.id === cur }))
  return { items: real }
})
on('DELETE', '/api/me/sessions/{id}', (c, id) => {
  const u = need(c.req)
  const s = [...sessions.values()].find((x) => x.userId === u.id && x.id.startsWith(id))
  if (!s) return fail(404, 'not_found', 'Session not found.')
  sessions.delete(s.id)
  return send(204)
})
on('POST', '/api/artist', (c) => {
  const u = need(c.req)
  const name = String(c.body.name ?? '').trim()
  const slug = String(c.body.slug ?? '')
  if (!name || !/^[a-z0-9]+(-[a-z0-9]+)*$/.test(slug) || c.body.acceptTerms !== true) fail(422, 'invalid', 'Name, page address and acceptance of the terms are required.')
  if (u.artistId || db.artists.some((a) => a.slug === slug)) fail(409, 'conflict', 'That page address is taken.')
  const card: T.ArtistCard = { id: randomUUID(), slug, name, imageUrl: null }
  db.artists.push(card)
  const p: T.ArtistProfile = { ...card, bio: '', links: [], termsAcceptedAt: new Date().toISOString(), stripeConnected: false, payoutsEnabled: false, payoutsPaused: false, twitchLinked: false, twitchTier: null, patreonLinked: false, patreonMinCents: null }
  db.profiles.set(card.id, p)
  db.artistJoinedAt.set(card.id, new Date().toISOString())
  u.artistId = card.id
  return db.profileOf(card.id)
})
on('GET', '/api/artist', (c) => db.profileOf(needArtist(c.req).artistId))
on('PATCH', '/api/artist', (c) => {
  const { artistId, card } = needArtist(c.req)
  const p = db.profileOf(artistId)!
  if ('twitchTier' in c.body) {
    const tier = c.body.twitchTier
    if (tier !== null && tier !== 1 && tier !== 2 && tier !== 3) fail(422, 'invalid', 'twitchTier must be 1, 2, 3 or null.')
    if (tier !== null && !p.twitchLinked) fail(409, 'conflict', 'Link a Twitch account first.')
  }
  if ('patreonMinCents' in c.body) {
    const min = c.body.patreonMinCents
    if (min !== null && (typeof min !== 'number' || !Number.isInteger(min) || min < 1)) fail(422, 'invalid', 'patreonMinCents must be a whole number of cents, 1 or more, or null.')
    if (min !== null && (!p.patreonLinked || !db.patreonPages.has(artistId))) fail(409, 'conflict', 'Link a Patreon account with a creator page first.')
  }
  const links = 'links' in c.body ? linksOf(c.body.links) : undefined
  if (typeof c.body.name === 'string') p.name = card.name = c.body.name
  if (typeof c.body.bio === 'string') p.bio = c.body.bio
  if (links) p.links = links
  if ('twitchTier' in c.body) p.twitchTier = c.body.twitchTier as T.TwitchTier | null
  if ('patreonMinCents' in c.body) p.patreonMinCents = c.body.patreonMinCents as number | null
  return p
})
/** The artist's own Twitch channel, as Twitch would answer for the account linked to theirs. */
on('GET', '/api/artist/twitch/channel', (c) => {
  const { user, card } = needArtist(c.req)
  if (!user.twitchScopes || !user.identities.some((i) => i.provider === 'twitch')) fail(409, 'conflict', 'Link Twitch again to let us read your channel.')
  const login = card.slug === 'harbour-lights' ? 'harbourlights' : card.slug.replace(/-/g, '_')
  return { login, displayName: card.name.replace(/\s+/g, ''), url: `https://www.twitch.tv/${login}` } satisfies T.TwitchChannel
})
on('GET', '/api/artist/patreon/tiers', (c) => {
  const { artistId } = needArtist(c.req)
  const page = db.profileOf(artistId)?.patreonLinked ? db.patreonPages.get(artistId) : undefined
  if (!page) fail(409, 'conflict', 'Patreon is not linked, or the linked account has no creator page.')
  return { items: page }
})
on('GET', '/api/me/patreon/memberships', (c) => db.patreonMemberships(need(c.req)))
on('POST', '/api/me/patreon/memberships/refresh', (c) => {
  const u = need(c.req)
  if (!u.patreonScopes || !u.identities.some((i) => i.provider === 'patreon')) fail(409, 'conflict', 'Link Patreon again to allow membership checks.')
  u.patreonCheckedAt = new Date().toISOString()
  return db.patreonMemberships(u)
})
on('GET', '/api/me/twitch/subscriptions', (c) => db.twitchSubscriptions(need(c.req)))
on('POST', '/api/me/twitch/subscriptions/refresh', (c) => {
  const u = need(c.req)
  if (!u.twitchScopes || !u.identities.some((i) => i.provider === 'twitch')) fail(409, 'conflict', 'Link Twitch again to allow subscription checks.')
  u.twitchCheckedAt = new Date().toISOString()
  return db.twitchSubscriptions(u)
})
on('GET', '/api/admin/audit', (c) => (needAdmin(c.req), list(db.audit, c.url)))

// Catalog
on('GET', '/api/artists', (c) => {
  const q = (c.url.searchParams.get('q') ?? '').toLowerCase()
  return list(db.artists.filter((a) => a.name.toLowerCase().includes(q)), c.url)
})
on('GET', '/api/artists/{slug}', (_c, slug) => {
  const a = db.artists.find((x) => x.slug === slug) ?? fail(404, 'not_found', 'Artist not found.')
  const p = db.profiles.get(a.id)!
  const page = {
    ...a,
    bio: p.bio,
    links: db.withPlatforms(p.links),
    releases: publicReleases().filter((r) => r.artist.id === a.id),
    tracks: db.tracks.filter((t) => t.artist.id === a.id && !t.releaseId && t.status === 'live'),
    genres: [] as string[],
    upcoming: db.releases
      .filter((r) => r.artist.id === a.id && db.scheduled(r))
      .sort((x, y) => x.publishAt!.localeCompare(y.publishAt!) || x.id.localeCompare(y.id))
      .slice(0, 10)
      .map((r) => ({ id: r.id, title: r.title, kind: r.kind, artworkUrl: r.artworkUrl, publishAt: r.publishAt! })),
  } satisfies T.ArtistPage
  page.genres = artistGenres(page.releases)
  return page
})
on('GET', '/api/releases/{id}', (_c, id) => db.releaseWithTracks(db.releases.find((r) => r.id === id && !db.scheduled(r)) ?? fail(404, 'not_found', 'Release not found.'), false))
on('GET', '/api/tracks/{id}', (_c, id) => db.tracks.find((t) => t.id === id && db.publicTrack(t)) ?? fail(404, 'not_found', 'Track not found.'))
on('GET', '/api/tracks/{id}/lyrics', (_c, id) => {
  const t = db.tracks.find((x) => x.id === id && db.publicTrack(x)) ?? fail(404, 'not_found', 'Track not found.')
  return lyricsOf(t.id)
})
/** Releases the public can see: those with a live track that are not scheduled, newest out first. */
const publicReleases = () =>
  db.releases
    .filter((r) => !db.scheduled(r))
    .sort((a, b) => db.outAt(b).localeCompare(db.outAt(a)))
    .map((r) => db.releaseWithTracks(r, false))
    .filter((r) => r.tracks.length)
on('GET', '/api/browse/recent', (c) => {
  const genre = c.url.searchParams.get('genre') ?? ''
  if (genre && !db.genres.some((g) => g.id === genre)) fail(422, 'invalid', 'Unknown genre.')
  return list(
    publicReleases().filter((r) => !genre || r.genres.includes(genre)),
    c.url,
  )
})
on('GET', '/api/genres', () => {
  const shown = publicReleases()
  return { items: db.genres.map((g) => ({ ...g, releases: shown.filter((r) => r.genres.includes(g.id)).length })) }
})
/** Genre ids of an artist's releases, most used first, ties in list order (as the server does). */
const artistGenres = (releases: T.Release[]) => {
  const n = new Map<string, number>()
  for (const r of releases) for (const g of r.genres) n.set(g, (n.get(g) ?? 0) + 1)
  const order = (id: string) => db.genres.findIndex((g) => g.id === id)
  return [...n.keys()].sort((a, b) => n.get(b)! - n.get(a)! || order(a) - order(b))
}
/** Whether `a` becomes `b` by changing, adding or removing at most one character. */
const oneEdit = (a: string, b: string) => {
  if (a === b) return true
  if (Math.abs(a.length - b.length) > 1) return false
  let i = 0
  while (i < a.length && i < b.length && a[i] === b[i]) i++
  const rest = (x: string, y: string) => x.slice(i + (a.length >= b.length ? 1 : 0)) === y.slice(i + (b.length >= a.length ? 1 : 0))
  return rest(a, b)
}
/**
 * How well `text` matches the folded query, higher is better, or 0 for no match: the whole text, its
 * start, anywhere in it, or (for queries of 4 or more letters) a word one typo away.
 */
const matchScore = (q: string, text: string) => {
  const t = foldText(text)
  if (t === q) return 4
  if (t.startsWith(q)) return 3
  if (t.includes(q)) return 2
  if (q.length >= 4 && t.split(' ').some((w) => oneEdit(q, w))) return 1
  return 0
}
const best = <I>(items: I[], q: string, textOf: (i: I) => string, max: number) =>
  items
    .map((item) => ({ item, score: matchScore(q, textOf(item)) }))
    .filter((x) => x.score > 0)
    .sort((a, b) => b.score - a.score)
    .slice(0, max)
    .map((x) => x.item)
on('GET', '/api/search', (c) => {
  const raw = c.url.searchParams.get('q') ?? ''
  if (!searchable(raw)) return { artists: [], releases: [], tracks: [] } satisfies T.SearchResults
  const q = foldText(raw)
  return {
    artists: best(db.artists, q, (a) => a.name, 8),
    releases: best(publicReleases(), q, (r) => r.title, 8),
    tracks: best(db.tracks.filter(db.publicTrack), q, (t) => t.title, 20),
  } satisfies T.SearchResults
})
/** A release's `publishAt` from a request body: RFC 3339, in the future, within a year, kept to the minute. */
const publishTime = (v: unknown): string => {
  const ms = typeof v === 'string' && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})$/.test(v) ? Date.parse(v) : NaN
  if (Number.isNaN(ms)) fail(422, 'invalid', 'publishAt must be a date and time like 2027-03-14T18:00:00Z.')
  if (ms <= Date.now()) fail(422, 'invalid', 'Choose a time in the future to schedule the release.')
  if (ms > Date.now() + 366 * 86_400_000) fail(422, 'invalid', 'A release can be scheduled at most a year ahead.')
  return new Date(ms - (ms % 60_000)).toISOString().replace('.000Z', 'Z')
}
/** A release's `genres` from a request body: undefined when absent; known ids, each once, in order. */
const releaseGenres = (body: Record<string, unknown>): string[] | undefined => {
  if (!('genres' in body)) return undefined
  const v = body.genres
  if (!Array.isArray(v) || v.some((g) => typeof g !== 'string' || !db.genres.some((x) => x.id === g))) fail(422, 'invalid', 'Choose genres from the list.')
  const out = [...new Set(v as string[])]
  if (out.length > 3) fail(422, 'invalid', 'Choose at most three genres.')
  return out
}
/**
 * Profile links from a request body, checked as the server does: at most 10, http or https, an
 * address of at most 500 characters and a label of at most 40. A known platform's empty label is
 * saved as its name; a website needs one. `platform` is ignored and worked out on read.
 */
const linksOf = (v: unknown): T.ProfileLink[] => {
  if (!Array.isArray(v)) fail(422, 'invalid', 'links must be a list.')
  const items = v as unknown[]
  if (items.length > 10) fail(422, 'invalid', 'A page can have at most 10 links.')
  return db.withPlatforms(
    items.map((raw) => {
      const l = (raw ?? {}) as Record<string, unknown>
      const url = String(l.url ?? '').trim()
      let label = String(l.label ?? '').trim()
      if (!/^https?:\/\/[^/\s]+/i.test(url) || url.length > 500) fail(422, 'invalid', 'Each link needs an http or https address of at most 500 characters.')
      if ([...label].length > 40) fail(422, 'invalid', 'Each link label can be at most 40 characters.')
      const platform = platformOf(url)
      if (!label && platform === 'website') fail(422, 'invalid', 'A link to a website needs a label.')
      if (!label) label = PLATFORM_NAMES[platform]
      return { label, url }
    }),
  )
}

/** A release's `twitchTier` from a request body: undefined when absent, null for the artist's default. */
const releaseTier = (body: Record<string, unknown>): T.Release['twitchTier'] | undefined => {
  if (!('twitchTier' in body)) return undefined
  const v = body.twitchTier
  if (v !== null && v !== 0 && v !== 1 && v !== 2 && v !== 3) fail(422, 'invalid', 'twitchTier must be 0, 1, 2, 3 or null.')
  return v as T.Release['twitchTier']
}
/** A release's `patreonMinCents` from a request body: undefined when absent, null for the artist's rule. */
const releaseMin = (body: Record<string, unknown>): number | null | undefined => {
  if (!('patreonMinCents' in body)) return undefined
  const v = body.patreonMinCents
  if (v !== null && (typeof v !== 'number' || !Number.isInteger(v) || v < 0)) fail(422, 'invalid', 'patreonMinCents must be a whole number of cents or null.')
  return v as number | null
}
/** `upc` from a body, as internal/catalog checks it: undefined when absent, null to clear it. */
function releaseUpc(body: Record<string, unknown>): string | null | undefined {
  if (!('upc' in body)) return undefined
  const v = body.upc
  if (v === null || (typeof v === 'string' && !v.replace(/[-\s]/g, ''))) return null
  const c = cleanUPC(typeof v === 'string' ? v : '')
  if (c.ok) return c.value
  return fail(422, 'invalid', c.problem === 'format' ? "upc must be the 12 or 13 digits of the release's barcode." : "That upc's check digit is wrong: look at the number under the barcode again.")
}
/** `isrc` from a body: undefined when absent, null to clear it; 409 when another track has it. */
function trackIsrc(body: Record<string, unknown>, trackId: string): string | null | undefined {
  if (!('isrc' in body)) return undefined
  const v = body.isrc
  if (v === null || (typeof v === 'string' && !v.replace(/[-\s]/g, ''))) return null
  const c = cleanISRC(typeof v === 'string' ? v : '')
  if (!c.ok) return fail(422, 'invalid', 'isrc must look like CC-XXX-YY-NNNNN: a two-letter country code, three letters or digits, then seven digits.')
  if (db.tracks.some((t) => t.id !== trackId && t.isrc === c.value)) fail(409, 'conflict', 'Another track on the site already has that ISRC. Each recording has its own.')
  return c.value
}
on('GET', '/api/artist/releases', (c) => {
  const { artistId } = needArtist(c.req)
  return list(db.releases.filter((r) => r.artist.id === artistId).map((r) => db.releaseWithTracks(r, true)), c.url)
})
on('POST', '/api/artist/releases', (c) => {
  const { card } = needArtist(c.req)
  if (!String(c.body.title ?? '').trim()) fail(422, 'invalid', 'A title is required.')
  const publishAt = typeof c.body.publishAt === 'string' ? publishTime(c.body.publishAt) : null
  const r: db.MockRelease = { id: randomUUID(), artist: card, title: String(c.body.title), kind: (c.body.kind as T.ReleaseKind) ?? 'album', artworkUrl: null, releaseDate: (c.body.releaseDate as string) ?? null, twitchTier: releaseTier(c.body) ?? null, patreonMinCents: releaseMin(c.body) ?? null, genres: releaseGenres(c.body) ?? [], publishAt, createdAt: new Date().toISOString() }
  db.releases.unshift(r)
  return db.releaseWithTracks(r, true)
})
on('PATCH', '/api/artist/releases/{id}', (c, id) => {
  const r = ownRelease(needArtist(c.req).artistId, id)
  const genres = releaseGenres(c.body)
  const upc = releaseUpc(c.body)
  let publishAt: string | null | undefined
  if (c.body.publishAt === null) {
    // Publishing now: it came out at this moment, for the order of recent releases.
    publishAt = db.scheduled(r) ? new Date().toISOString() : r.publishAt
  } else if (c.body.publishAt !== undefined) {
    publishAt = publishTime(c.body.publishAt)
    const out = !db.scheduled(r) && db.tracks.some((t) => t.releaseId === r.id && t.status === 'live')
    if (out) fail(409, 'conflict', "This release is already out, so it can't be scheduled.")
  }
  if (publishAt !== undefined) r.publishAt = publishAt
  if (typeof c.body.title === 'string') r.title = c.body.title
  if (typeof c.body.kind === 'string') r.kind = c.body.kind as T.ReleaseKind
  if (typeof c.body.releaseDate === 'string') r.releaseDate = c.body.releaseDate
  const tier = releaseTier(c.body)
  if (tier !== undefined) r.twitchTier = tier
  const min = releaseMin(c.body)
  if (min !== undefined) r.patreonMinCents = min
  if (genres !== undefined) r.genres = genres
  if (upc === null) delete r.upc
  else if (upc !== undefined) r.upc = upc
  return db.releaseWithTracks(r, true)
})
on('DELETE', '/api/artist/releases/{id}', (c, id) => {
  const r = ownRelease(needArtist(c.req).artistId, id)
  needFresh(c.req)
  db.releases.splice(db.releases.indexOf(r), 1)
  for (let i = db.tracks.length - 1; i >= 0; i--) if (db.tracks[i]!.releaseId === id) db.tracks.splice(i, 1)
  return send(204)
})
on('GET', '/api/artist/tracks', (c) => {
  const { artistId } = needArtist(c.req)
  return list(db.tracks.filter((t) => t.artist.id === artistId), c.url)
})
on('GET', '/api/artist/tracks/{id}', (c, id) => ownTrack(needArtist(c.req).artistId, id))
on('POST', '/api/artist/tracks', (c) => {
  const { artistId, card } = needArtist(c.req)
  if (!String(c.body.title ?? '').trim()) fail(422, 'invalid', 'A title is required.')
  const releaseId = (c.body.releaseId as string) ?? null
  if (releaseId) ownRelease(artistId, releaseId)
  if (db.tracksToday(artistId) >= db.limitsFor(artistId).tracksPerDay) fail(429, 'rate_limited', 'The daily limit for new tracks has been reached. Try again tomorrow.')
  const t = db.mkTrack(card, releaseId, String(c.body.title), Number(c.body.position) || 1, 'pending_upload')
  db.trackCreatedAt.set(t.id, Date.now())
  t.credits = (c.body.credits as T.Credit[]) ?? []
  t.artworkUrl = db.releases.find((r) => r.id === releaseId)?.artworkUrl ?? null
  db.tracks.push(t)
  return t
})
on('PATCH', '/api/artist/tracks/{id}', (c, id) => {
  const t = ownTrack(needArtist(c.req).artistId, id)
  const isrc = trackIsrc(c.body, t.id)
  if (typeof c.body.title === 'string') t.title = c.body.title
  if (typeof c.body.position === 'number') t.position = c.body.position
  if ('releaseId' in c.body) {
    const releaseId = (c.body.releaseId as string | null) ?? null
    if (releaseId) ownRelease(needArtist(c.req).artistId, releaseId)
    t.releaseId = releaseId
    t.artworkUrl = db.releases.find((r) => r.id === releaseId)?.artworkUrl ?? null
  }
  if (Array.isArray(c.body.credits)) t.credits = c.body.credits as T.Credit[]
  if (isrc === null) delete t.isrc
  else if (isrc !== undefined) t.isrc = isrc
  return t
})
on('POST', '/api/artist/tracks/{id}/single', (c, id) => {
  const { artistId, card } = needArtist(c.req)
  const t = ownTrack(artistId, id)
  if (t.releaseId) fail(409, 'conflict', 'This track is already in a release.')
  if (t.status === 'taken_down') fail(409, 'conflict', 'This track was taken down.')
  if (t.status === 'held') fail(409, 'conflict', "This track is held for review, so it can't be released until an admin has checked it.")
  const title = typeof c.body.title === 'string' ? c.body.title.trim() : t.title
  if (!title) fail(422, 'invalid', 'A title is required.')
  const r: db.MockRelease = { id: randomUUID(), artist: card, title, kind: 'single', artworkUrl: t.ownArtwork ? t.artworkUrl : null, releaseDate: (c.body.releaseDate as string) ?? null, twitchTier: null, patreonMinCents: null, genres: [], publishAt: null, createdAt: new Date().toISOString() }
  db.releases.unshift(r)
  t.releaseId = r.id
  t.position = 1
  t.ownArtwork = false
  return db.releaseWithTracks(r, true)
})
on('DELETE', '/api/artist/tracks/{id}', (c, id) => {
  const t = ownTrack(needArtist(c.req).artistId, id)
  if (t.status === 'live') needFresh(c.req)
  db.tracks.splice(db.tracks.indexOf(t), 1)
  return send(204)
})

// Library
/** A track the public can see; the mock has no suspended artists, so that is a live track not on a scheduled release. */
const visibleTrack = (id: string) => db.tracks.find((t) => t.id === id && db.publicTrack(t))
const ownPlaylist = (u: db.MockUser, id: string) => db.playlists.find((p) => p.id === id && p.userId === u.id) ?? fail(404, 'not_found', 'Playlist not found.')
const shownItems = (p: db.MockPlaylist) => p.items.flatMap((i) => {
  const track = visibleTrack(i.trackId)
  return track ? [{ id: i.id, track }] : []
})
const playlistSummary = (p: db.MockPlaylist): T.PlaylistSummary => {
  const items = shownItems(p)
  const artworkUrls = [...new Set(items.flatMap((i) => (i.track.artworkUrl ? [i.track.artworkUrl] : [])))].slice(0, 4)
  return { id: p.id, name: p.name, trackCount: items.length, durationMs: items.reduce((a, i) => a + i.track.durationMs, 0), artworkUrls, createdAt: p.createdAt, updatedAt: p.updatedAt }
}
const fullPlaylist = (p: db.MockPlaylist): T.Playlist => ({ ...playlistSummary(p), items: shownItems(p) })
const playlistName = (v: unknown) => {
  const name = typeof v === 'string' ? v.trim() : ''
  if (!name || [...name].length > 100) fail(422, 'invalid', 'A playlist name is 1 to 100 characters.')
  return name
}
/** `trackIds` from a body: every one must be a track the public can see (422 otherwise). */
const visibleTrackIds = (v: unknown, required: boolean): string[] => {
  if (v === undefined && !required) return []
  if (!Array.isArray(v) || (required && !v.length) || !v.every((x) => typeof x === 'string')) return fail(422, 'invalid', 'trackIds must be a list of track ids.')
  if (!v.every((id: string) => visibleTrack(id))) fail(422, 'invalid', 'One of these tracks is not available.')
  return v as string[]
}
const addItems = (p: db.MockPlaylist, trackIds: string[]) => {
  if (p.items.length + trackIds.length > db.LIMITS.items) fail(409, 'conflict', `A playlist holds at most ${db.LIMITS.items} tracks.`)
  p.items.push(...trackIds.map((trackId) => ({ id: randomUUID(), trackId })))
}
const touch = (p: db.MockPlaylist) => (p.updatedAt = new Date().toISOString())
on('GET', '/api/me/favorites', (c) => {
  const u = need(c.req)
  return list((db.favorites.get(u.id) ?? []).flatMap((f) => visibleTrack(f.trackId) ?? []), c.url)
})
on('GET', '/api/me/favorites/ids', (c) => {
  const u = need(c.req)
  return { ids: (db.favorites.get(u.id) ?? []).filter((f) => visibleTrack(f.trackId)).map((f) => f.trackId) }
})
on('PUT', '/api/me/favorites/{id}', (c, id) => {
  const u = need(c.req)
  if (!visibleTrack(id)) fail(404, 'not_found', 'Track not found.')
  const favs = db.favorites.get(u.id) ?? []
  if (favs.some((f) => f.trackId === id)) return send(204)
  if (favs.length >= db.LIMITS.favorites) fail(409, 'conflict', `You can keep at most ${db.LIMITS.favorites} favorites.`)
  db.favorites.set(u.id, [{ trackId: id, at: new Date().toISOString() }, ...favs])
  return send(204)
})
on('DELETE', '/api/me/favorites/{id}', (c, id) => {
  const u = need(c.req)
  db.favorites.set(u.id, (db.favorites.get(u.id) ?? []).filter((f) => f.trackId !== id))
  return send(204)
})
on('GET', '/api/me/playlists', (c) => {
  const u = need(c.req)
  return list(db.playlists.filter((p) => p.userId === u.id).sort((a, b) => b.updatedAt.localeCompare(a.updatedAt)).map(playlistSummary), c.url)
})
on('POST', '/api/me/playlists', (c) => {
  const u = need(c.req)
  const name = playlistName(c.body.name)
  const trackIds = visibleTrackIds(c.body.trackIds, false)
  if (db.playlists.filter((p) => p.userId === u.id).length >= db.LIMITS.playlists) fail(409, 'conflict', `You can have at most ${db.LIMITS.playlists} playlists.`)
  const at = new Date().toISOString()
  const p: db.MockPlaylist = { id: randomUUID(), userId: u.id, name, items: [], createdAt: at, updatedAt: at }
  addItems(p, trackIds)
  db.playlists.push(p)
  return fullPlaylist(p)
})
on('GET', '/api/me/playlists/{id}', (c, id) => fullPlaylist(ownPlaylist(need(c.req), id)))
on('PATCH', '/api/me/playlists/{id}', (c, id) => {
  const p = ownPlaylist(need(c.req), id)
  p.name = playlistName(c.body.name)
  touch(p)
  return fullPlaylist(p)
})
on('DELETE', '/api/me/playlists/{id}', (c, id) => {
  const p = ownPlaylist(need(c.req), id)
  db.playlists.splice(db.playlists.indexOf(p), 1)
  return send(204)
})
on('POST', '/api/me/playlists/{id}/items', (c, id) => {
  const p = ownPlaylist(need(c.req), id)
  addItems(p, visibleTrackIds(c.body.trackIds, true))
  touch(p)
  return fullPlaylist(p)
})
on('DELETE', '/api/me/playlists/{id}/items/{itemId}', (c, id, itemId) => {
  const p = ownPlaylist(need(c.req), id)
  if (!p.items.some((i) => i.id === itemId)) fail(404, 'not_found', 'That track is not in this playlist.')
  p.items = p.items.filter((i) => i.id !== itemId)
  touch(p)
  return fullPlaylist(p)
})
on('PUT', '/api/me/playlists/{id}/order', (c, id) => {
  const p = ownPlaylist(need(c.req), id)
  const ids = c.body.itemIds
  const shown = shownItems(p).map((i) => i.id)
  const exact = Array.isArray(ids) && ids.length === shown.length && new Set(ids).size === ids.length && ids.every((x) => shown.includes(x as string))
  if (!exact) fail(422, 'invalid', 'Send every item in the playlist once, in the new order.')
  // Hidden items keep their rows, after the shown ones.
  const byId = new Map(p.items.map((i) => [i.id, i]))
  p.items = [...(ids as string[]).map((x) => byId.get(x)!), ...p.items.filter((i) => !shown.includes(i.id))]
  touch(p)
  return fullPlaylist(p)
})

// Media
/** The same checks and messages as internal/media/limits.go: the file size limit, then storage. */
const checkTrackFile = (artistId: string, trackId: string, size: number) => {
  const l = db.limitsFor(artistId)
  if (size > l.maxFileBytes) fail(422, 'invalid', `That file is too large: the limit is ${formatBytes(l.maxFileBytes)}.`)
  const { used } = db.storageUsed(artistId, trackId)
  if (used + size > l.storageBytes) {
    fail(409, 'storage_full', `This file needs ${formatBytes(size)}, but only ${formatBytes(Math.max(l.storageBytes - used, 0))} of your ${formatBytes(l.storageBytes)} of storage is free. Delete tracks you no longer need to make room; your storage also grows as members listen to your music.`)
  }
}
on('GET', '/api/artist/limits', (c) => db.uploadLimits(needArtist(c.req).artistId))
const adminLimits = (slug: string): T.AdminLimits => {
  const a = db.artists.find((x) => x.slug === slug) ?? fail(404, 'not_found', 'Not found.')
  const { tracksToday: _t, usedBytes, unmeasured: _u, countedPlays: _c, nextStepPlays: _p, nextStepBytes: _b, ...effective } = db.uploadLimits(a.id)
  return { artist: a.name, effective, override: { maxFileMb: null, maxMinutes: null, tracksPerDay: null, storageMb: null, note: '', ...db.artistLimits.get(a.id) }, usedBytes }
}
on('GET', '/api/admin/artists/{slug}/limits', (c, slug) => (needAdmin(c.req), adminLimits(slug)))
on('PUT', '/api/admin/artists/{slug}/limits', (c, slug) => {
  const admin = needAdmin(c.req)
  const b = c.body as T.LimitsOverride
  const out = (v: unknown, lo: number, hi: number) => v !== null && v !== undefined && (typeof v !== 'number' || !Number.isInteger(v) || v < lo || v > hi)
  if (out(b.maxFileMb, 1, 2000)) fail(422, 'invalid', 'The file size limit must be between 1 and 2,000 MB.')
  if (out(b.maxMinutes, 1, 600)) fail(422, 'invalid', 'The length limit must be between 1 and 600 minutes.')
  if (out(b.tracksPerDay, 0, 1000)) fail(422, 'invalid', 'Tracks per day must be between 0 and 1,000.')
  if (out(b.storageMb, 0, 10_000_000)) fail(422, 'invalid', 'Storage must be between 0 and 10,000,000 MB.')
  const note = String(b.note ?? '').trim()
  if ([...note].length > 200) fail(422, 'invalid', 'Keep the note to 200 characters.')
  const a = db.artists.find((x) => x.slug === slug) ?? fail(404, 'not_found', 'Not found.')
  const o: T.LimitsOverride = { maxFileMb: b.maxFileMb ?? null, maxMinutes: b.maxMinutes ?? null, tracksPerDay: b.tracksPerDay ?? null, storageMb: b.storageMb ?? null, note }
  db.artistLimits.set(a.id, o)
  db.audit.unshift({ id: db.audit.length + 1, actor: admin.displayName, actorUserId: admin.id, action: 'artist.limits.set', subjectType: 'artist', subjectId: a.id, details: { ...o }, createdAt: new Date().toISOString() })
  return adminLimits(slug)
})
on('POST', '/api/artist/tracks/{id}/upload', (c, id) => {
  const { artistId } = needArtist(c.req)
  const t = ownTrack(artistId, id)
  if (t.status === 'taken_down') fail(409, 'conflict', 'This track has been taken down.')
  if (!c.body.contentType || !c.body.sizeBytes) fail(422, 'invalid', 'contentType and sizeBytes are required.')
  checkTrackFile(artistId, id, Number(c.body.sizeBytes))
  stats.trackLinks++
  const { key: _key, ...link } = uploadLink(c.origin, 'track', id, c.body)
  uploads.set(`track:${id}`, uploads.get(_key)!)
  return link
})
on('POST', '/api/artist/tracks/{id}/upload/complete', (c, id) => {
  const { artistId } = needArtist(c.req)
  const t = ownTrack(artistId, id)
  uploaded(`track:${id}`, 'track', id)
  // Checked again, as the server does: an admin may have lowered a limit since the link was issued.
  const size = uploads.get(`track:${id}`)!.received
  checkTrackFile(artistId, id, size)
  db.trackBytes.set(id, { original: size, streams: 0 })
  t.status = 'processing'
  // "Conversion": live after a few seconds, or failed when the title says so (as an over-long
  // track would be: the mock cannot measure the audio). A title with "copy" or "duplicate" is held
  // by the duplicate check, as sounding like another artist's first live track.
  const head = uploads.get(`track:${id}`)!.head
  setTimeout(async () => {
    if (/fail|too long/i.test(t.title)) return void (t.status = 'failed')
    // As the server does: lyrics in the file's tags wait for the artist, unpublished.
    const found = head ? await lyricsInTags(head) : []
    if (found.length && !db.lyrics.has(t.id)) tagLyrics.set(t.id, { lines: found, foundAt: new Date().toISOString(), dismissed: false })
    else tagLyrics.delete(t.id)
    db.trackBytes.set(id, { original: size, streams: Math.round(size * 0.18) })
    const like = /copy|duplicate/i.test(t.title) ? db.tracks.find((x) => x.artist.id !== artistId && x.status === 'live') : undefined
    t.status = like ? 'held' : 'live'
    t.durationMs = STREAM_MS
    t.previewUrl = `/mock-media/previews/${t.id}.wav`
    if (like) db.uploadMatches.push({ id: randomUUID(), trackId: t.id, matchedTrackId: like.id, score: 0.88, reason: 'other_artist', createdAt: new Date().toISOString(), resolvedAt: null, resolution: null, note: '' })
    else syncTagLyrics(t.id)
  }, 6000)
  return t
})
on('POST', '/api/artist/releases/{id}/artwork', (c, id) => (ownRelease(needArtist(c.req).artistId, id), uploadLink(c.origin, 'artwork', id, c.body)))
on('POST', '/api/artist/releases/{id}/artwork/complete', (c, id) => {
  const r = ownRelease(needArtist(c.req).artistId, id)
  uploaded(c.body.key, 'artwork', id)
  r.artworkUrl = `/mock-media/art/${id}-${String(c.body.key).slice(0, 6)}.svg`
  for (const t of db.tracks) if (t.releaseId === id && !t.ownArtwork) t.artworkUrl = r.artworkUrl
  return { artworkUrl: r.artworkUrl }
})
on('POST', '/api/artist/tracks/{id}/artwork', (c, id) => (ownTrack(needArtist(c.req).artistId, id), uploadLink(c.origin, 'artwork', id, c.body)))
on('POST', '/api/artist/tracks/{id}/artwork/complete', (c, id) => {
  const t = ownTrack(needArtist(c.req).artistId, id)
  uploaded(c.body.key, 'artwork', id)
  t.artworkUrl = `/mock-media/art/${id}-${String(c.body.key).slice(0, 6)}.svg`
  t.ownArtwork = true
  return t
})
on('DELETE', '/api/artist/tracks/{id}/artwork', (c, id) => {
  const t = ownTrack(needArtist(c.req).artistId, id)
  t.ownArtwork = false
  t.artworkUrl = db.releases.find((r) => r.id === t.releaseId)?.artworkUrl ?? null
  return t
})
on('GET', '/api/artist/tracks/{id}/lyrics', (c, id) => lyricsOf(ownTrack(needArtist(c.req).artistId, id).id))
on('PUT', '/api/artist/tracks/{id}/lyrics', (c, id) => {
  const t = ownTrack(needArtist(c.req).artistId, id)
  const raw = (c.body.lines ?? []) as T.LyricLine[]
  const lines = raw.map((l) => ({ text: String(l.text ?? '').trim(), timeMs: isSung({ text: String(l.text ?? '').trim() }) && typeof l.timeMs === 'number' ? Math.round(l.timeMs) : null }))
  while (lines[0]?.text === '') lines.shift()
  while (lines.at(-1)?.text === '') lines.pop()
  if (!lines.length) fail(422, 'invalid', 'Enter the lyrics, or remove them instead.')
  let last = -1
  lines.forEach((l, i) => {
    if (l.timeMs === null) return
    if (l.timeMs < 0 || (t.durationMs && l.timeMs > t.durationMs + 5000)) fail(422, 'invalid', `The time on line ${i + 1} is outside the track.`)
    if (l.timeMs < last) fail(422, 'invalid', `The time on line ${i + 1} is earlier than the line before it.`)
    last = l.timeMs
  })
  db.lyrics.set(t.id, lines)
  t.hasLyrics = true
  tagLyrics.delete(t.id) // saving confirms the lyrics found in the file
  return lyricsOf(t.id)
})
// Automatic sync: "listens" for 1.5 s, then spreads the lines over the track, unsure of the last.
const autosyncs = new Map<string, { at: number; lines: string[]; source: T.Autosync['source'] }>()
const autosyncOf = (trackId: string): T.Autosync => {
  const a = autosyncs.get(trackId) ?? fail(404, 'not_found', 'No automatic sync yet.')
  const base = { lines: a.lines, source: a.source, requestedAt: new Date(a.at).toISOString() }
  if (Date.now() - a.at < 1500) return { ...base, status: 'running' }
  const t = db.tracks.find((x) => x.id === trackId)!
  const words = a.lines.map((l, i) => (isSung({ text: l }) ? i : -1)).filter((i) => i >= 0)
  const step = Math.floor((t.durationMs || 30_000) / (words.length + 1))
  const suggestions = a.lines.map((l, i) => (isSung({ text: l }) ? { timeMs: (words.indexOf(i) + 1) * step, sure: i !== words.at(-1) } : { timeMs: null, sure: true }))
  return { ...base, status: 'done', suggestions, finishedAt: new Date(a.at + 1500).toISOString() }
}
on('POST', '/api/artist/tracks/{id}/lyrics/autosync', (c, id) => {
  const t = ownTrack(needArtist(c.req).artistId, id)
  if (t.status !== 'live') fail(409, 'conflict', 'Syncing opens once the track is live.')
  const lines = ((c.body.lines ?? []) as string[]).map((l) => String(l).trim())
  if (!lines.some((l) => isSung({ text: l }))) fail(422, 'invalid', 'Write the words first.')
  autosyncs.set(t.id, { at: Date.now(), lines, source: 'artist' })
  return send(202, autosyncOf(t.id))
})
on('GET', '/api/artist/tracks/{id}/lyrics/autosync', (c, id) => autosyncOf(ownTrack(needArtist(c.req).artistId, id).id))

// Lyrics found in uploads' tags, as internal/media/taglyrics.go keeps them.
const tagLyrics = new Map<string, { lines: T.LyricLine[]; foundAt: string; dismissed: boolean }>()
async function lyricsInTags(head: Buffer): Promise<T.LyricLine[]> {
  try {
    const { parseBuffer } = await import('music-metadata')
    const meta = await parseBuffer(head, undefined, { duration: false, skipCovers: true })
    const text = (meta.common.lyrics ?? []).map((l) => l.text ?? '').find((l) => l.trim()) ?? ''
    const lines = text ? parseTagLyrics(text) : []
    return lines.some(isSung) && lines.length <= 500 ? lines : []
  } catch {
    return []
  }
}
/** A live track's tag lyrics get an automatic sync, unless they came with times. */
function syncTagLyrics(trackId: string) {
  const g = tagLyrics.get(trackId)
  if (!db.site.lyricsAutoSync || !g || g.dismissed || db.lyrics.has(trackId) || isSynced(g.lines)) return
  autosyncs.set(trackId, { at: Date.now(), lines: g.lines.map((l) => l.text), source: 'tags' })
}
const pendingTagLyrics = (trackId: string) => {
  const g = tagLyrics.get(trackId)
  const t = db.tracks.find((x) => x.id === trackId)
  return g && !g.dismissed && t && !db.lyrics.has(trackId) && t.status !== 'taken_down' ? g : undefined
}
on('GET', '/api/artist/lyrics/to-confirm', (c) => {
  const { artistId } = needArtist(c.req)
  const items: T.LyricsToConfirm[] = db.tracks
    .filter((t) => t.artist.id === artistId && pendingTagLyrics(t.id))
    .map((t) => {
      const g = pendingTagLyrics(t.id)!
      return { track: t, lines: g.lines, synced: isSynced(g.lines), foundAt: g.foundAt, autosync: autosyncs.has(t.id) ? autosyncOf(t.id) : null }
    })
    .sort((a, b) => b.foundAt.localeCompare(a.foundAt))
  return { items }
})
on('GET', '/api/artist/tracks/{id}/lyrics/from-tags', (c, id) => {
  const t = ownTrack(needArtist(c.req).artistId, id)
  const g = pendingTagLyrics(t.id) ?? fail(404, 'not_found', 'No lyrics were found in this track’s file.')
  return { lines: g.lines, synced: isSynced(g.lines) }
})
on('DELETE', '/api/artist/tracks/{id}/lyrics/from-tags', (c, id) => {
  const t = ownTrack(needArtist(c.req).artistId, id)
  const g = pendingTagLyrics(t.id) ?? fail(404, 'not_found', 'No lyrics were found in this track’s file.')
  g.dismissed = true
  return send(204)
})
on('DELETE', '/api/artist/tracks/{id}/lyrics', (c, id) => {
  const t = ownTrack(needArtist(c.req).artistId, id)
  db.lyrics.delete(t.id)
  t.hasLyrics = false
  return send(204)
})
on('POST', '/api/artist/image', (c) => uploadLink(c.origin, 'image', needArtist(c.req).artistId, c.body))
on('POST', '/api/artist/image/complete', (c) => {
  const { artistId, card } = needArtist(c.req)
  uploaded(c.body.key, 'image', artistId)
  card.imageUrl = db.profiles.get(artistId)!.imageUrl = `/mock-media/art/${card.slug}-${String(c.body.key).slice(0, 6)}.svg`
  return { imageUrl: card.imageUrl, imageColor: artColor(`${card.slug}-${String(c.body.key).slice(0, 6)}`) }
})
// Access grants and codes, as internal/access/access.go answers.
const CODE_ALPHABET = '23456789ABCDEFGHJKMNPQRSTUVWXYZ'
const ACCESS_MAX_AHEAD_MS = 366 * 86_400_000
const accessInvalid = (message: string): never => fail(422, 'invalid', message)
const accessConflict = (message: string): never => fail(409, 'conflict', message)
const badCode = (): never => fail(404, 'not_found', 'That code doesn’t work. Check it and try again.')
const formatAccessCode = (code: string) => (code.length === 10 ? `${code.slice(0, 5)}-${code.slice(5)}` : code)
/** As the server reads a code: any case, spaces and dashes ignored; 0 O 1 I L are never in one. */
const normalizeAccessCode = (s: string) => {
  const c = s.toUpperCase().replace(/[ \t-]/g, '')
  return /[01OIL]/.test(c) ? '' : c
}
const newAccessCode = () => Array.from(randomBytes(10), (b) => CODE_ALPHABET[b % CODE_ALPHABET.length]).join('')
const live = (x: { revokedAt: string | null; expiresAt: string }) => !x.revokedAt && Date.parse(x.expiresAt) > Date.now()
const codeOut = (c: db.MockAccessCode): T.AccessCode => {
  const state: T.AccessCode['state'] = c.revokedAt ? 'revoked' : Date.parse(c.expiresAt) <= Date.now() ? 'expired' : c.uses >= c.maxUses ? 'used_up' : 'open'
  const { artistId: _a, ...rest } = c
  return { ...rest, code: formatAccessCode(c.code), state }
}
const accessLabel = (v: unknown, what = 'label') => {
  const s = String(v ?? '').trim()
  if ([...s].length > 60) accessInvalid(`Keep the ${what} to 60 characters.`)
  return s
}
const accessFuture = (v: unknown, field: string) => {
  const s = String(v ?? '')
  const ms = Date.parse(s)
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/.test(s) || Number.isNaN(ms)) accessInvalid(`${field} must be a date and time like 2027-03-14T18:00:00Z.`)
  if (ms <= Date.now()) accessInvalid('Choose a time in the future.')
  if (ms > Date.now() + ACCESS_MAX_AHEAD_MS) accessInvalid('Choose a time at most a year ahead.')
  return new Date(ms).toISOString()
}
const accessEmail = (raw: unknown) => {
  const s = String(raw ?? '').trim().toLowerCase()
  return s && s.length <= 254 && /^[^\s@<>()",;]+@[^\s@<>()",;]+\.[^\s@<>()",;.]+$/.test(s) ? s : null
}
const wholeIn = (v: unknown, min: number, max: number) => typeof v === 'number' && Number.isInteger(v) && v >= min && v <= max
/** Whether a listener holds a live grant for an artist: redeemed with their account, or given to their address. */
const hasAccessGrant = (u: db.MockUser, artistId: string) => db.accessGrants.some((g) => g.artistId === artistId && live(g) && (g.userId === u.id || g.email === u.email.toLowerCase()))
const myAccessOut = (artistId: string, expiresAt: string): T.MyAccess => ({ artist: db.artists.find((a) => a.id === artistId)!, expiresAt })

on('GET', '/api/artist/access/codes', (c) => {
  const { artistId } = needArtist(c.req)
  const items = db.accessCodes.filter((x) => x.artistId === artistId).sort((a, b) => b.createdAt.localeCompare(a.createdAt)).slice(0, 200).map(codeOut)
  return { items }
})
on('POST', '/api/artist/access/codes', (c) => {
  const { artistId } = needArtist(c.req)
  const label = accessLabel(c.body.label)
  if (!wholeIn(c.body.maxUses, 1, 1000)) accessInvalid('A code can be used between 1 and 1,000 times.')
  if (!wholeIn(c.body.accessDays, 1, 365)) accessInvalid('Access from a code lasts between 1 and 365 days.')
  const expiresAt = accessFuture(c.body.expiresAt, 'expiresAt')
  // Open codes, as the server counts them: not revoked and not past their date, used up or not.
  if (db.accessCodes.filter((x) => x.artistId === artistId && live(x)).length >= 20) accessConflict('You have 20 open codes, the most allowed. Revoke one to make another.')
  let code = newAccessCode()
  while (db.accessCodes.some((x) => x.code === code)) code = newAccessCode()
  const row: db.MockAccessCode = { id: randomUUID(), artistId, code, label, maxUses: c.body.maxUses as number, uses: 0, accessDays: c.body.accessDays as number, expiresAt, revokedAt: null, createdAt: new Date().toISOString() }
  db.accessCodes.push(row)
  return codeOut(row)
})
on('DELETE', '/api/artist/access/codes/{id}', (c, id) => {
  const { artistId } = needArtist(c.req)
  const row = db.accessCodes.find((x) => x.id === id && x.artistId === artistId) ?? fail(404, 'not_found', 'Not found.')
  const at = new Date().toISOString()
  row.revokedAt ??= at
  // Revoking a code ends the access it gave.
  for (const g of db.accessGrants) if (g.codeId === row.id && !g.revokedAt) g.revokedAt = at
  return codeOut(row)
})
on('GET', '/api/artist/access/grants', (c) => {
  const { artistId } = needArtist(c.req)
  const all = c.url.searchParams.get('ended') === '1'
  const items = db.accessGrants
    .filter((g) => g.artistId === artistId && (all || live(g)))
    .sort((a, b) => b.createdAt.localeCompare(a.createdAt))
    .slice(0, 500)
    .map((g): T.AccessGrant => {
      const code = g.codeId ? db.accessCodes.find((x) => x.id === g.codeId) : undefined
      return { id: g.id, email: g.email, code: code ? formatAccessCode(code.code) : null, codeLabel: code ? code.label : null, note: g.note, expiresAt: g.expiresAt, revokedAt: g.revokedAt, createdAt: g.createdAt }
    })
  return { items }
})
on('POST', '/api/artist/access/grants', (c) => {
  const { artistId } = needArtist(c.req)
  const raw = c.body.emails
  if (!Array.isArray(raw) || raw.length === 0 || raw.length > 100) accessInvalid('Enter between 1 and 100 email addresses.')
  const emails: string[] = []
  for (const r of raw as unknown[]) {
    const e = accessEmail(r) ?? accessInvalid(`“${String(r ?? '').trim()}” is not an email address.`)
    if (!emails.includes(e)) emails.push(e)
  }
  const note = accessLabel(c.body.note, 'note')
  const expiresAt = accessFuture(c.body.expiresAt, 'expiresAt')
  const liveFor = (e: string) => db.accessGrants.find((g) => g.artistId === artistId && g.email === e && live(g))
  const fresh = emails.filter((e) => !liveFor(e))
  // The server checks the limit after writing and rolls back; here nothing is written first.
  const count = db.accessGrants.filter((g) => g.artistId === artistId && g.email && live(g)).length + fresh.length
  if (count > 1000) accessConflict('That would give more than 1,000 addresses access. Revoke some first, or use a code.')
  for (const e of emails) {
    const g = liveFor(e)
    if (g) {
      g.expiresAt = expiresAt
      g.note = note
    } else {
      db.accessGrants.push({ id: randomUUID(), artistId, email: e, userId: null, codeId: null, note, expiresAt, revokedAt: null, createdAt: new Date().toISOString() })
    }
  }
  return { added: fresh.length, updated: emails.length - fresh.length }
})
on('DELETE', '/api/artist/access/grants/{id}', (c, id) => {
  const { artistId } = needArtist(c.req)
  const g = db.accessGrants.find((x) => x.id === id && x.artistId === artistId && !x.revokedAt) ?? fail(404, 'not_found', 'Not found.')
  g.revokedAt = new Date().toISOString()
  return send(204)
})
on('POST', '/api/me/access/redeem', (c) => {
  const u = need(c.req)
  const now = Date.now()
  const tries = (db.accessAttempts.get(u.id) ?? []).filter((t) => t > now - 3_600_000)
  if (tries.length >= 10) fail(429, 'rate_limited', 'Too many wrong codes. Try again in an hour.')
  // Wrong, used-up, expired and revoked codes all get the same answer and count toward the limit.
  const wrong = (): never => {
    db.accessAttempts.set(u.id, [...tries, now])
    return badCode()
  }
  const code = normalizeAccessCode(String(c.body.code ?? ''))
  if ([...code].length !== 10) return wrong()
  const row = db.accessCodes.find((x) => x.code === code) ?? wrong()
  // Redeeming a code again returns the access it gave.
  const had = db.accessGrants.find((g) => g.codeId === row.id && g.userId === u.id)
  if (had) return live(had) ? myAccessOut(row.artistId, had.expiresAt) : wrong()
  if (row.revokedAt || Date.parse(row.expiresAt) <= now || row.uses >= row.maxUses) return wrong()
  if (u.artistId === row.artistId) accessConflict('This is your own code. You can already play your music.')
  const expiresAt = new Date(now + row.accessDays * 86_400_000).toISOString()
  db.accessGrants.push({ id: randomUUID(), artistId: row.artistId, email: null, userId: u.id, codeId: row.id, note: '', expiresAt, revokedAt: null, createdAt: new Date().toISOString() })
  row.uses++
  return myAccessOut(row.artistId, expiresAt)
})
on('GET', '/api/me/access', (c) => {
  const u = need(c.req)
  const latest = new Map<string, string>()
  for (const g of db.accessGrants) {
    if (!live(g) || !(g.userId === u.id || g.email === u.email.toLowerCase())) continue
    const prev = latest.get(g.artistId)
    if (!prev || g.expiresAt > prev) latest.set(g.artistId, g.expiresAt)
  }
  const items = [...latest].map(([artistId, expiresAt]) => myAccessOut(artistId, expiresAt)).sort((a, b) => a.artist.name.toLowerCase().localeCompare(b.artist.name.toLowerCase()))
  return { items }
})

const issue = (p: Play, ttlMs: number) => {
  const token = `mock.${randomBytes(12).toString('hex')}`
  p.tokens.set(token, Date.now() + ttlMs)
  stats.tokensIssued++
  return { token, expiresAt: new Date(Date.now() + ttlMs).toISOString() }
}
on('POST', '/api/play/{id}', (c, id) => {
  const u = need(c.req)
  // A track on a scheduled release is there only for its own artist.
  const t = db.tracks.find((x) => x.id === id && x.status === 'live' && (db.publicTrack(x) || x.artist.id === u.artistId)) ?? fail(404, 'not_found', 'Track not found.')
  // Artists may play their own music without a membership, Twitch subscribers at the release's tier may play it,
  // and so may patrons who pledge at least the release's amount.
  const tier = db.twitchTierFor(t)
  const subscriber = !!tier && !!u.twitchScopes && u.identities.some((i) => i.provider === 'twitch') && !!u.twitchSubs?.some((s) => s.artistId === t.artist.id && s.tier >= tier)
  const min = db.patreonMinFor(t)
  const patron = !!min && !!u.patreonScopes && u.identities.some((i) => i.provider === 'patreon') && !!u.patreonPledges?.some((s) => s.artistId === t.artist.id && s.amountCents >= min)
  // And listeners the artist gave access to, by address or with a code: all of the artist's music.
  const granted = hasAccessGrant(u, t.artist.id)
  if (!u.membership?.active && !(u.artistId && t.artist.id === u.artistId) && !subscriber && !patron && !granted) fail(402, 'membership_required', 'An active membership is needed to play full tracks.')
  const open = [...plays.values()].filter((p) => p.userId === u.id && !p.ended)
  if (open.length >= 2) fail(429, 'rate_limited', 'Too many simultaneous play sessions.')
  const p: Play = { id: randomUUID(), userId: u.id, trackId: t.id, tokens: new Map(), beats: 0, ended: false }
  plays.set(p.id, p)
  stats.grants++
  // A short-lived first token and a short heartbeat so that rotation is seen within one track.
  return { sessionId: p.id, playlistUrl: `${c.origin}/mock-media/hls/${t.id}/index.m3u8`, ...issue(p, 20_000), heartbeatSeconds: 4 } satisfies T.PlayGrant
})
on('POST', '/api/play/sessions/{id}/heartbeat', (c, id) => {
  const u = need(c.req)
  const p = plays.get(id)
  if (!p || p.userId !== u.id) return fail(404, 'not_found', 'Play session not found.')
  if (p.ended) return fail(409, 'conflict', 'This play session has ended.')
  if (!db.tracks.some((t) => t.id === p.trackId && t.status === 'live')) return fail(404, 'not_found', 'This track is no longer playable.')
  p.beats++
  stats.heartbeats.push({ sessionId: id, positionMs: Number(c.body.positionMs), segment: Number(c.body.segment), at: Date.now() })
  // Every heartbeat hands out a fresh token; the previous ones run out on their own.
  return issue(p, 20_000)
})
on('POST', '/api/play/sessions/{id}/end', (c, id) => {
  const u = need(c.req)
  const p = plays.get(id)
  if (!p || p.userId !== u.id) return fail(404, 'not_found', 'Play session not found.')
  p.ended = true
  stats.ended.push(id)
  return send(204)
})

// Stations. The same rules as internal/stations, in a smaller batch so the small catalogue shows
// refills. What the listener played lately is not left out here.
const STATION = { batch: 8, maxExclude: 500, maxPerArtist: 3, discovery: 3, minListeners: 20 }
type StationSeed = { kind: string; id: string; title: string; genres: string[]; trackId?: string }
const genresOfTrack = (t: T.Track) => db.releases.find((r) => r.id === t.releaseId)?.genres ?? []
const stationSeed = (raw: string): StationSeed => {
  const at = raw.indexOf(':')
  const kind = at < 0 ? raw : raw.slice(0, at)
  const id = at < 0 ? '' : raw.slice(at + 1)
  const missing = () => fail(404, 'not_found', 'Not found.')
  switch (kind) {
    case 'track': {
      const t = visibleTrack(id) ?? missing()
      return { kind, id, title: t.title, genres: genresOfTrack(t), trackId: t.id }
    }
    case 'release': {
      const r = publicReleases().find((x) => x.id === id) ?? missing()
      return { kind, id, title: r.title, genres: r.genres }
    }
    case 'artist': {
      const a = db.artists.find((x) => x.slug === id) ?? missing()
      return { kind, id, title: a.name, genres: artistGenres(publicReleases().filter((r) => r.artist.id === a.id)).slice(0, 3) }
    }
    case 'genre': {
      const g = db.genres.find((x) => x.id === id) ?? missing()
      return { kind, id, title: g.name, genres: [g.id] }
    }
  }
  return fail(422, 'invalid', 'seed must be track:, artist:, release: or genre: followed by an id.')
}
on('POST', '/api/stations/next', (c) => {
  const u = userOf(c.req)
  const seed = stationSeed(String(c.body.seed ?? ''))
  const raw = c.body.exclude ?? []
  if (!Array.isArray(raw)) fail(422, 'invalid', 'exclude must be a list of track ids.')
  const exclude = new Set((raw as string[]).slice(-STATION.maxExclude))
  const mine = u ? db.ratings.get(u.id) : undefined
  const rows = db.tracks
    .filter((t) => db.publicTrack(t) && !exclude.has(t.id) && mine?.get(t.id) !== -1)
    .map((t) => {
      const shared = genresOfTrack(t).filter((g) => seed.genres.includes(g))
      const liked = mine?.get(t.id) === 1
      return { t, shared, liked, score: shared.length * 10 + (liked ? 5 : 0) + Math.random() * 6 }
    })
    .sort((a, b) => b.score - a.score)
  type Row = (typeof rows)[number]
  const out: { track: T.Track; reason: T.StationReason }[] = []
  const used = new Set<string>()
  const perArtist = new Map<string, number>()
  let last = ''
  const add = (r: Row, reason: T.StationReason) => {
    out.push({ track: r.t, reason })
    used.add(r.t.id)
    perArtist.set(r.t.artist.id, (perArtist.get(r.t.artist.id) ?? 0) + 1)
    last = r.t.artist.id
  }
  if (!exclude.size && seed.trackId) {
    const r = rows.find((x) => x.t.id === seed.trackId)
    if (r) add(r, { kind: 'seed' })
  }
  const fits = (r: Row, strict: boolean) => !used.has(r.t.id) && !(out.length && r.t.artist.id === last) && (!strict || (perArtist.get(r.t.artist.id) ?? 0) < STATION.maxPerArtist)
  const reasonOf = (r: Row): T.StationReason => (r.shared.length ? { kind: 'shared_genres', genres: r.shared } : r.liked ? { kind: 'liked' } : { kind: 'discovery' })
  const hasGenres = seed.genres.length > 0
  const closeSlots = hasGenres ? STATION.batch - STATION.discovery : STATION.batch
  for (const r of rows) {
    if (out.length >= closeSlots) break
    if ((r.shared.length || !hasGenres || r.liked) && fits(r, true)) add(r, reasonOf(r))
  }
  for (const strict of [true, false]) {
    for (let progress = true; progress && out.length < STATION.batch; ) {
      progress = false
      for (const r of rows) {
        if (out.length >= STATION.batch) break
        if (fits(r, strict)) {
          add(r, reasonOf(r))
          progress = true
        }
      }
    }
  }
  const { trackId: _, ...seedJson } = seed
  return { seed: seedJson, items: out } as T.StationBatch
})
on('PUT', '/api/me/ratings/{id}', (c, id) => {
  const u = need(c.req)
  const rating = c.body.rating
  const mine = db.ratings.get(u.id) ?? new Map<string, 1 | -1>()
  db.ratings.set(u.id, mine)
  if (rating === 0) mine.delete(id)
  else if (rating === 1 || rating === -1) {
    if (!visibleTrack(id)) fail(404, 'not_found', 'Track not found.')
    mine.set(id, rating)
  } else fail(422, 'invalid', 'rating must be 1, -1 or 0.')
  return send(204)
})
on('GET', '/api/me/ratings', (c) => {
  const u = need(c.req)
  const ids = (c.url.searchParams.get('ids') ?? '').split(',').filter(Boolean)
  if (ids.length > 100) fail(422, 'invalid', 'Ask for at most 100 tracks at once.')
  const mine = db.ratings.get(u.id)
  return { ratings: Object.fromEntries(ids.flatMap((id) => (mine?.has(id) ? [[id, mine.get(id)!]] : []))) }
})
on('GET', '/api/admin/stations/data', (c) => {
  needAdmin(c.req)
  const all = [...plays.values()]
  const base = db.stationsDataBase
  return {
    days: 90,
    members: base.members + new Set(all.map((p) => p.userId)).size,
    plays: base.plays + all.length,
    skips: base.skips + all.filter((p) => p.ended && p.beats < 2).length,
    ratings: base.ratings + [...db.ratings.values()].reduce((n, m) => n + m.size, 0),
    tracksWithListeners: base.tracksWithListeners,
    minListeners: STATION.minListeners,
    behaviourMatching: false,
  } satisfies T.StationsData
})

// Billing
on('POST', '/api/billing/checkout', (c) => {
  const u = need(c.req)
  if (u.membership?.active) fail(409, 'conflict', 'You are already a member.')
  return { url: `${c.origin}/api/_mock/checkout` }
})
on('POST', '/api/billing/portal', (c) => (need(c.req), { url: `${c.origin}/api/_mock/portal` }))
on('POST', '/api/artist/connect', (c) => (needArtist(c.req), { url: `${c.origin}/api/_mock/connect` }))
on('GET', '/api/artist/connect', (c) => {
  const p = db.profiles.get(needArtist(c.req).artistId)!
  return { connected: p.stripeConnected, payoutsEnabled: p.payoutsEnabled, detailsSubmitted: p.stripeConnected } satisfies T.ConnectStatus
})

// Payouts and reports
on('GET', '/api/me/allocations', (c) => db.memberMonth(c.url.searchParams.get('month') ?? db.month(-1), need(c.req)))
on('GET', '/api/artist/dashboard', (c) => db.dashboard(c.url.searchParams.get('month') ?? db.month(0), needArtist(c.req).artistId))
on('GET', '/api/artist/payouts', (c) => {
  const { artistId } = needArtist(c.req)
  return list(artistId === db.artists[0]!.id ? db.payouts : [], c.url)
})
on('GET', '/api/admin/months', (c) => (needAdmin(c.req), list(db.months, c.url)))
on('POST', '/api/admin/months/{month}/run', (c, month) => {
  needAdmin(c.req)
  const m = db.months.find((x) => x.month === month) ?? fail(404, 'not_found', 'Month not found.')
  if (m.month >= db.month(0)) fail(422, 'invalid', 'Only a past month can be run.')
  setTimeout(() => {
    m.closedAt ??= new Date().toISOString()
    m.summary = { ...(m.summary ?? {}), transfers: 12 }
  }, 3000)
  return send(202)
})
on('GET', '/api/admin/payouts', (c) => {
  needAdmin(c.req)
  const status = c.url.searchParams.get('status')
  const m = c.url.searchParams.get('month')
  return list(db.adminPayouts.filter((p) => (!status || p.status === status) && (!m || p.month === m)), c.url)
})
on('POST', '/api/admin/payouts/{id}/resolve', (c, id) => {
  needAdmin(c.req)
  const p = db.adminPayouts.find((x) => x.id === id) ?? fail(404, 'not_found', 'Payout not found.')
  if (!p.needsReview) fail(409, 'conflict', 'This payout does not need settling.')
  if (c.body.outcome === 'paid' && !c.body.transferId) fail(422, 'invalid', 'A transfer ID is needed to mark a payout paid.')
  p.status = c.body.outcome === 'paid' ? 'paid' : 'failed'
  p.needsReview = false
  p.stripeTransferId = (c.body.transferId as string) ?? null
  p.paidAt = p.status === 'paid' ? new Date().toISOString() : null
  const { id: pid, month, amountCents, status, paidAt } = p
  return { id: pid, month, amountCents, status, paidAt } satisfies T.Payout
})
on('POST', '/api/admin/billing/reconcile', (c) => (needAdmin(c.req), send(202, { queued: true })))
on('GET', '/api/admin/flags', (c) => {
  needAdmin(c.req)
  const status = c.url.searchParams.get('status')
  return list(db.flags.filter((f) => !status || f.status === status), c.url)
})
on('POST', '/api/admin/flags/{id}/resolve', (c, id) => {
  needAdmin(c.req)
  const f = db.flags.find((x) => x.id === id) ?? fail(404, 'not_found', 'Flag not found.')
  if (c.body.outcome !== 'cleared' && c.body.outcome !== 'confirmed') fail(422, 'invalid', 'Unknown outcome.')
  f.status = c.body.outcome as 'cleared' | 'confirmed'
  return f
})

// Moderation
on('POST', '/api/takedowns', (c) => {
  const t = db.tracks.find((x) => x.id === c.body.trackId) ?? fail(422, 'invalid', 'Unknown track.')
  if (!c.body.claimantName || !c.body.claimantEmail || !c.body.noticeText || c.body.swornStatement !== true) fail(422, 'invalid', 'The notice is incomplete.')
  db.takedowns.unshift({ id: randomUUID(), track: t, claimantName: String(c.body.claimantName), noticeText: String(c.body.noticeText), receivedAt: new Date().toISOString(), status: 'received', actionNote: '', counterNotice: null })
  return send(202)
})
// Admin review (internal/moderation/review.go)
/** When a track came out: its release's date, else when it was made through the mock. */
const publishedAt = (t: T.Track): string | null => {
  const r = t.releaseId ? db.releases.find((x) => x.id === t.releaseId) : undefined
  if (r) return db.outAt(r)
  const made = db.trackCreatedAt.get(t.id)
  return made ? new Date(made).toISOString() : null
}
/** Artists with a live track that no admin has reviewed, oldest first (by their first live track). */
const newArtists = (): T.NewArtist[] =>
  db.artists
    .flatMap((a) => {
      if (db.artistReviews.has(a.id)) return []
      const live = db.tracks
        .filter((t) => t.artist.id === a.id && t.status === 'live')
        .map((t) => ({ t, at: publishedAt(t) }))
        .sort((x, y) => (x.at ?? '').localeCompare(y.at ?? '') || x.t.id.localeCompare(y.t.id))
      if (!live.length) return []
      const joinedAt = db.artistJoinedAt.get(a.id) ?? new Date(0).toISOString()
      const firstLiveAt = live.map((x) => x.at).filter((x): x is string => !!x).sort()[0] ?? joinedAt
      return [{
        id: a.id, slug: a.slug, name: a.name, joinedAt, firstLiveAt, liveTracks: live.length,
        tracks: live.slice(0, 5).map(({ t, at }) => ({ id: t.id, title: t.title, durationMs: t.durationMs, previewUrl: t.previewUrl, publishedAt: at })),
      }]
    })
    .sort((x, y) => x.firstLiveAt.localeCompare(y.firstLiveAt) || x.id.localeCompare(y.id))
on('GET', '/api/admin/review', (c) => {
  needAdmin(c.req)
  return {
    takedowns: db.takedowns.filter((t) => t.status === 'received').length,
    flags: db.flags.filter((f) => f.status === 'open').length,
    payouts: db.adminPayouts.filter((p) => p.status === 'pending' && p.needsReview).length,
    heldUploads: db.tracks.filter((t) => t.status === 'held').length,
    newArtists: newArtists().length,
  } satisfies T.ReviewCounts
})
on('GET', '/api/admin/new-artists', (c) => (needAdmin(c.req), { items: newArtists() }))
on('POST', '/api/admin/new-artists/{id}/reviewed', (c, id) => {
  const admin = needAdmin(c.req)
  const note = String(c.body.note ?? '').trim()
  if ([...note].length > 500) fail(422, 'invalid', 'Keep the note to 500 characters.')
  if (!db.artists.some((a) => a.id === id)) fail(404, 'not_found', 'Not found.')
  if (db.artistReviews.has(id)) fail(409, 'conflict', 'This artist has already been reviewed.')
  db.artistReviews.set(id, { reviewedBy: admin.id, note, at: new Date().toISOString() })
  db.audit.unshift({ id: db.audit.length + 1, actor: admin.displayName, actorUserId: admin.id, action: 'artist.reviewed', subjectType: 'artist', subjectId: id, details: { note }, createdAt: new Date().toISOString() })
  return send(204)
})
on('GET', '/api/admin/takedowns', (c) => {
  needAdmin(c.req)
  const status = c.url.searchParams.get('status')
  return list(db.takedowns.filter((t) => !status || t.status === status), c.url)
})
on('POST', '/api/admin/takedowns/{id}/action', (c, id) => {
  const admin = needAdmin(c.req)
  const t = db.takedowns.find((x) => x.id === id) ?? fail(404, 'not_found', 'Takedown not found.')
  const action = c.body.action as 'remove' | 'reject' | 'restore'
  t.status = action === 'remove' ? 'removed' : action === 'reject' ? 'rejected' : 'restored'
  t.actionNote = String(c.body.note ?? '')
  t.track.status = action === 'remove' ? 'taken_down' : action === 'restore' ? 'live' : t.track.status
  if (action === 'remove') db.strikes.set(t.track.artist.id, (db.strikes.get(t.track.artist.id) ?? 0) + 1)
  db.audit.unshift({ id: db.audit.length + 1, actor: admin.displayName, actorUserId: admin.id, action: `takedown.${action}`, subjectType: 'track', subjectId: t.track.id, details: { note: t.actionNote }, createdAt: new Date().toISOString() })
  return t
})
// Duplicate check (internal/media/duplicates.go)
const matchTrack = (id: string): T.MatchTrack => {
  const t = db.tracks.find((x) => x.id === id)!
  return { id: t.id, title: t.title, status: t.status, previewUrl: t.previewUrl, artistId: t.artist.id, artistSlug: t.artist.slug, artistName: t.artist.name }
}
on('GET', '/api/admin/duplicates', (c) => {
  needAdmin(c.req)
  const open = db.uploadMatches.filter((m) => !m.resolvedAt && db.tracks.some((t) => t.id === m.trackId) && db.tracks.some((t) => t.id === m.matchedTrackId))
  const items: T.UploadMatch[] = open
    .sort((a, b) => a.createdAt.localeCompare(b.createdAt) || a.id.localeCompare(b.id))
    .slice(0, 200)
    .map((m) => ({ id: m.id, track: { ...matchTrack(m.trackId), status: 'held' }, matched: matchTrack(m.matchedTrackId), score: m.score, reason: m.reason, createdAt: m.createdAt }))
  return { items }
})
on('POST', '/api/admin/duplicates/{id}/resolve', (c, id) => {
  const admin = needAdmin(c.req)
  const note = String(c.body.note ?? '').trim()
  if ([...note].length > 500) fail(422, 'invalid', 'Keep the note to 500 characters.')
  const action = c.body.action
  if (action !== 'release' && action !== 'reject') fail(422, 'invalid', 'action must be release or reject.')
  const m = db.uploadMatches.find((x) => x.id === id) ?? fail(404, 'not_found', 'Not found.')
  const t = db.tracks.find((x) => x.id === m.trackId) ?? fail(404, 'not_found', 'Not found.')
  if (m.resolvedAt || t.status !== 'held') fail(409, 'conflict', 'This upload has already been decided.')
  const resolution = action === 'release' ? 'released' : 'rejected'
  if (action === 'release') {
    t.status = 'live'
    syncTagLyrics(t.id)
  } else {
    // Taken down, its streams purged (the original is kept), and a strike for its artist.
    t.status = 'taken_down'
    t.previewUrl = null
    const b = db.trackBytes.get(t.id)
    if (b) b.streams = 0
    db.strikes.set(t.artist.id, (db.strikes.get(t.artist.id) ?? 0) + 1)
  }
  // One decision covers every open match of the track.
  const at = new Date().toISOString()
  for (const x of db.uploadMatches) if (x.trackId === t.id && !x.resolvedAt) Object.assign(x, { resolvedAt: at, resolution, note })
  db.audit.unshift({ id: db.audit.length + 1, actor: admin.displayName, actorUserId: admin.id, action: `track.duplicate.${resolution}`, subjectType: 'track', subjectId: t.id, details: { matchId: m.id, note }, createdAt: at })
  return send(204)
})

on('GET', '/api/artist/takedowns', (c) => {
  const { artistId } = needArtist(c.req)
  return list(db.takedowns.filter((t) => t.track.artist.id === artistId), c.url)
})
on('POST', '/api/artist/takedowns/{id}/counter-notice', (c, id) => {
  const { artistId } = needArtist(c.req)
  const t = db.takedowns.find((x) => x.id === id && x.track.artist.id === artistId) ?? fail(404, 'not_found', 'Takedown not found.')
  if (!String(c.body.text ?? '').trim()) fail(422, 'invalid', 'A statement is required.')
  t.counterNotice = String(c.body.text)
  t.status = 'counter_noticed'
  return t
})

/** Pages and helpers that stand in for things outside the application. */
async function mockPages(c: Ctx, path: string): Promise<boolean> {
  const { req, res, url } = c
  const html = (body: string) => {
    res.setHeader('Content-Type', 'text/html; charset=utf-8')
    res.end(body)
    return true
  }
  const go = (to: string) => {
    res.statusCode = 302
    res.setHeader('Location', to)
    res.end()
    return true
  }
  if (path === '/api/_mock/outbox') {
    const items = outbox.map((m) => `<li>${m.at.slice(11, 19)} to <code>${m.to}</code> (${m.purpose})${m.used ? ' <em>used</em>' : ''}<br><a href="/auth/link?token=${m.token}">/auth/link?token=${m.token}</a></li>`).join('')
    return html(page('Mock mailbox', `<p>Every “email” the mock back end has sent, newest first.</p><ul>${items || '<li>Nothing yet.</li>'}</ul><p>Accounts: <code>member@mock.test</code>, <code>artist@mock.test</code>, <code>admin@mock.test</code>, <code>pastdue@mock.test</code>, <code>visitor@mock.test</code>, <code>twitch@mock.test</code>, <code>oldtwitch@mock.test</code>, <code>patron@mock.test</code>, <code>oldpatron@mock.test</code>, or any new address.</p>`))
  }
  if (path === '/api/_mock/outbox.json') {
    res.setHeader('Content-Type', 'application/json')
    res.end(JSON.stringify(outbox))
    return true
  }
  if (path === '/api/_mock/state') {
    res.setHeader('Content-Type', 'application/json')
    res.end(JSON.stringify({ ...stats, plays: [...plays.values()].map((p) => ({ id: p.id, trackId: p.trackId, beats: p.beats, ended: p.ended })) }))
    return true
  }
  if (path === '/api/_mock/checkout') {
    const u = userOf(req)
    if (!u) return go('/login')
    if (url.searchParams.get('do') === 'pay') {
      // The "webhook" lands a few seconds after the browser is sent back.
      u.membership = db.membership('incomplete', false)
      setTimeout(() => (u.membership = db.membership('active', true)), 4000)
      return go('/membership?checkout=success')
    }
    return html(page('Mock checkout', `<p>Membership for <code>${u.email}</code>.</p><a class="b" href="?do=pay">Pay</a><a class="b" href="/membership?checkout=cancelled">Cancel and go back</a>`))
  }
  if (path === '/api/_mock/portal') {
    const u = userOf(req)
    if (!u) return go('/login')
    const act = url.searchParams.get('do')
    if (act && u.membership) {
      if (act === 'fix') u.membership = db.membership('active', true)
      if (act === 'cancel') u.membership = { ...u.membership, cancelAtPeriodEnd: true }
      if (act === 'end') u.membership = { ...db.membership('canceled', false) }
      return go('/membership')
    }
    return html(page('Mock customer portal', `<a class="b" href="?do=fix">Fix payment (make active)</a><a class="b" href="?do=cancel">Cancel at period end</a><a class="b" href="?do=end">End now</a><a class="b" href="/membership">Back</a>`))
  }
  if (path === '/api/_mock/connect') {
    const u = userOf(req)
    const p = u?.artistId ? db.profiles.get(u.artistId) : undefined
    if (!p) return go('/login')
    const act = url.searchParams.get('do')
    if (act === 'finish') {
      p.stripeConnected = p.payoutsEnabled = true
      return go('/artist/payouts?connect=return')
    }
    if (act === 'partial') {
      p.stripeConnected = true
      return go('/artist/payouts?connect=return')
    }
    return html(page('Mock payout onboarding', `<a class="b" href="?do=finish">Finish onboarding</a><a class="b" href="?do=partial">Leave half-way</a><a class="b" href="/artist/payouts?connect=refresh">Pretend the link expired</a>`))
  }
  const up = /^\/api\/_mock\/upload\/([0-9a-f]+)$/.exec(path)
  if (up && req.method === 'PUT') {
    const u = uploads.get(up[1]!)
    const body = await readBody(req)
    if (!u || req.headers['x-amz-meta-kind'] !== u.kind || body.length !== u.size) {
      res.statusCode = 403
      res.end('upload refused: unknown link, missing header or wrong size')
      return true
    }
    u.received = body.length
    if (u.kind === 'track') u.head = body.subarray(0, 4 << 20)
    stats.uploadsBytes += body.length
    stats.lastUpload = { kind: u.kind, contentType: String(req.headers['content-type'] ?? ''), size: body.length, head: body.subarray(0, 32).toString('base64') }
    res.statusCode = 200
    res.end()
    return true
  }
  return false
}

/** The stand-in for the edge Worker and public media. */
function media(req: IncomingMessage, res: ServerResponse, path: string): boolean {
  const bytes = (type: string, body: Buffer | string, cache = 'no-store') => {
    res.setHeader('Content-Type', type)
    res.setHeader('Cache-Control', cache)
    res.setHeader('Accept-Ranges', 'none')
    res.end(body)
    return true
  }
  const art = /^\/mock-media\/art\/(.+)\.svg$/.exec(path)
  if (art) {
    const id = art[1]!
    const label = db.releases.find((r) => id.startsWith(r.id))?.title ?? db.artists.find((a) => id.startsWith(a.slug))?.name ?? ''
    return bytes('image/svg+xml', artSvg(id, label))
  }
  const prev = /^\/mock-media\/previews\/(.+)\.wav$/.exec(path)
  if (prev) return bytes('audio/wav', previewWav(Number(prev[1]!.slice(-4)) || 0))
  const hls = /^\/mock-media\/hls\/([^/]+)\/(index\.m3u8|key|seg(\d+)\.aac)$/.exec(path)
  if (!hls) return false
  const [, trackId, file, sn] = hls
  const token = /^Bearer (.+)$/.exec(req.headers.authorization ?? '')?.[1]
  const play = token ? [...plays.values()].find((p) => p.tokens.has(token)) : undefined
  const deny = (status: number, why: string) => {
    stats.mediaDenied++
    res.statusCode = status
    res.end(why)
    return true
  }
  if (!token || !play || (play.tokens.get(token) ?? 0) < Date.now()) return deny(401, 'missing, unknown or expired token')
  if (play.trackId !== trackId) return deny(403, 'token is for another track')
  stats.mediaOk++
  if (file === 'index.m3u8') return bytes('application/vnd.apple.mpegurl', playlist())
  if (file === 'key') return bytes('application/octet-stream', trackKey(trackId!))
  if (Number(sn) >= SEGMENT_COUNT) return deny(404, 'no such segment')
  return bytes('audio/aac', encryptedSegment(trackId!, Number(sn)))
}

/** The web app manifest and its icons, as the server builds them from the site settings (accounts/manifest.go). */
const appIcons: Record<string, number> = { '/app-icon-192.png': 192, '/app-icon-512.png': 512, '/apple-touch-icon.png': 180 }
function appFiles(res: ServerResponse, path: string): boolean {
  if (path === '/manifest.webmanifest') {
    const name = db.site.name
    const manifest = {
      id: '/',
      name,
      short_name: name.length <= 12 ? name : name.split(' ')[0]!.slice(0, 12),
      description: db.site.tagline,
      start_url: '/',
      scope: '/',
      display: 'standalone',
      theme_color: db.site.accentColor,
      background_color: '#ffffff',
      icons: [
        { src: '/app-icon-192.png', sizes: '192x192', type: 'image/png' },
        { src: '/app-icon-512.png', sizes: '512x512', type: 'image/png' },
        { src: '/app-icon-512.png', sizes: '512x512', type: 'image/png', purpose: 'maskable' },
      ],
    }
    res.setHeader('Content-Type', 'application/manifest+json')
    res.setHeader('Cache-Control', 'no-cache')
    res.end(JSON.stringify(manifest))
    return true
  }
  const size = appIcons[path]
  if (!size) return false
  res.setHeader('Content-Type', 'image/png')
  res.setHeader('Cache-Control', 'public, max-age=3600')
  res.end(solidPng(size, db.site.accentColor))
  return true
}

export function mockApi(): Plugin {
  return {
    name: 'radio-mock-api',
    apply: 'serve',
    configureServer(server) {
      console.log('\n  Mock back end is on. Emailed links: /api/_mock/outbox (also printed here).\n')
      server.middlewares.use(async (req, res, next) => {
        const origin = `http://${req.headers.host ?? 'localhost:5173'}`
        const url = new URL(req.url ?? '/', origin)
        const path = url.pathname
        if (path.startsWith('/mock-media/')) {
          if (media(req, res, path)) return
          res.statusCode = 404
          return res.end()
        }
        if (appFiles(res, path)) return
        if (!path.startsWith('/api/')) return next()
        const json = (status: number, value: unknown) => {
          res.statusCode = status
          res.setHeader('Content-Type', 'application/json')
          res.end(JSON.stringify(withArtworkColors(value)))
        }
        try {
          const c: Ctx = { req, res, url, body: {}, origin }
          if (path.startsWith('/api/_mock/') && (await mockPages(c, path))) return
          const method = req.method ?? 'GET'
          const write = method !== 'GET' && method !== 'HEAD'
          if (write) {
            if (req.headers['x-requested-with'] !== 'radio') {
              stats.csrfRejected++
              return json(403, { error: { code: 'forbidden', message: 'Missing X-Requested-With header.' } })
            }
            const raw = await readBody(req)
            if (raw.length) c.body = JSON.parse(raw.toString('utf8')) as Record<string, unknown>
          }
          for (const [m, re, h] of routes) {
            const match = m === method ? re.exec(path) : null
            if (!match) continue
            // A little latency, so loading states are visible.
            await new Promise((r) => setTimeout(r, 120))
            const out = (await h(c, ...match.slice(1).map(decodeURIComponent))) as { __status?: number; value?: unknown } | undefined
            if (res.writableEnded) return
            if (out && typeof out === 'object' && '__status' in out) {
              if (out.value === undefined) {
                res.statusCode = out.__status!
                return res.end()
              }
              return json(out.__status!, out.value)
            }
            return json(200, out)
          }
          json(404, { error: { code: 'not_found', message: `The mock has no route for ${method} ${path}.` } })
        } catch (e) {
          if (e instanceof HttpError) return json(e.status, { error: { code: e.code, message: e.message } })
          console.error('[mock]', e)
          json(500, { error: { code: 'server_error', message: e instanceof Error ? e.message : 'Mock failure' } })
        }
      })
    },
  }
}
