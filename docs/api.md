# HTTP API

All routes are under `/api`, speak JSON, and use the session cookie `radio_session`
(HttpOnly, SameSite=Lax). State-changing requests must send the header `X-Requested-With: radio`
(CSRF guard). The native apps send their session as `Authorization: Bearer <sessionToken>`
instead (see "Native apps"); such a request ignores cookies and needs no CSRF header. Ids are UUID strings. Times are RFC 3339 UTC. Money is integer cents.
Months are `YYYY-MM`.

Errors: `{"error":{"code":"...","message":"..."}}` with status 400, 401 `unauthenticated`,
402 `membership_required`, 403 `forbidden` or `confirmation_required`, 404 `not_found`, 409 `conflict`, 422 `invalid`, 429 `rate_limited`.

Lists return `{"items":[...],"next":"cursor-or-empty"}` and accept `?cursor=&limit=`.

Guards: **public**, **user** (signed in), **member** (active membership), **artist**, **admin**.

## Site, sign-in and accounts — `internal/accounts`, `internal/mail`

No passwords exist. An account is one verified email address. People sign in with a one-time
emailed link, or with Google, Discord or Apple when configured. The first sign-in by a new
verified address creates the account.

| Route | Guard | Body → Response |
| --- | --- | --- |
| `GET /api/site` | public | → `Site` (includes `signInMethods`) |
| `GET /api/site/brand/{file}` | public | logo, icon, link-preview image from `BRAND_ASSETS_DIR` |
| `GET /manifest.webmanifest` | public | Web app manifest for installing the site: `SITE_NAME`, `SITE_TAGLINE`, `BRAND_ACCENT_COLOR` and icons |
| `GET /app-icon-192.png`, `/app-icon-512.png`, `/apple-touch-icon.png` | public | The brand file `icon-192.png`, `icon-512.png` or `apple-touch-icon.png` (302 to it), else a plain generated icon: a white record on the accent colour |
| `POST /api/auth/email/start` | public | `{email,next?,app?}` → 202 always (never reveals whether the address has an account). `app: true` also emails a 6-digit code (404 when app sign-in is off) |
| `POST /api/auth/email/finish` | public | `{token}` → `{me: Me, purpose, next}` (sets the cookie for `sign_in`). From an app: `{email, code, app: true, device?}` → `AppSession`; 422 `invalid` for a wrong, used or expired code, whether or not the address has an account |
| `GET /api/auth/oauth/{provider}/start` | public | `?next=&link=1` → 302 to Google, Discord, Apple or Twitch; 404 when not configured. From an app: `?app=1&code_challenge=&code_challenge_method=S256` (422 without a valid S256 challenge, or with `link=1`) |
| `GET /api/auth/oauth/{provider}/callback` | public | → 302 to `next`, to `/auth/welcome` for a new account, or to `/auth/error?code=...`. Started by an app: → 302 to `APP_AUTH_CALLBACK_SCHEME://auth/callback?code=...` or `?error=<the same codes>` (a new account still goes to `/auth/welcome` in the sheet) |
| `POST /api/auth/oauth/apple/callback` | public, no CSRF header | Apple's `form_post` → 303 to the same address as a GET (the answer is kept in a two-minute signed cookie) |
| `GET /api/auth/signup` | public, sign-up cookie or `X-Signup-Ticket` | → `{provider, email, name, app?}`; 404 with no sign-up in progress. `app: true` when an app started it |
| `POST /api/auth/signup` | public, sign-up cookie or `X-Signup-Ticket` | `{email, device?}` → `{me, purpose: 'sign_up', next}` (account created, cookie set) for the provider's address; from the app's sheet `{appRedirect}`; with a ticket `AppSession`. 202 `{sentTo}` for another address (`{sentTo, code: true}` from an app: a code is emailed instead of a link); 409 if it has an account |
| `POST /api/auth/signup/code` | public, app sign-up | `{email, code, device?}` → `{appRedirect}` (sheet) or `AppSession` (ticket); 422 for a wrong code; 404 with no app sign-up in progress |
| `POST /api/auth/app/exchange` | public | `{code, codeVerifier, device?}` → `AppSession`; 400 `invalid_grant` when the code is unknown, used, older than 60 s or the verifier does not match; 404 when app sign-in is off |
| `POST /api/auth/apple/native` | public | `{identityToken, authorizationCode, nonce, fullName?: {givenName, familyName}, device?}` → `AppSession`, or 202 `{signup: {provider:'apple', email, name, ticket}}` for a new account; 401 when Apple's token does not check out; 422 `email_unverified`; 502 when Apple cannot be reached; 404 unless `APPLE_BUNDLE_IDS` and the Apple key are set |
| `POST /api/auth/logout` | user | → 204 |
| `POST /api/auth/confirm/start` | user | → 202; emails a link that marks this session freshly confirmed |
| `GET /api/me` | public | → `Me` (`user:null` when signed out) |
| `PATCH /api/me` | user | `{displayName?}` → `Me` |
| `DELETE /api/me` | user, fresh | → 204 (cancels the membership, removes personal data, keeps ledger rows) |
| `POST /api/me/email` | user, fresh | `{newEmail}` → 202; sends a link to both the old and the new address |
| `GET /api/me/identities` | user | → `{items: Identity[]}` |
| `DELETE /api/me/identities/{provider}` | user | → 204; 409 `conflict` when it is the last one |
| `GET /api/me/sessions` | user | → `{items: Session[]}` |
| `DELETE /api/me/sessions/{id}` | user | → 204 |
| `POST /api/artist` | user | `{name,slug,acceptTerms:true}` → `ArtistProfile` (creates the artist role) |
| `GET /api/artist` | artist | → `ArtistProfile` |
| `PATCH /api/artist` | artist | `{name?,bio?,links?,twitchTier?,patreonMinCents?}` → `ArtistProfile`; 409 when `twitchTier` is set with no Twitch account linked, or `patreonMinCents` with no Patreon creator page linked |
| `GET /api/me/patreon/memberships` | user | → `PatreonMemberships` (as last checked) |
| `POST /api/me/patreon/memberships/refresh` | user | → `PatreonMemberships`, checked again now (at most once a minute); 409 without Patreon permission |
| `GET /api/artist/twitch/channel` | artist | → `{login, displayName, url}` of the artist's own Twitch channel, asked of Twitch each time, for adding it to their links; 409 when Twitch is not linked with permission to ask; 502 when Twitch cannot be reached |
| `GET /api/artist/patreon/tiers` | artist | → `{items: PatreonTier[]}` from the artist's Patreon page; 409 when Patreon is not linked or has no creator page; 502 when Patreon cannot be reached |
| `GET /api/me/twitch/subscriptions` | user | → `TwitchSubscriptions` (as last checked) |
| `POST /api/me/twitch/subscriptions/refresh` | user | → `TwitchSubscriptions`, checked again now (at most once a minute; sooner returns the last check); 409 without Twitch permission |
| `GET /api/admin/audit` | admin | list of `AuditEntry` |
| `POST /api/ses/notifications` | public | SNS-signed bounce and complaint notifications; no CSRF header |

### Native apps

`type AppSession = { sessionToken: string; me: Me }`. `sessionToken` is the session's secret (what
a browser keeps in the cookie). The app stores it in the keychain and sends it as
`Authorization: Bearer <sessionToken>` on every `/api` request. A bearer request ignores cookies
and needs no `X-Requested-With`: a browser cannot attach that header to a cross-site request
without a CORS preflight, which the API never allows. A token that is not a live session is 401
`unauthenticated` with `WWW-Authenticate: Bearer`, on any route, so the app knows to sign in
again. Requests without a session, such as the sign-in routes below, still send
`X-Requested-With: radio`. App sessions are ordinary sessions: they slide like browser sessions
(`SESSION_TTL`), are listed by `GET /api/me/sessions` under the device name the app gave, and end
with `POST /api/auth/logout` or `DELETE /api/me/sessions/{id}`.

Sign-in with a provider, in the system's sign-in sheet (`ASWebAuthenticationSession`, which keeps
its own cookies):

1. The app makes a PKCE verifier (43–128 characters) and opens
   `/api/auth/oauth/{provider}/start?app=1&code_challenge=<base64url sha256 of it>&code_challenge_method=S256`
   in the sheet, with the callback scheme `APP_AUTH_CALLBACK_SCHEME`.
2. On success the sheet ends at `SCHEME://auth/callback?code=...`; on failure at
   `SCHEME://auth/callback?error=...` with the `/auth/error` codes (`invalid_state`,
   `provider_denied`, `provider_error`, `email_unverified`, `conflict`, `not_linked`,
   `server_error`).
3. The app posts `{code, codeVerifier, device}` to `POST /api/auth/app/exchange` within 60 seconds.
   The code works once, and a wrong verifier uses it up.

A first sign-in shows `/auth/welcome` inside the sheet. Keeping the provider's address creates the
account and the page sends the sheet to the callback URL (`appRedirect`). Choosing another address
emails a **6-digit code** to it instead of a link, since a link would open in the mail app or the
browser and not in the sheet; the code is typed into the same page, which holds the sign-up
cookie (`POST /api/auth/signup/code`), so it cannot attach the provider account to someone
else's. Linking a provider to an existing account (`link=1`) is done on the website.

Email from an app: `POST /api/auth/email/start {email, app: true}` sends a link (for the website)
and a 6-digit code. `POST /api/auth/email/finish {email, code, app: true, device}` returns an
`AppSession`. A code lasts 10 minutes, works once, and stops working after 5 wrong tries (each
wrong try counts against every live code for the address). The start route's limits apply
(`checkLimits`: per address and per IP per hour), and the answers are the same whether or not the
address has an account.

Sign in with Apple, natively: the app asks Apple with `nonce = hex(sha256(rawNonce))` and the
`fullName` and `email` scopes, then posts the identity token, the authorization code, the raw
nonce and the name to `POST /api/auth/apple/native`. The server checks the identity token's
signature against Apple's published keys, its issuer (`https://appleid.apple.com`), audience (one
of `APPLE_BUNDLE_IDS`), expiry and nonce, exchanges the code for Apple's tokens (kept to revoke
them later), and signs in by Apple's `sub`, then by the verified address (private relay addresses
count as verified). A new account answers 202 with a sealed `ticket`, valid 30 minutes: the app
shows the same confirmation (keep the address, or type another and then the emailed code), sending
`X-Signup-Ticket: <ticket>` to `GET /api/auth/signup`, `POST /api/auth/signup` and
`POST /api/auth/signup/code`, which then answer with an `AppSession`. Apple sends the name only on
the first authorisation; the app must pass it then.

Deleting the account (`DELETE /api/me`, which needs a fresh confirmation: `POST
/api/auth/confirm/start` emails a link that confirms the app's session too) revokes Apple's tokens,
as does removing the Apple identity.

Emailed links point at the single-page app, `PUBLIC_BASE_URL/auth/link?token=...`, which posts
the token to `POST /api/auth/email/finish`. A GET never consumes a token, so mail scanners that
prefetch links cannot use it up. `purpose` in the response is `sign_in`, `confirm`,
`email_change_old`, `email_change_new` or `sign_up`; an email change takes effect once both of its links
have been used (the response for the first carries `pending: true`).

Routes marked **fresh** return 403 `confirmation_required` unless this session used a `confirm`
link within the last few minutes. The front end then calls `POST /api/auth/confirm/start`, tells
the person to check their email, and retries after the link is opened.

With `DEV_MODE=true` every session counts as freshly confirmed, so fresh routes never answer
`confirmation_required`, and `POST /api/me/email` changes the address at once and answers 200
`{me}` instead of sending the two links (202).

`POST /api/auth/email/finish` returns 422 `invalid` for an unknown, used or expired token.
`POST /api/auth/confirm/start` accepts an optional `{next}`. Provider failures redirect to
`/auth/error?code=` with one of `invalid_state`, `provider_denied`, `provider_error`,
`email_unverified`, `conflict`, `unauthenticated`, `not_linked`, `server_error`. A new account made by email link
has an empty display name; the front end prompts for one.

Linking: `GET /api/auth/oauth/{provider}/start?link=1` while signed in attaches that provider to
the current account. A Google or Discord sign-in is accepted only when the provider reports the
email as verified; it signs in to the account linked to that provider identity, else attaches to
the account with that address.

New accounts from Google or Discord: when neither matches, nothing is created. The callback sets a
signed `radio_signup` cookie (path `/api/auth`, 30 minutes) and redirects to `/auth/welcome`, which
reads `GET /api/auth/signup` and lets the person keep the provider's address or type another.
Keeping it creates the account at once. Another address gets a `sign_up` link; it finishes only in
the browser holding the cookie (422 `invalid` elsewhere), and never attaches the provider to an
existing account.

Twitch never creates or matches an account: it signs in only to an account it was linked to,
otherwise the callback redirects to `/auth/error?code=not_linked`.

Patrons: Patreon is linked from the account page (`start?link=1`, which asks for `identity`,
`identity.memberships` and `campaigns`). It is never a way to sign in: `start` without `link=1`
is 404, `Site.signInMethods` never lists it, and removing it is always allowed. Its tokens are
kept encrypted like Twitch's. An artist whose linked Patreon account has a creator page turns
access on with `PATCH /api/artist {patreonMinCents}`: 1 lets in any paying patron, a larger
amount is the lowest pledge in cents (the front end offers the page's tiers, from
`GET /api/artist/patreon/tiers`, as amounts). `null` turns it off, and so does unlinking Patreon.

Profile links: up to 10, each an `http` or `https` address of at most 500 characters with a label of
at most 40. The server works out each link's `platform` from its address whenever it is shown (it is
never stored, and is ignored when sent). A link to a known platform may have an empty label, which
is saved as the platform's name; a `website` link needs a label.

```ts
type Platform = 'twitch'|'youtube'|'instagram'|'tiktok'|'bandcamp'|'soundcloud'|'spotify'|'bluesky'|'website'
type ProfileLink = { label: string; url: string; platform: Platform }
```
A release can override it: `patreonMinCents` 0 for members only, or an amount; `null` uses the
artist's rule. Only active patrons count (`patron_status` `active_patron`, not a free trial), at
the amount their current payment covers: a declined payment loses access. One call to Patreon
returns all of a listener's memberships; it is made after linking, on refresh, and at play time
when the last answer is over an hour old (five minutes when it was "no").

Twitch subscriber access: linking or signing in with Twitch asks for `user:read:subscriptions` and
`user:read:follows`, and keeps the Twitch tokens (encrypted) so the site can ask Twitch whether the
listener subscribes to an artist's channel. `Me.user.twitch.canCheckSubscriptions` is false for an
account linked before this, or whose tokens stopped working: linking Twitch again
(`start?link=1`) grants the permissions. An artist turns access on with `PATCH /api/artist
{twitchTier: 1|2|3}`, the lowest Twitch tier that unlocks their music; the channel is the Twitch
account linked to the artist's own account. `null` turns it off, and so does unlinking Twitch.
A release can override it: `twitchTier` 1–3, or 0 for members only; `null` uses the artist's
default. A track in no release uses the default. After a link or sign-in the site checks the channels
the listener follows on Twitch; `TwitchSubscriptions` lists the artists found. At play time a
check older than an hour is made again for that artist.

```ts
type Site = { name: string; tagline: string; baseUrl: string; supportEmail: string;
  copyrightEmail: string; legalEntityName: string; accentColor: string;
  logoUrl: string; iconUrl: string; mediaBaseUrl: string; termsVersion: string;
  signInMethods: ('email'|'google'|'discord'|'twitch')[]; minimumAge: number;
  patreon: boolean;           // Patreon is configured: accounts may link it for patron access
  lyricsAutoSync: boolean;    // LYRICS_SYNC_MODEL is set: artists may sync lyrics automatically
  membershipPriceCents: number | null; currency: string }
type Me = { user: null | { id: string; email: string; displayName: string; isAdmin: boolean;
  artistId: string | null; membership: Membership | null; freshUntil: string | null;
  twitch: null | { canCheckSubscriptions: boolean };  // null: no Twitch account linked
  patreon: null | { canCheckMemberships: boolean } } }  // null: no Patreon account linked
type Membership = { status: 'incomplete'|'active'|'past_due'|'canceled'; active: boolean;
  currentPeriodEnd: string | null; cancelAtPeriodEnd: boolean }
type Identity = { provider: 'email'|'google'|'discord'|'twitch'|'patreon'; linkedAt: string }
type Session = { id: string; device: string; createdAt: string; lastUsedAt: string; current: boolean }
type ArtistProfile = { id: string; slug: string; name: string; bio: string;
  links: ProfileLink[]; imageUrl: string | null; termsAcceptedAt: string | null;
  stripeConnected: boolean; payoutsEnabled: boolean; payoutsPaused: boolean;
  twitchLinked: boolean;          // the account has a Twitch account linked
  twitchTier: 1 | 2 | 3 | null;   // lowest tier that unlocks the music; null: subscriber access off
  patreonLinked: boolean;         // the account has a Patreon account linked
  patreonMinCents: number | null } // lowest pledge that unlocks the music (1: any paying patron); null: off
type PatreonTier = { id: string; title: string; amountCents: number }
type PatreonMemberships = { items: { artist: ArtistCard; amountCents: number }[];
  checkedAt: string | null }  // artists with patron access whose page the listener actively supports
type TwitchSubscriptions = { items: { artist: ArtistCard; tier: 1 | 2 | 3 }[];
  checkedAt: string | null }  // the latest check, null before the first
type AuditEntry = { id: number; actor: string; actorUserId: string | null; action: string;
  subjectType: string; subjectId: string; details: object; createdAt: string }
```

## Catalog — `internal/catalog`

| Route | Guard | Body → Response |
| --- | --- | --- |
| `GET /api/artists` | public | `?q=` → list of `ArtistCard` |
| `GET /api/artists/{slug}` | public | → `ArtistPage` |
| `GET /api/releases/{id}` | public | → `Release` |
| `GET /api/tracks/{id}` | public | → `Track` |
| `GET /api/tracks/{id}/lyrics` | public | → `Lyrics`; 404 `not_found` when the track has none or the public cannot see it |
| `GET /api/browse/recent` | public | `?genre=` → list of `Release`, newest first; only that genre's when given (422 for an id not in `GET /api/genres`) |
| `GET /api/search` | public | `?q=` → `SearchResults`: up to 8 artists, 8 releases and 20 tracks the public can see, best match first. Case and accents are ignored and small typos forgiven. A query under 2 characters finds nothing |
| `GET /api/genres` | public | → `{items: GenreCount[]}`: the fixed genre list, in display order, with how many public releases each has |
| `GET /api/artist/releases` | artist | list of `Release` (own, including non-live tracks) |
| `POST /api/artist/releases` | artist | `{title,kind,releaseDate?,twitchTier?,patreonMinCents?,genres?,publishAt?}` → `Release` |
| `PATCH /api/artist/releases/{id}` | artist | `{title?,kind?,releaseDate?,twitchTier?,patreonMinCents?,genres?,publishAt?,upc?}` → `Release`. `upc` is the 12 or 13 digits of a UPC or EAN barcode, check digit verified; null or "" clears it. `genres` replaces the list; `[]` clears it. `publishAt: null` publishes now (a scheduled release then counts as out from now); a time schedules it, 409 when the release is already out |
| `DELETE /api/artist/releases/{id}` | artist, fresh | → 204 |
| `GET /api/artist/tracks` | artist | list of `Track` (own, every status, including tracks with no release) |
| `GET /api/artist/tracks/{id}` | artist | → `Track` (own, any status; used to poll conversion) |
| `POST /api/artist/tracks` | artist | `{title,releaseId?,position?,credits?}` → `Track` (status `pending_upload`) |
| `PATCH /api/artist/tracks/{id}` | artist | `{title?,releaseId?,position?,credits?,isrc?}` → `Track`. `isrc` may have dashes or spaces and is stored as 12 characters; null or "" clears it; 409 when a track still on the site has it |
| `DELETE /api/artist/tracks/{id}` | artist, fresh when the track is live | → 204 |
| `POST /api/artist/tracks/{id}/single` | artist | `{title?,releaseDate?}` → `Release`: a new single holding just this track, titled like it unless `title` is given; the track's own artwork moves to the release. 409 when the track is already in a release or was taken down |

```ts
type ArtistCard = { id: string; slug: string; name: string; imageUrl: string | null }
type ArtistPage = ArtistCard & { bio: string; links: ProfileLink[]; releases: Release[];
  imageColor?: string; // a representative colour of the photo imageUrl shows, `#rrggbb`, like Release.artworkColor
  tracks: Track[];   // live tracks that are in no release
  genres: string[];  // genre ids of the artist's releases, most used first
  upcoming: Upcoming[] } // the artist's scheduled releases, soonest first, without tracks
type Upcoming = { id: string; title: string; kind: 'album'|'ep'|'single'; artworkUrl: string | null;
  artworkColor?: string;             // see Release
  publishAt: string }
type Release = { id: string; artist: ArtistCard; title: string; kind: 'album'|'ep'|'single';
  artworkUrl: string | null; releaseDate: string | null; tracks: Track[];
  artworkColor?: string;             // a representative colour of the artwork, `#rrggbb`, absent when there is no artwork or it has not been worked out yet
  twitchTier: 0 | 1 | 2 | 3 | null;  // Twitch subscriber access: 0 members only, null the artist's default
  patreonMinCents: number | null;    // patron access: 0 members only, null the artist's rule
  genres: string[];                  // up to 3 genre ids, each once, in the artist's order (422 otherwise)
  publishAt: string | null }         // when a scheduled release goes public; null once out or if not scheduled
type Genre = { id: string; name: string }
type GenreCount = Genre & { releases: number }
type SearchResults = { artists: ArtistCard[]; releases: Release[]; tracks: Track[] }
type Track = { id: string; artist: ArtistCard; releaseId: string | null; title: string; position: number;
  durationMs: number; credits: {role: string; name: string}[];
  status: 'pending_upload'|'processing'|'live'|'failed'|'taken_down'
    | 'held';                          // converted, waiting for an admin: it sounds like another artist's or a taken-down track
  previewUrl: string | null;
  artworkUrl: string | null;  // the track's own artwork if it has one, else its release's
  artworkColor?: string;      // a representative colour of the artwork artworkUrl shows, `#rrggbb`, absent when there is no artwork or it has not been worked out yet
  ownArtwork: boolean;        // whether artworkUrl is the track's own
  hasLyrics: boolean }        // whether GET /api/tracks/{id}/lyrics has lyrics
type LyricLine = { text: string;   // "" is a gap between verses; see markings below
  timeMs: number | null }          // when the line starts, from the start of the track
type Lyrics = { lines: LyricLine[];
  synced: boolean }                // every sung line has a time, so players highlight along
```
Lines keep the markings song-writing tools such as Suno use, as typed. A line of only `[tags]`
(`[Chorus]`, `[Verse 2] [Female vocals]`) labels a section: it is not sung and has no time. `[cues]` inside
a line (`[whispered] I know`) are not sung; `(parentheses)` are backing vocals and are sung. Automatic
sync leaves section labels and cues out of both the recognition prompt and the matching, and suggests no
time for a section label (`sure: true`).
Artists manage lyrics with `GET`, `PUT {lines}` (→ `Lyrics`) and `DELETE` (→ 204) on
`/api/artist/tracks/{id}/lyrics`, for their own tracks whatever their status. `PUT` trims each line, drops
times on blank lines and section labels, drops blank lines at either end, and answers 422 `invalid` when there are no lines,
more than 500 lines, a line over 300 characters, more than 20,000 characters, or a time that is negative,
earlier than a line above it, or more than 5 s past the end of the track. The 30-second preview starts at
0:00, so lyric times line up with previews too.

Automatic sync (media; only when `Site.lyricsAutoSync`): the worker listens to the track and suggests
line starts, which the editor applies and the artist checks before saving.

| Route | Guard | Body → Response |
| --- | --- | --- |
| `POST /api/artist/tracks/{id}/lyrics/autosync` | artist (own, live track) | `{lines: string[]}` → 202 `Autosync`. 503 `unavailable` when off, 409 when the track is not live, 422 with no sung words (section labels and cues do not count) or a track over 30 min, 429 after 20 requests in 24 h. A newer request replaces one still waiting |
| `GET /api/artist/tracks/{id}/lyrics/autosync` | artist (own) | → the newest `Autosync`; 404 when there has been none |

```ts
type Autosync = { status: 'queued'|'running'|'done'|'failed';
  source: 'artist'|'tags';                   // tags: the site asked, for lyrics found in the upload
  lines: string[];                           // the lines sent, trimmed
  suggestions?: { timeMs: number | null;     // one per line, when done; null: not found
                  sure: boolean }[];         // false: ask the artist to check it
  error?: string;                            // when failed, for the artist
  requestedAt: string; finishedAt?: string }
```

Lyrics from the upload's tags (media). Conversion reads the uploaded file's tags with ffmpeg (`lyrics`,
then `lyrics-eng`, the name ffmpeg gives an English ID3 USLT frame, then any other `lyrics-XXX`, then
`unsyncedlyrics`) and turns the text into lines: LRC times are kept (all dropped when they go
backwards), LRC header tags are skipped, runs of blank lines become one gap, and a section label glued to
the end of a line, the way Suno writes them (`no more waiting time[Verse 1]`), moves to its own line after
a gap. Lyrics with no sung line, or over the limits of saved lyrics, are not kept. They are kept only
while the track has no lyrics, and never published: listeners see them once the artist saves them through
`PUT /api/artist/tracks/{id}/lyrics`, which confirms them; until then they can be dismissed. A new upload
replaces them and offers them again even if dismissed. A file whose tags cannot be read converts as usual.
When the track goes live (or an admin releases a held upload), the site asks for an automatic sync of
them (`source: 'tags'`) when syncing is on, the lyrics lack times, the track is at most 30 min and the
words are within the alignment limit. Such requests do not count towards the artist's 20 a day.

| Route | Guard | Body → Response |
| --- | --- | --- |
| `GET /api/artist/lyrics/to-confirm` | artist | → `{items: LyricsToConfirm[]}`: lyrics found in the artist's uploads, not dismissed, whose track has no lyrics and is not withdrawn or taken down; newest first, at most 200 |
| `GET /api/artist/tracks/{id}/lyrics/from-tags` | artist (own) | → `TagLyrics`; 404 when none wait (none found, dismissed, or the track has lyrics) |
| `DELETE /api/artist/tracks/{id}/lyrics/from-tags` | artist (own) | → 204: dismissed. 404 when none wait |

```ts
type TagLyrics = { lines: LyricLine[]; synced: boolean }   // as Lyrics; synced: every sung line has a time
type LyricsToConfirm = TagLyrics & { track: Track; foundAt: string;
  autosync: Autosync | null }                // the track's newest sync, whoever asked
```
Scheduled releases: `publishAt` (RFC 3339, in the future, at most a year ahead, kept to the minute;
422 otherwise) hides a release and its tracks from the public until that time: public routes, search,
genre counts, favorites, playlists and play all treat them as not there (404 where a route names one),
while the artist sees them, can play them and can read their lyrics. The public artist page lists them
under `upcoming`. Recent releases are ordered by when they came out (`publishAt`, else when created).
`releaseDate` stays the date shown on the release and is independent of `publishAt`.

Public routes return only `live` tracks. Deleting a track or release withdraws it (`deleted_at`): the row
is kept for the ledger and hidden from every route.

## Library — `internal/library`

Each signed-in user's favorite tracks and playlists. They are private to their owner. Any signed-in
user may keep them; playing them goes through `POST /api/play/{trackId}` as usual, so a listener
without a membership hears previews and plays count toward artists' earnings in the normal way.
Only tracks the public can see are returned: a track that is withdrawn, taken down or whose artist
is suspended drops out of every list here quietly (its row is kept and comes back if the track does).
Deleting the account deletes its favorites and playlists.

| Route | Guard | Body → Response |
| --- | --- | --- |
| `GET /api/me/favorites` | user | list of `Track`, newest favorite first |
| `GET /api/me/favorites/ids` | user | → `{ids: string[]}`: every favorite track id, for marking hearts |
| `PUT /api/me/favorites/{trackId}` | user | → 204, also when already a favorite. 404 when the public cannot see the track; 409 `conflict` past 5,000 favorites |
| `DELETE /api/me/favorites/{trackId}` | user | → 204, also when not a favorite |
| `GET /api/me/playlists` | user | list of `PlaylistSummary`, most recently changed first |
| `POST /api/me/playlists` | user | `{name, trackIds?}` → `Playlist`. 409 past 200 playlists |
| `GET /api/me/playlists/{id}` | user | → `Playlist`; 404 for anyone else's |
| `PATCH /api/me/playlists/{id}` | user | `{name}` → `Playlist` |
| `DELETE /api/me/playlists/{id}` | user | → 204 |
| `POST /api/me/playlists/{id}/items` | user | `{trackIds}` → `Playlist`: appended in the order given; a track may appear more than once. 422 when any track is not visible; 409 past 1,000 items |
| `DELETE /api/me/playlists/{id}/items/{itemId}` | user | → `Playlist` |
| `PUT /api/me/playlists/{id}/order` | user | `{itemIds}` → `Playlist`: the playlist's shown items, each once, in their new order. 422 otherwise |

A name is 1 to 100 characters after trimming (422 otherwise). Adding, removing, reordering and
renaming update `updatedAt`.

```ts
type PlaylistSummary = { id: string; name: string;
  trackCount: number; durationMs: number;    // of the tracks shown
  artworkUrls: string[];                     // up to 4 different covers, from the first tracks
  createdAt: string; updatedAt: string }
type Playlist = PlaylistSummary & { items: { id: string; track: Track }[] }  // in playlist order
```

## Access grants and codes — `internal/access`

An artist can let listeners whose support the site can't check (YouTube channel members, Kick
subscribers, a mailing list) play their music in full without a membership. Like Twitch subscriber
and Patreon access, it covers that artist's music only, and those plays are not paid from
memberships: they count under `invitedPlays` on the dashboard.

| Route | Who | Body / result |
| --- | --- | --- |
| `GET /api/artist/access/codes` | artist | → `{items: AccessCode[]}`, newest first, at most 200 |
| `POST /api/artist/access/codes` | artist | `{label?, maxUses, accessDays, expiresAt}` → `AccessCode`. 409 with 20 open codes |
| `DELETE /api/artist/access/codes/{id}` | artist | → `AccessCode`; also ends the access the code gave |
| `GET /api/artist/access/grants[?ended=1]` | artist | → `{items: AccessGrant[]}`, live ones (or all), newest first, at most 500 |
| `POST /api/artist/access/grants` | artist | `{emails: string[] (1–100), note?, expiresAt}` → `{added, updated}`. 409 past 1,000 live addresses |
| `DELETE /api/artist/access/grants/{id}` | artist | 204 |
| `POST /api/me/access/redeem` | user | `{code}` → `MyAccess`. 404 `not_found` for a wrong, used-up, expired or revoked code; 429 after 10 wrong codes in an hour; 409 for the artist's own code |
| `GET /api/me/access` | user | → `{items: MyAccess[]}`: artists the listener can hear in full through a grant |

```ts
type AccessCode = { id: string; code: string;      // "ABCDE-FGHJK": 10 characters, no 0 O 1 I L
  label: string; maxUses: number; uses: number;
  accessDays: number;                               // how long access lasts from redeeming, 1–365
  expiresAt: string;                                // last moment it can be redeemed, at most a year ahead
  revokedAt: string | null; createdAt: string;
  state: 'open' | 'used_up' | 'expired' | 'revoked' }
type AccessGrant = { id: string;
  email: string | null;          // a grant by address
  code: string | null; codeLabel: string | null; // a redeemed code: the listener's address is not shown
  note: string; expiresAt: string; revokedAt: string | null; createdAt: string }
type MyAccess = { artist: ArtistCard; expiresAt: string }
```

- Codes are redeemed in any case, with or without spaces or the dash. Redeeming a code again
  returns the same access without using it up.
- A grant by address takes effect for whoever signs in with that address, now or later; the answer
  never says whether an account exists. Granting an address again moves its expiry.
- `expiresAt` values are RFC 3339, in the future and at most a year ahead (422 otherwise).
- Grants cover all of the artist's music, including releases marked members-only for Twitch or
  Patreon.

### Standard identifiers

`Track.isrc` (12 characters, no dashes) and `Release.upc` (12 or 13 digits) are left out of the
JSON when not set. They are the groundwork for DDEX: sales and usage reports and delivery to stores
need them, and the site does not issue either; artists get them from a distributor or their
national ISRC agency. The reports themselves are not built.

## Stations — `internal/stations`

Endless radio from a starting point. Tracks sharing the most genres with the seed come first,
tracks the listener gave a thumbs up are favoured, and their thumbs-down tracks, what they played
in the last 6 hours and what the station already queued are left out. No artist plays twice in a
row and at most 3 per batch while there is a choice; each batch keeps 3 places for tracks sharing no
genre with the seed, and when close matches run out the station widens to any public track.
A track station's first batch always starts with that track, even one the listener just played.
When a small catalogue has nothing left, recent plays come back in, then anything but the last 20
tracks the station queued, so a station only ends when the site has 20 tracks or fewer.
Plays from a station count like any other. Listener-behaviour matching is not built: the thumbs
are collected for it, and the admin data page shows how much listening there is to work with.

| Route | Who | Body / result |
| --- | --- | --- |
| `POST /api/stations/next` | anyone | `{seed: 'track:<id>'|'artist:<slug>'|'release:<id>'|'genre:<id>', exclude?: string[]}` → `StationBatch` of up to 20. Send everything already queued in `exclude` (the last 500 count). A track station's first batch starts with that track. 404 for a seed the public can't see |
| `PUT /api/me/ratings/{trackId}` | user | `{rating: 1 | -1 | 0}` → 204; 0 clears it |
| `GET /api/me/ratings?ids=a,b` | user | → `{ratings: {[trackId]: 1 | -1}}` for up to 100 tracks; unrated tracks are absent |
| `GET /api/admin/stations/data` | admin | → `{days: 90, members, plays, skips, ratings, tracksWithListeners, minListeners: 20, behaviourMatching: false}`, over the last `days`: members with a counted play, counted plays, plays ended within 30 seconds (skips), thumbs given, and tracks that at least `minListeners` different members played |

```ts
type StationBatch = { seed: { kind: 'track'|'artist'|'release'|'genre'; id: string; title: string;
    genres: string[] };
  items: { track: Track;
    reason: { kind: 'seed' | 'shared_genres' | 'liked' | 'discovery'; genres?: string[] } }[] }
```

## Media — `internal/media`

| Route | Guard | Body → Response |
| --- | --- | --- |
| `GET /api/artist/limits` | artist | → `UploadLimits` |
| `POST /api/artist/tracks/{id}/upload` | artist | `{contentType,sizeBytes}` → `{uploadUrl,method:'PUT',headers,expiresAt}` one-time R2 link. 422 over the file size limit; 409 `storage_full` when the file doesn't fit the artist's storage |
| `POST /api/artist/tracks/{id}/upload/complete` | artist | → `Track` (status `processing`; conversion job enqueued). Checks the limits again |
| `GET /api/admin/artists/{slug}/limits` | admin | → `AdminLimits` |
| `GET /api/admin/duplicates` | admin | → `{items: UploadMatch[]}`: held uploads, oldest first |
| `POST /api/admin/duplicates/{id}/resolve` | admin | `{action:'release'|'reject', note?}` → 204. `release` publishes the upload; `reject` takes it down and counts a strike against its artist, like an upheld notice. 409 once decided |
| `PUT /api/admin/artists/{slug}/limits` | admin | `LimitsOverride` → `AdminLimits`. Replaces the artist's overrides; `{}` returns them to the site settings |
| `POST /api/artist/releases/{id}/artwork` | artist | `{contentType,sizeBytes}` → upload link as above, plus `key` |
| `POST /api/artist/releases/{id}/artwork/complete` | artist | `{key}` → `{artworkUrl, artworkColor?}` |
| `POST /api/artist/tracks/{id}/artwork` | artist | `{contentType,sizeBytes}` → upload link as above, plus `key` |
| `POST /api/artist/tracks/{id}/artwork/complete` | artist | `{key}` → `Track` (`ownArtwork: true`) |
| `DELETE /api/artist/tracks/{id}/artwork` | artist | → `Track`, showing its release's artwork again |
| `POST /api/artist/image` | artist | `{contentType,sizeBytes}` → upload link as above, plus `key` |
| `POST /api/artist/image/complete` | artist | `{key}` → `{imageUrl, imageColor?}` |
| `POST /api/play/{trackId}` | member, the track's artist, a Twitch subscriber at the release's tier, a patron pledging enough, or a listener the artist gave access (never credited) | `{device?}` → `PlayGrant` (402 for anyone else) |
| `POST /api/play/sessions/{id}/heartbeat` | as for play | `{positionMs,segment}` → `{token?,segmentToken?,expiresAt?}` (new tokens when near expiry) |
| `POST /api/play/sessions/{id}/end` | as for play | → 204 |

Duplicate check: while converting, the worker fingerprints the first two minutes of each upload with
Chromaprint (`fpcalc`) and compares it with the site's own tracks, taken-down ones included. A close
match with another artist's track, or with any taken-down track, leaves the upload `held` instead of
`live`; matches with the artist's own tracks pass (remasters, alternate versions). Nothing is sent
to an outside service. If `fpcalc` fails, the track is published unchecked and the error is logged.

Upload limits: the largest audio file (`UPLOAD_MAX_MB`), the longest track (`UPLOAD_MAX_MINUTES`;
a longer one fails conversion), new tracks per day (`UPLOADS_PER_DAY`, checked when a track is created)
and storage. Storage counts each track's original file and, while it can be streamed, its converted
copies; a withdrawn track stops counting at once, a taken-down one keeps counting its original. It
starts at `STORAGE_BASE_MB` and grows by `STORAGE_MB_PER_1000_PLAYS` for every 1,000 counted plays
of the artist's music by paying members, up to `STORAGE_MAX_MB`. An admin can override each limit
per artist. Nothing published is removed when an artist is over a limit. Images don't count.

```ts
type UploadMatch = { id: string; track: MatchTrack;   // the held upload
  matched: MatchTrack;                                  // the track it sounds like
  score: number;                                        // 0.6–1, 1 identical
  reason: 'other_artist' | 'taken_down'; createdAt: string }
type MatchTrack = { id: string; title: string; status: Track['status']; previewUrl: string | null;
  artistId: string; artistSlug: string; artistName: string }
type UploadLimits = { maxFileBytes: number; maxMinutes: number; tracksPerDay: number;
  storageBytes: number;                 // the allowance
  storageSet: boolean;                  // fixed by an admin rather than earned
  tracksToday: number; usedBytes: number;
  unmeasured: number;                   // older files not measured yet (counted once measured)
  countedPlays: number;
  nextStepPlays: number | null;         // counted plays at which the allowance grows next
  nextStepBytes: number | null }        // the allowance then
type LimitsOverride = { maxFileMb?: number | null; maxMinutes?: number | null;
  tracksPerDay?: number | null; storageMb?: number | null; note?: string } // null: the site setting
type AdminLimits = { artist: string;   // the artist's name
  effective: Pick<UploadLimits, 'maxFileBytes'|'maxMinutes'|'tracksPerDay'|'storageBytes'|'storageSet'>;
  override: LimitsOverride; usedBytes: number }
type PlayGrant = { sessionId: string; playlistUrl: string; token: string;
  segmentToken: string;   // same session, track and expiry; only for segment URLs (native players)
  expiresAt: string; heartbeatSeconds: number }
```
Own music: an artist may play their own live tracks in full without a membership. Those
sessions are recorded like any other but credit nothing (`credited_seconds` stays 0), whether
or not the artist is also a member, so they never move money between artists.
Twitch subscribers: a listener with no active membership may play an artist's track when their
Twitch subscription to the artist's channel meets the tier for that track's release. Those
sessions credit nothing either: the artist is paid by Twitch. A listener who is a member plays
as a member, and is paid out as usual. Patrons are the same: a listener with no membership whose
active Patreon pledge to the artist meets the release's amount may play, and credits nothing.
Uploads: the PUT must send every header in `headers` and a body of exactly `sizeBytes`; the link lasts
15 minutes. Upload routes answer 503 when storage is not configured, 404 for a withdrawn track and
409 for a taken-down one.

Play sessions: heartbeat or end on another person's session is 404; a heartbeat on an ended session
is 409; 404 from a heartbeat means the track stopped being playable; 429 means too many simultaneous
sessions. The player must call `end` when it skips or stops, and start a new session to replay a track.
Edge Worker statuses: 401 missing or bad token, 403 token for another track, 429 with `Retry-After`.

The player loads `playlistUrl` with hls.js and sends `Authorization: Bearer <token>` on every
playlist, key and segment request to the edge Worker. It posts a heartbeat every
`heartbeatSeconds` while audio is actually playing. The server derives listening time from
heartbeat arrival times, not from `positionMs`.

Edge Worker (`MEDIA_BASE_URL`): `GET /hls/{trackId}/index.m3u8`, `/hls/{trackId}/key`,
`/hls/{trackId}/{segment}` need a token; `GET /previews/{trackId}.mp3` and `GET /art/{key}` are public.
Token: compact Ed25519 JWT (`alg: EdDSA`) with claims `iss` (PUBLIC_BASE_URL), `sub` (user id),
`sid` (play session id), `trk` (track id), `exp`, `iat`. A segment token has the same claims plus
`scp: "seg"`: the Worker accepts it only in a segment's URL (`?st=`), never as a bearer token, and
never accepts a play token in the URL.

Native players (AVPlayer). AVPlayer has no supported way to add headers to its requests, and its
resource loader cannot serve HLS media segments itself (it fails with `CoreMediaErrorDomain
-12881`; a redirect from the loader drops any `Authorization` header). So the app:

1. Plays `playlistUrl` with its scheme changed to a custom one, so an
   `AVAssetResourceLoaderDelegate` fetches the playlist and the key (`URI="key"`) itself, with
   `Authorization: Bearer <token>`.
2. Rewrites each segment URI in the playlist it hands to AVPlayer to the custom scheme too, and
   answers each segment request with a redirect to the real https URL plus `?st=<segmentToken>`,
   using the segment token current at that moment. AVPlayer then fetches the segment directly.
3. Swaps in the `token` and `segmentToken` a heartbeat returns. Tokens last `TOKEN_TTL` (20
   minutes); new ones come with the heartbeats from 5 minutes before expiry.
4. Keeps `AVPlayerItem.preferredForwardBufferDuration` at 30–60 seconds. Left alone, AVPlayer
   buffers a whole track at once and passes the Worker's segment burst on tracks over about three
   minutes; it ignores `Retry-After`, but recovers by itself before its buffer runs out.

Worker answers: 401 for a missing, bad or expired token (fetch the key or playlist again after a
renewal; a 401 on a segment makes AVPlayer reload the playlist, which goes through the loader);
403 for a token for another track or a token in the wrong place; 429 with `Retry-After` when
segments are pulled faster than they play. API answers for the session: 402 when the track needs
access the listener does not have, 404 when the track stopped being playable (stop), 409 from a
heartbeat when the session has ended (start a new one to play again), 429 for too many
simultaneous sessions. The session rules are the web player's: heartbeat every
`heartbeatSeconds` only while audio is actually playing (not while paused, buffering or
seeking-stalled), call `end` on stop or skip, and start a new session to replay a track.

## Billing — `internal/billing`

| Route | Guard | Body → Response |
| --- | --- | --- |
| `POST /api/billing/checkout` | user | → `{url}` Stripe Checkout for the membership |
| `POST /api/billing/portal` | user | → `{url}` Stripe customer portal |
| `POST /api/artist/connect` | artist | → `{url}` Stripe Connect Express onboarding link |
| `GET /api/artist/connect` | artist | → `{connected,payoutsEnabled,detailsSubmitted}` |
| `POST /api/stripe/webhook` | public | Stripe-signed; no CSRF header |
| `POST /api/admin/billing/reconcile` | admin | → 202 `{"queued":true}` (re-sync memberships and charges from Stripe; the failover step) |

Billing routes return 503 `billing_unconfigured` when no Stripe key is set, and checkout returns 409
`conflict` when the membership is already active. Stripe sends people back to these front-end paths:
`/membership?checkout=success`, `/membership?checkout=cancelled`, `/membership` (portal),
`/artist/payouts?connect=return` and `/artist/payouts?connect=refresh`.

## Payouts and reports — `internal/payouts`

| Route | Guard | Body → Response |
| --- | --- | --- |
| `GET /api/me/allocations` | user | `?month=` → `MemberMonth` ("where my fee went") |
| `GET /api/artist/dashboard` | artist | `?month=` → `ArtistDashboard` |
| `GET /api/artist/payouts` | artist | list of `Payout` |
| `GET /api/admin/months` | admin | list of `{month,closedAt,summary}` |
| `POST /api/admin/months/{month}/run` | admin | → 202 (enqueue the payout run for a past month) |
| `GET /api/admin/payouts` | admin | `?status=&month=` → list of `AdminPayout`, newest first |
| `POST /api/admin/payouts/{id}/resolve` | admin | `{outcome:'paid'|'failed',transferId?}` → `Payout` (settles a transfer whose outcome is unknown; `paid` needs `transferId`) |
| `GET /api/admin/flags` | admin | `?status=` → list of `FraudFlag` |
| `POST /api/admin/flags/{id}/resolve` | admin | `{outcome:'cleared'|'confirmed'}` → `FraudFlag` |

```ts
type MemberMonth = { month: string; closed: boolean; feeCents: number; processingCents: number;
  siteShareCents: number; distributedCents: number;
  artists: { artist: ArtistCard; seconds: number; amountCents: number }[] }
type ArtistDashboard = { month: string; closed: boolean; plays: number; listeners: number;
  seconds: number; earnedCents: number; heldCents: number; balanceCents: number;
  subscriberPlays: number;  // plays of 30 s or more by Twitch subscribers without a membership:
                            // not paid, and not in plays, listeners or seconds
  patronPlays: number;      // the same for patrons let in by Patreon
  invitedPlays: number;     // the same for listeners let in by the artist's access grants and codes
  tracks: { trackId: string; title: string; plays: number; seconds: number }[];
  history: { month: string; earnedCents: number; listeners: number }[] }
type Payout = { id: string; month: string; amountCents: number; status: 'pending'|'paid'|'failed'; paidAt: string | null }
type AdminPayout = Payout & { artist: ArtistCard; needsReview: boolean; failureReason: string | null;
  stripeTransferId: string | null; createdAt: string }  // needsReview: pending for over 20 hours
type FraudFlag = { id: string; month: string; userId: string | null; artist: ArtistCard | null;
  reason: string; details: object; status: 'open'|'cleared'|'confirmed'; createdAt: string }
```

## Moderation — `internal/moderation`

| Route | Guard | Body → Response |
| --- | --- | --- |
| `POST /api/takedowns` | public | `{trackId,claimantName,claimantEmail,noticeText,swornStatement:true}` → 202 |
| `GET /api/admin/review` | admin | → `{takedowns, flags, payouts, heldUploads, newArtists}`: how many of each wait for a person (notices not acted on, open fraud flags, payouts with an unknown outcome, uploads held by the duplicate check, new artists) |
| `GET /api/admin/new-artists` | admin | → `{items: NewArtist[]}`: artists with music out that no admin has looked at, oldest first |
| `POST /api/admin/new-artists/{id}/reviewed` | admin | `{note?}` (≤ 500) → 204, recorded in the audit log. 409 if already reviewed |
| `GET /api/admin/takedowns` | admin | `?status=` → list of `Takedown` |
| `POST /api/admin/takedowns/{id}/action` | admin | `{action:'remove'|'reject'|'restore',note}` → `Takedown` |
| `GET /api/artist/takedowns` | artist | list of `Takedown` against own tracks |
| `POST /api/artist/takedowns/{id}/counter-notice` | artist | `{text}` → `Takedown` |

```ts
type NewArtist = { id: string; slug: string; name: string; joinedAt: string;
  firstLiveAt: string; liveTracks: number;
  tracks: { id: string; title: string; durationMs: number; previewUrl: string | null;
    publishedAt: string | null }[] }   // the first five live tracks
type Takedown = { id: string; track: Track; claimantName: string; noticeText: string; receivedAt: string;
  status: 'received'|'removed'|'rejected'|'counter_noticed'|'restored'; actionNote: string;
  counterNotice: string | null }
```

## Other

`GET /healthz` → 200 `{"ok":true,"active":<SITE_ACTIVE>}` when the database answers.
Every other path serves the embedded single-page app.

Link previews: the pages `/artists/{slug}`, `/releases/{id}` and `/tracks/{id}` are served with
Open Graph and Twitter card tags in the page itself (title, description, artwork, the canonical
`PUBLIC_BASE_URL` address and, for a track or release, `og:audio` pointing at the public 30-second
preview), so Discord, chat apps and social sites show a card without running scripts. The tags
appear only for what the public can see; anything else gets the plain page. The `<title>Loading…</title>`
in `web/index.html` is the placeholder they replace, so keep it.
