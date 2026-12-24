# radio

A membership music streaming site. Artists upload their own music, listeners pay one monthly
membership to stream all of it, and each member's fee is divided among the artists that member
listened to that month.

`radio` is the code name. The public name of a deployment comes from the `SITE_NAME` setting.

## What is in it

- **One binary.** `radio -mode=web|worker|all` serves the site, runs background jobs, or both.
  The React front end is embedded.
- **Passwordless accounts.** Sign-in by emailed link, or Google and Discord when configured.
- **Uploads and streaming.** Tracks are converted with ffmpeg to encrypted HLS, stored in
  Cloudflare R2 and served through a small Cloudflare Worker that checks a token on every request.
- **Memberships and payouts.** Stripe Billing for memberships, Stripe Connect for artists, and a
  monthly run that splits each member's fee by listening time.
- **Moderation.** Takedown notices, counter-notices, strikes and suspension.

## Run it locally

You need Go 1.26, Node 22 or later, and Docker for the development database.

```
make dev-db                 # start PostgreSQL in a container
cp .env.example .env        # then edit it; see below
make web                    # build the front end into web/dist
make run                    # run the binary with the settings in .env
```

The smallest working `.env` is:

```
DATABASE_URL=postgres://postgres:postgres@127.0.0.1:54329/postgres?sslmode=disable
SITE_NAME=Working Name
DEV_MODE=true
```

With `DEV_MODE=true` and no email settings, sign-in links are printed in the server log instead of
being sent. Open http://localhost:8080 and sign in with any address.

## Settings by feature

Each feature switches on when its settings are present. The full reference, with defaults and
what happens when a setting is missing, is in [docs/configuration.md](docs/configuration.md).

| Feature | Settings |
| --- | --- |
| Start at all | `DATABASE_URL`, `SITE_NAME` |
| Name and branding | `SITE_NAME`, `SITE_TAGLINE`, `PUBLIC_BASE_URL`, `SUPPORT_EMAIL`, `COPYRIGHT_EMAIL`, `LEGAL_ENTITY_NAME`, `BRAND_ASSETS_DIR`, `BRAND_ACCENT_COLOR` |
| Sign-in by emailed link, receipts, payout notices | `SES_REGION`, `SES_ACCESS_KEY_ID`, `SES_SECRET_ACCESS_KEY`, `EMAIL_FROM` |
| Bounce and complaint handling | `SES_TOPIC_ARN` |
| Sign-in with Google | `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` |
| Sign-in with Discord | `DISCORD_CLIENT_ID`, `DISCORD_CLIENT_SECRET` |
| Sign in with Apple (website; native in the apps) | `APPLE_TEAM_ID`, `APPLE_KEY_ID`, `APPLE_PRIVATE_KEY`, `APPLE_SERVICES_ID`; `APPLE_BUNDLE_IDS` |
| Signing in from the native apps | `APP_AUTH_CALLBACK_SCHEME` |
| Linking Twitch to an account, then signing in with it; letting artists' Twitch subscribers listen | `TWITCH_CLIENT_ID`, `TWITCH_CLIENT_SECRET` |
| Letting artists' Patreon patrons listen | `PATREON_CLIENT_ID`, `PATREON_CLIENT_SECRET` |
| Memberships and artist payouts | `STRIPE_SECRET_KEY`, `STRIPE_PRICE_ID`, `STRIPE_WEBHOOK_SECRET` |
| Uploads and conversion | `R2_ENDPOINT`, `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY`, `R2_BUCKET`, and ffmpeg |
| Upload limits (defaults apply when unset) | `UPLOAD_MAX_MB`, `UPLOAD_MAX_MINUTES`, `UPLOADS_PER_DAY`, `STORAGE_BASE_MB`, `STORAGE_MB_PER_1000_PLAYS`, `STORAGE_MAX_MB` |
| Streaming | `MEDIA_BASE_URL`, `TOKEN_SIGNING_KEY`, and the edge Worker's variables |
| Automatic lyric sync | `LYRICS_SYNC_MODEL`, a whisper model file mounted in the worker; or `LYRICS_SYNC_URL` and `LYRICS_SYNC_TOKEN` for the lyrics service on a faster machine ([deploy/lyrics](deploy/lyrics/README.md)) |
| Running behind the Cloudflare tunnel | `CLIENT_IP_HEADER=CF-Connecting-IP` |
| Two sites with failover | `SITE_ACTIVE` (`true` at one site only) |
| Private fake-play thresholds | `ABUSE_RULES_FILE` |

Outside `DEV_MODE`, `TOKEN_SIGNING_KEY` is required and the process will not start without it.

## Tests

```
make test                   # go vet and go test; database tests use the dev-db container
cd web && npm test          # front-end unit tests
cd edge && npm test         # edge Worker tests
```

## Build and publish an image

Images are versioned by UTC build time, `YYYY.MM.DD-HHMM`.

```
make version                # print the version a build would get
make image                  # build on the build host
make push                   # build, push, and move :latest to the new version
```

`make push` refuses to overwrite a version that is already in the registry. Pass `NO_LATEST=1` to
push a version without moving `:latest`. `IMAGE` and
`BUILD_CONTEXT` in the `Makefile` name the repository and the Docker context that builds.

The lyrics service image, for running automatic lyric sync on another machine
([deploy/lyrics](deploy/lyrics/README.md)), is built from the same `Dockerfile` and pushed to the same
repository as `<version>-lyrics`; `push-lyrics` moves `:lyrics` to it:

```
V=$(make -s version); make push VERSION=$V && make push-lyrics VERSION=$V
```

## Deploy

The site runs at a primary with a warm standby, switched by hand.

- [deploy/README.md](deploy/README.md): overview and what must exist outside the application.
- [deploy/bristol/README.md](deploy/bristol/README.md): the primary, as a Compose stack.
- [deploy/ranch/README.md](deploy/ranch/README.md): the standby, as Kubernetes manifests.
- [deploy/failover/RUNBOOK.md](deploy/failover/RUNBOOK.md): the failover procedure.

## More documentation

- [docs/configuration.md](docs/configuration.md): every setting, by feature.
- [docs/api.md](docs/api.md): the HTTP contract between the back end and the front end.
- [CLAUDE.md](CLAUDE.md): code layout and conventions.

## Status

This is a first build. Stripe, R2, SES, and Google and Discord sign-in have only been exercised
against fakes, and the legal pages are placeholder drafts that need a lawyer's review.

## Licence

GNU Affero General Public License v3.0. See [LICENSE](LICENSE).
