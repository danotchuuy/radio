# Configuration

Every setting is an environment variable, read once at start-up by `internal/config/config.go`.
`.env.example` lists them all with placeholder values. This page groups them by the feature they
turn on and says what happens when they are missing.

Durations use Go syntax (`20m`, `72h`). Both sites run with the same values, apart from
`SITE_ACTIVE`.

## Summary

| Feature | Settings it needs | Without them |
| --- | --- | --- |
| Start at all | `DATABASE_URL`, `SITE_NAME` | The process exits with an error |
| Playback tokens | `TOKEN_SIGNING_KEY` | The process exits, unless `DEV_MODE=true` |
| Sign-in by emailed link | The four email settings | No link is sent, so nobody can sign in (in `DEV_MODE` the link is logged) |
| Sign-in with Google | `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | The button is hidden and the routes return 404 |
| Sign-in with Discord | `DISCORD_CLIENT_ID`, `DISCORD_CLIENT_SECRET` | The button is hidden and the routes return 404 |
| Sign in with Apple on the website (and in the apps' sign-in sheet) | `APPLE_TEAM_ID`, `APPLE_KEY_ID`, `APPLE_PRIVATE_KEY`, `APPLE_SERVICES_ID` | The button is hidden and the routes return 404 |
| Sign in with Apple from the apps' native sheet | `APPLE_TEAM_ID`, `APPLE_KEY_ID`, `APPLE_PRIVATE_KEY`, `APPLE_BUNDLE_IDS` | `POST /api/auth/apple/native` returns 404 |
| Signing in from the native apps | `APP_AUTH_CALLBACK_SCHEME` | `app=1` sign-ins, the code exchange and emailed codes return 404 (bearer sessions still work) |
| Linking Twitch, then signing in with it; Twitch subscriber access | `TWITCH_CLIENT_ID`, `TWITCH_CLIENT_SECRET` | The link and log-in buttons are hidden and the routes return 404; no one gets in through a Twitch subscription |
| Patron access (artists let their Patreon patrons play) | `PATREON_CLIENT_ID`, `PATREON_CLIENT_SECRET` | The Patreon link button is hidden, the routes return 404, and no one gets in through Patreon |
| Bounce and complaint handling | `SES_TOPIC_ARN` | `POST /api/ses/notifications` returns 404 |
| Memberships | `STRIPE_SECRET_KEY`, `STRIPE_PRICE_ID`, `STRIPE_WEBHOOK_SECRET` | Billing routes return 503 `billing_unconfigured` |
| Artist payouts | The Stripe settings, and `SITE_ACTIVE=true` | No transfers are made; balances carry forward |
| Uploads and conversion | The four R2 settings, ffmpeg, `SITE_ACTIVE=true` | Upload routes return 503 |
| Streaming | `MEDIA_BASE_URL`, plus the edge Worker's own variables | Players get addresses that do not resolve |
| Automatic lyric sync | `LYRICS_SYNC_MODEL` (a whisper model file the worker can read), or `LYRICS_SYNC_URL` and `LYRICS_SYNC_TOKEN` (the lyrics service) | The "Sync automatically" button is hidden and its routes return 503 |
| Correct per-visitor rate limits behind the tunnel | `CLIENT_IP_HEADER` | Every visitor shares one rate-limit bucket |

## Always required

| Variable | Purpose |
| --- | --- |
| `DATABASE_URL` | PostgreSQL connection string. Migrations run at start-up. |
| `SITE_NAME` | The public name of the site. It is configuration, never code. |

## Process

| Variable | Default | Purpose |
| --- | --- | --- |
| `MODE` | `all` | `web` serves HTTP, `worker` runs background jobs, `all` does both. The `-mode` flag overrides it. |
| `LISTEN_ADDR` | `:8080` | Address the HTTP server listens on. |
| `SITE_ACTIVE` | `true` | `true` only at the site that is serving. Payout runs, upload conversion and the cleanup jobs do nothing elsewhere. |
| `DEV_MODE` | `false` | Development and test instances only. Drops the cookie `Secure` flag, logs emails when SES is not set, uses a temporary token key when `TOKEN_SIGNING_KEY` is empty, and skips the emailed confirmation: deleting an account, release or live track needs no link, and an email change applies at once. Never set it on a site with real accounts. |
| `CLIENT_IP_HEADER` | empty | Header a trusted proxy sets with the visitor's address. Behind the Cloudflare tunnel set it to `CF-Connecting-IP`. Leave it empty when clients connect directly, because a direct client could forge the header. |

## Branding

One image serves any name: the front end fetches these from `GET /api/site` when it loads.

| Variable | Default | Used for |
| --- | --- | --- |
| `SITE_NAME` | required | Page titles, headers, emails, legal pages |
| `SITE_TAGLINE` | empty | Landing page and link previews |
| `PUBLIC_BASE_URL` | `http://localhost:8080` | Links in emails, Stripe return addresses, Google and Discord callbacks, the playback token issuer |
| `SUPPORT_EMAIL` | empty | Contact pages. Contact links are hidden when empty. |
| `COPYRIGHT_EMAIL` | empty | Copyright and takedown pages |
| `LEGAL_ENTITY_NAME` | empty | Terms, privacy policy, footer. The site name is shown when empty. |
| `BRAND_ASSETS_DIR` | empty | Directory holding `logo.*`, `icon.*` and the link-preview image (svg, png, webp, jpg or ico). No logo or icon is shown when empty. For the installable app, also `icon-192.png` and `icon-512.png` (square), optionally `icon-maskable.png` (512 px, the mark inside the middle 80%), `apple-touch-icon.png` (180 px) and `icon.svg`; any missing PNG is replaced by a plain generated icon in `BRAND_ACCENT_COLOR`. |
| `BRAND_ACCENT_COLOR` | `#3b6fd4` | Theme accent |

Set `PUBLIC_BASE_URL` correctly before anything else. A wrong value breaks emailed links, the
provider callbacks, the Stripe return pages and playback tokens.

## Sign-in

No passwords are stored. Emailed one-time links are always offered; Google, Discord and Apple
appear only when configured.

| Variable | Default | Purpose |
| --- | --- | --- |
| `SESSION_TTL` | `720h` | How long a session lasts without use |
| `SIGN_IN_LINK_TTL` | `15m` | Lifetime of an emailed link |
| `FRESH_CONFIRM_WINDOW` | `10m` | How long an email confirmation unlocks destructive actions |
| `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | empty | Google sign-in. Both must be set. |
| `DISCORD_CLIENT_ID`, `DISCORD_CLIENT_SECRET` | empty | Discord sign-in. Both must be set. |
| `TWITCH_CLIENT_ID`, `TWITCH_CLIENT_SECRET` | empty | Twitch, linked from account settings and then used to sign in. It never creates an account. Both must be set. |
| `PATREON_CLIENT_ID`, `PATREON_CLIENT_SECRET` | empty | Patreon, linked from account settings for patron access. Never used to sign in. Make an API v2 client. Both must be set. |
| `APPLE_TEAM_ID` | empty | Sign in with Apple: the Apple Developer team ID (10 characters). |
| `APPLE_KEY_ID` | empty | The key ID of the Sign in with Apple key. |
| `APPLE_PRIVATE_KEY` | empty | That key: the `.p8` file's PEM text (newlines may be written `\n`), or the path of the file. It signs a short-lived client secret for each call to Apple, so there is no 6-month secret to renew. |
| `APPLE_SERVICES_ID` | empty | The Services ID used on the website and in the apps' sign-in sheet (its client ID). |
| `APPLE_BUNDLE_IDS` | empty | Comma-separated app bundle IDs whose native identity tokens are accepted. |
| `APP_AUTH_CALLBACK_SCHEME` | empty | The apps' URL scheme, such as their bundle ID in lower case. A sign-in started by an app ends at `SCHEME://auth/callback?code=...` (or `?error=...`). Empty: app sign-in is off. |
| `IP_HASH_SALT` | empty | Salt for hashing visitor addresses in sign-in links and the play log. Set a long random value: `openssl rand -hex 32`. |

Register these callback addresses with the providers, and update them if the domain changes:

- Google: `PUBLIC_BASE_URL/api/auth/oauth/google/callback`
- Discord: `PUBLIC_BASE_URL/api/auth/oauth/discord/callback`
- Twitch: `PUBLIC_BASE_URL/api/auth/oauth/twitch/callback`
- Patreon: `PUBLIC_BASE_URL/api/auth/oauth/patreon/callback`
- Apple: `PUBLIC_BASE_URL/api/auth/oauth/apple/callback` (the Services ID's return URL)

Google: create an OAuth client of type **Web application** in the Google Cloud console, add the
callback above as an authorised redirect URI, and give the consent screen the scopes `openid`,
`email` and `profile`. The apps use the same client: they sign in through the system's sign-in
sheet (`ASWebAuthenticationSession`), which Google accepts, and the server finishes the
exchange, so no iOS client ID is needed.

Apple, in the developer portal:

1. An App ID for the app with the **Sign in with Apple** capability. Its bundle ID goes in
   `APPLE_BUNDLE_IDS`.
2. A **Services ID** (for the website) grouped with that App ID, with Sign in with Apple
   turned on, the site's domain, and the return URL above. It goes in `APPLE_SERVICES_ID`.
3. A **key** with Sign in with Apple enabled. Download the `.p8` once: it goes in
   `APPLE_PRIVATE_KEY`, its key ID in `APPLE_KEY_ID`, and the team ID in `APPLE_TEAM_ID`.

Apple posts its answer to the callback (`response_mode=form_post`). The server turns that POST
into a GET on the same address, so the browser's `SameSite=Lax` cookies come along. Apple sends a
person's name only the first time they authorise the site, and it becomes the new account's
display name. Hide My Email relay addresses count as verified. Apple's refresh token is kept,
encrypted like Twitch's, and is revoked when the account is deleted or Apple is unlinked, as
Apple requires.

Native apps: see "Native apps" in `docs/api.md`. Sessions made for an app are ordinary sessions
(they appear under the account's sessions with the device name) sent as
`Authorization: Bearer`.

The cookie that carries a Google or Discord sign-in between the redirect and the callback is
signed with a key derived from `TOKEN_SIGNING_KEY` and `IP_HASH_SALT`. If both are empty the key
is random per process, so a sign-in that starts on one process and returns to another fails.

Twitch subscriber access: linking or signing in with Twitch asks for the `user:read:subscriptions`
and `user:read:follows` permissions, and the database keeps the listener's Twitch tokens,
encrypted with another key derived from `TOKEN_SIGNING_KEY` and `IP_HASH_SALT`. Changing either
value makes the stored tokens unreadable: listeners then link Twitch again before their
subscriptions count. If both are empty the key is random per process, and the tokens stop working
at every restart.

Patron access works the same way. Linking Patreon asks for `identity`, `identity.memberships`
(the listener's memberships) and `campaigns` (an artist's own page and tiers), and the tokens
are kept with the same encryption.

There is no route that makes an administrator. Set the flag in the database:

```sql
UPDATE users SET is_admin = true WHERE email = 'you@example.com';
```

## Email (Amazon SES)

Email carries sign-in links, confirmations, membership receipts and payout notices.

| Variable | Purpose |
| --- | --- |
| `SES_REGION` | AWS region of the SES identity |
| `SES_ACCESS_KEY_ID`, `SES_SECRET_ACCESS_KEY` | IAM key allowed to send through SES |
| `EMAIL_FROM` | Sender address on the verified sending domain |
| `SES_TOPIC_ARN` | The SNS topic allowed to post bounces and complaints |

All of the first four must be set for mail to be sent. Otherwise:

- with `DEV_MODE=true`, each message is written to the log, including the sign-in link;
- without it, sending fails. Sign-in still answers "check your email", but no link arrives.

Outside the application: the sending domain needs SPF, DKIM and DMARC records, and SES production
access must be requested, since new accounts only deliver to verified addresses. Subscribe the SNS
topic to `PUBLIC_BASE_URL/api/ses/notifications` over HTTPS. An address that hard-bounces or
complains is not mailed again.

## Memberships and payouts (Stripe)

| Variable | Purpose |
| --- | --- |
| `STRIPE_SECRET_KEY` | Secret API key. Use a test-mode key outside production. |
| `STRIPE_PRICE_ID` | The monthly membership price. Also the source of the price and currency shown on the site. |
| `STRIPE_WEBHOOK_SECRET` | Signing secret for `POST /api/stripe/webhook`. Accepts a comma-separated list. |

Stripe gives the account endpoint and the Connect endpoint different signing secrets, and both
post to the same route, so list both in `STRIPE_WEBHOOK_SECRET`.

Without `STRIPE_SECRET_KEY`, checkout, the customer portal and artist onboarding return 503
`billing_unconfigured`, the site shows no price, and payout transfers are not attempted.
Membership status changes only when a webhook arrives, so a missing or wrong webhook secret
leaves paying members without access.

These control the split. The defaults are the design's planning figures.

| Variable | Default | Purpose |
| --- | --- | --- |
| `SITE_SHARE_BPS` | `1500` | The site's share of a fee after card processing, in basis points (1500 is 15%) |
| `PAYOUT_MIN_CENTS` | `1000` | Smallest balance that is paid out. Smaller balances carry forward. |
| `PAYOUT_DAY_OF_MONTH` | `5` | Day the previous month is closed and paid |
| `GRACE_PERIOD` | `72h` | Access kept after a failed renewal |

After a failover, run `radio -reconcile` at the new active site to re-sync memberships and charges
from Stripe.

## Uploads, conversion and streaming (Cloudflare R2)

| Variable | Default | Purpose |
| --- | --- | --- |
| `R2_ENDPOINT` | empty | S3 endpoint of the R2 account |
| `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY` | empty | R2 API token |
| `R2_BUCKET` | empty | The one bucket. Prefixes: `originals/`, `hls/`, `previews/`, `art/` |
| `MEDIA_BASE_URL` | empty | Public address of the edge Worker in front of the bucket |
| `FFMPEG_PATH` | `ffmpeg` | ffmpeg executable, needed in worker mode. The container image includes it. |
| `FPCALC_PATH` | `fpcalc` | Chromaprint's fpcalc, for the duplicate check on upload (worker mode). The container image includes it. `off` turns the check off |
| `TOKEN_SIGNING_KEY` | empty | Base64 Ed25519 seed that signs playback tokens: `openssl rand -base64 32` |
| `TOKEN_TTL` | `20m` | Lifetime of a playback token |
| `UPLOADS_PER_DAY` | `10` | New tracks an artist may create per day |
| `UPLOAD_MAX_MB` | `500` | Largest audio file accepted, in megabytes (at most 2000) |
| `UPLOAD_MAX_MINUTES` | `20` | Longest track accepted; a longer one fails conversion with a message |
| `STORAGE_BASE_MB` | `2048` | Storage every artist starts with: original files plus the converted copies |
| `STORAGE_MB_PER_1000_PLAYS` | `1024` | Added for every 1,000 counted plays of the artist's music by paying members; `0` keeps everyone at the base |
| `STORAGE_MAX_MB` | `51200` | The most plays can raise an artist's storage to. Admins can set any artist's limits by hand |
| `TERMS_VERSION` | `1` | Version of the upload terms recorded when an artist accepts them |

All four R2 settings must be set, or the upload routes return 503. Conversion runs only in worker
mode at the active site.

### Bucket CORS policy

Browsers send uploads straight to the bucket, which is a different origin from the site. The
bucket must carry a CORS policy allowing `PUT` from the site's origin, or the browser blocks every
upload with a CORS error. Set it once per bucket, and again if `PUBLIC_BASE_URL` changes:

```
radio -storage-cors
```

This replaces the bucket's CORS policy with one that allows `PUT` from the scheme and host of
`PUBLIC_BASE_URL`. The R2 token must be allowed to change bucket settings; a token limited to
reading and writing objects is refused. The same policy can be pasted into the Cloudflare
dashboard under the bucket's Settings, CORS Policy:

```json
[
  {
    "AllowedOrigins": ["https://your-site.example"],
    "AllowedMethods": ["PUT"],
    "AllowedHeaders": ["*"],
    "ExposeHeaders": ["ETag"],
    "MaxAgeSeconds": 3600
  }
]
```

The origin must match exactly: scheme and host, no path and no trailing slash.

The edge Worker in `edge/` has its own variables, set in `edge/wrangler.toml` or the Cloudflare
dashboard:

| Worker variable | Value |
| --- | --- |
| `TOKEN_PUBLIC_KEY` | The public half of `TOKEN_SIGNING_KEY`. Print it with `radio -token-public-key`. |
| `TOKEN_ISSUER` | The same value as `PUBLIC_BASE_URL` |
| `SITE_ORIGIN` | The scheme and host of `PUBLIC_BASE_URL` |
| `MEDIA` (R2 binding) | The bucket named in `R2_BUCKET` |

If the key, issuer or origin do not match the application's, the Worker refuses every stream.

## Automatic lyric sync (whisper.cpp)

Artists can ask the worker to listen to a track and suggest when each line of its lyrics starts.
The worker turns the original upload into 16 kHz mono with ffmpeg, runs whisper.cpp's `whisper-cli`
(built into the image) with DTW word timestamps, and matches the words it hears against the
artist's lyrics. The artist reviews the suggestions in the editor; lines it was unsure of are
marked "Check". Nothing is published until the artist saves. Audio never leaves the worker.

| Variable | Default | Purpose |
| --- | --- | --- |
| `LYRICS_SYNC_MODEL` | empty | Path of a ggml whisper model, such as `/models/ggml-small.bin`. Set it on the web process too: that is how the site knows to offer the button. Empty turns the feature off |
| `LYRICS_SYNC_DTW` | from the file name | whisper-cli `--dtw` preset (`small`, `base.en`, `large.v3.turbo`, ...). Worked out from names like `ggml-small.bin` or `ggml-base.en-q5_1.bin`; set it for a renamed model, or times are rough |
| `LYRICS_SYNC_LANGUAGE` | `auto` | Language code passed to whisper, or `auto` to detect it per track |
| `LYRICS_SYNC_THREADS` | `4` | CPU threads for one recognition |
| `WHISPER_PATH` | `whisper-cli` | The whisper.cpp program. The container image includes it |
| `LYRICS_SYNC_URL` | empty | Address of the lyrics service on another machine (`radio -mode=lyrics`). When set, the worker sends the track there and needs no model of its own |
| `LYRICS_SYNC_TOKEN` | empty | Secret shared with the lyrics service |
| `LYRICS_SYNC_SEPARATION_MODEL` | empty | The separation model: a file or folder the separation program reads, such as Spleeter's folder on the Mac. Set, it turns on vocal separation before recognition (below). Empty turns it off. Set it where whisper runs: on the worker, or on the lyrics service, not on a worker that uses `LYRICS_SYNC_URL` |
| `LYRICS_SYNC_SEPARATOR` | empty | A separation program that follows the contract below, such as the Mac's `~/radio-lyrics/bin/separate`. Empty: demucs.cpp (`DEMUCS_PATH`) |
| `LYRICS_SYNC_SEPARATION_PROVIDER` | `cpu` | Mac only, read by `bin/separate`: `cpu` or `coreml` (ONNX Runtime's Core ML provider; see [the Mac guide](../deploy/lyrics/macos/README.md)) |
| `LYRICS_SYNC_SEPARATION_THREADS` | `LYRICS_SYNC_THREADS` | CPU threads for separation |
| `LYRICS_SYNC_SEPARATION_TIMEOUT` | `15m` | Longest a separation may take before the full mix is heard instead |
| `DEMUCS_PATH` | `demucs_mt.cpp.main` | The demucs.cpp program, used when `LYRICS_SYNC_SEPARATOR` is empty. The container images include it |
| `LYRICS_SYNC_ALLOW_FROM` | empty | Lyrics service only: the networks it takes requests from, comma-separated (`10.20.0.0/16, 192.168.1.7`). Others get 403 before the token is looked at; the machine itself (loopback) always may. Empty: any address with the token |

### On another machine: the lyrics service

`radio -mode=lyrics` (or the `lyrics` image, `make push-lyrics`) runs only the recogniser, as
an HTTP service, on a faster machine. The worker converts the track with ffmpeg to 44.1 kHz
stereo FLAC and sends it with a token; everything else stays at the site. It needs only
`LYRICS_SYNC_MODEL`, `LYRICS_SYNC_TOKEN` and optionally `LISTEN_ADDR` (default `:8090`),
`LYRICS_SYNC_THREADS`, `LYRICS_SYNC_LANGUAGE`, `LYRICS_SYNC_DTW`, `FFMPEG_PATH`,
`LYRICS_SYNC_ALLOW_FROM` and the separation settings; no database or site settings. At start it
runs whisper once on a second of silence, so the first artist does not wait for a cold start,
and `/healthz` then says what whisper computes on (`"backend": "MTL0 (Apple M6)"` or `"cpu"`).
Images, settings and example stacks: [deploy/lyrics](../deploy/lyrics/README.md). On an
Apple-silicon Mac it runs natively, with whisper on the GPU:
[deploy/lyrics/macos](../deploy/lyrics/macos/README.md).

### Vocal separation (optional, off by default)

With `LYRICS_SYNC_SEPARATION_MODEL` set, the track is first split and whisper hears the vocals
alone. This helps dense mixes with processed vocals, where whisper hears little over the music.
Two separators are supported:

- **On a Mac** (the lyrics service, [deploy/lyrics/macos](../deploy/lyrics/macos/README.md)):
  sherpa-onnx (Apache-2.0) with Deezer's Spleeter 2-stems model, whose authors publish it under
  MIT. `install.sh --with-separation` sets it up; no Python.
- **In the container images**: demucs.cpp (github.com/sevagh/demucs.cpp, MIT; a C++ port of
  Demucs v4), with a converted Demucs model. Its weights are not cleared for commercial use
  (below).

Any other separator can be plugged in with `LYRICS_SYNC_SEPARATOR`: a program run as
`<program> <model> <music.wav> <vocals.wav>` in a scratch folder, with
`RADIO_SEPARATION_THREADS` set. It reads 44.1 kHz stereo 16-bit WAV, writes the vocals as any
WAV file, and exits non-zero with the reason on stderr when it fails. Everything after it is unchanged: the lyrics prompt, DTW word times, matching
words to lines, "Check" marks, one request at a time, the daily limit, and nothing published
until the artist saves.

- If separation fails or takes longer than `LYRICS_SYNC_SEPARATION_TIMEOUT`, the full mix is
  heard instead and the sync still finishes. The request records which was heard
  (`lyrics_autosyncs.separation`: `vocals`, or `full_mix` with `separation_error`; empty with
  separation off), and the worker or service logs a warning.
- With the vocals separated, words heard where the vocals are silent are dropped before matching
  (whisper invents text over instrumental stretches, sometimes the lyrics prompt itself).
- **Licences.** Spleeter's authors write that its "source code and pre-trained models are
  available on github and distributed under a MIT license" and that it was trained on Deezer's
  own data, not MUSDB (Hennequin et al., JOSS 2020). The repository's README says only that the
  code is MIT, and requests to Deezer to confirm the models' licence are unanswered; the site's
  owner decides whether the paper is enough. The Demucs weights are not cleared: their author
  says "The license of the weights is not clear: MusDB contains some data that were only usable
  for research purpose" (github.com/adefossez/demucs#license). Do not turn demucs.cpp on for a
  site that takes money. Details: [deploy/lyrics](../deploy/lyrics/README.md#vocal-separation).
- Models are not in the repository or the images. Spleeter for sherpa-onnx comes from
  `https://github.com/k2-fsa/sherpa-onnx/releases/download/source-separation-models/sherpa-onnx-spleeter-2stems.tar.bz2`
  (75 MB; the Mac installer downloads and checks it). demucs.cpp models (converted Demucs
  weights) come from `https://huggingface.co/datasets/Retrobear/demucs.cpp/resolve/main/<file>`,
  for example `ggml-model-htdemucs-4s-f16.bin` (84 MB).
- Separation needs the track at full rate, so it runs where whisper runs. With `LYRICS_SYNC_URL`
  the worker always sends the whole track (FLAC, about 25 MB for 4 minutes) and the service
  decides; a worker needs only the service's address and token, whatever the service runs.

Get a model from the whisper.cpp project, for example:

```
curl -L -o ggml-small.bin https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small.bin
```

`small` (466 MiB, multilingual) is the suggested default. On the build host (Ryzen 9 7945HX) it took
about 15 s per 30 s of audio on 2 threads, so about 2 minutes for a 4-minute song, and it needs
about 1 GiB of memory while it runs. `base` (142 MiB) is about four times faster and heard a few
more words wrong in the same test. The `.en` models are smaller and better for English only.
A slower CPU takes proportionally longer; requests wait in their own queue, one at a time, so
they never hold up uploads.

Requests run on the worker's `lyrics` queue, one at a time, and only at the active site. Each
artist may make 20 a day; tracks over 30 minutes are refused. The worker logs a warning at start
when the model or `whisper-cli` cannot be found. The image's `whisper-cli` is built for x86-64 CPUs
with AVX2 (2013 and later).

Measured on a test track (spoken lines over a backing track), lines started within 0.15 s of when
they were sung. Real singing over a full mix is harder: expect some lines to be marked "Check",
especially dense choruses and heavily processed vocals.

## Abuse thresholds

| Variable | Default | Purpose |
| --- | --- | --- |
| `ABUSE_RULES_FILE` | empty | Path to a private JSON file of fake-play thresholds |

The file is kept outside the repository. Built-in conservative defaults apply when the variable is
empty or the file is absent. One file holds both sets of keys:

- playback limits, shown in `internal/media/abuse-rules.example.json`;
- payout review rules, shown in `internal/payouts/abuse-rules.example.json`.

A file that exists but cannot be parsed, or has a misspelt payout key, fails the payout run, so a
typo cannot silently loosen the rules.

## Container entrypoint

These are read by `deploy/image/entrypoint.sh`, not by the binary.

| Variable | Purpose |
| --- | --- |
| `PEER_HEALTH_URL` | The other site's `/healthz`. A site set active refuses to start while the other answers active. |
| `FENCE_FILE` | Path of the marker that fences a site (default `/fence/FENCED`) |
| `FENCE_HOLD_SECONDS` | Pause before exiting when fenced, so a restart policy does not spin |

## Tests

| Variable | Purpose |
| --- | --- |
| `RADIO_TEST_PG` | Admin connection string for database tests. Defaults to the local `radio-pg` container; tests skip when it cannot be reached. |

## Smallest useful set-ups

Local development, with sign-in links printed in the log:

```
DATABASE_URL=postgres://postgres:postgres@127.0.0.1:54329/postgres?sslmode=disable
SITE_NAME=Working Name
DEV_MODE=true
```

A public site needs at least: `DATABASE_URL`, `SITE_NAME`, `PUBLIC_BASE_URL`, `TOKEN_SIGNING_KEY`,
`IP_HASH_SALT`, `CLIENT_IP_HEADER`, the four email settings, the three Stripe settings, the four
R2 settings and `MEDIA_BASE_URL`.
