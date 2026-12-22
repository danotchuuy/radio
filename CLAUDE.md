# radio

Membership music streaming site with per-member payouts. `radio` is the neutral code name:
the public site name comes from `SITE_NAME` and must never appear as a literal in code,
templates, emails or legal text.

## Layout

| Path | Holds |
| --- | --- |
| `cmd/radio` | The one binary. `-mode=web\|worker\|all` |
| `internal/config` | Every setting, read from the environment |
| `internal/app` | `Deps` and the `Module` interface each domain package implements |
| `internal/web` | Request `Identity`, `Require*` guards, JSON helpers |
| `internal/db` | Pool, goose migrations (`migrations/`), River schema |
| `internal/testdb` | Per-test migrated database |
| `internal/accounts` | Users, sessions, identity middleware, artist profile, site settings, audit log |
| `internal/catalog` | Artists' public pages, releases, tracks |
| `internal/moderation` | Takedowns, strikes, admin review |
| `internal/media` | R2 uploads, ffmpeg conversion, playback tokens, heartbeats and play sessions |
| `internal/billing` | Stripe Billing, webhooks, Connect onboarding, transfers |
| `internal/payouts` | Allocation engine, monthly run, holds, earnings reports |
| `internal/library` | Members' favorite tracks and private playlists |
| `internal/access` | Artists' access grants and invite codes for listeners outside memberships |
| `internal/stations` | Radio stations from a track, artist, release or genre; listeners' thumbs up and down |
| `edge/` | Cloudflare Worker (TypeScript) that checks tokens in front of R2 |
| `web/` | React + TypeScript + Vite front end, embedded in the binary |
| `deploy/` | Container image, Home Lab Manager and k3s manifests, failover scripts |
| `docs/api.md` | HTTP contract between the back end and the front end |

## Conventions

- Go standard library `net/http` router. No web framework, no ORM.
- SQL lives in `internal/<domain>/queries.sql`; generate with `cd internal/<domain> && sqlc generate`
  (copy `sqlc.example.yaml` to `internal/<domain>/sqlc.yaml`). Generated code goes in `internal/<domain>/store`.
- A domain package reads and writes its own tables. To use another domain's data, define a small
  interface in the consuming package and let `cmd/radio` wire the implementation.
- Schema changes are new goose files in `internal/db/migrations`; never edit an applied one.
- Money is whole cents in `int64`. Months are the first day of the UTC month as a `date`.
- Enqueue River jobs in the same transaction as the data they act on (`deps.River.InsertTx`).
- Payout and conversion jobs do nothing unless `cfg.SiteActive`.
- Membership rows change only from Stripe webhooks or the reconcile job.
- Handlers return errors through `web.HandlerFunc`; bodies and errors follow `docs/api.md`.
- Tests that need PostgreSQL call `testdb.New(t)`. A local server runs as the `radio-pg`
  container: `docker run -d --name radio-pg -e POSTGRES_PASSWORD=postgres -p 127.0.0.1:54329:5432 postgres:17`.

## Commands

```
go build ./... && go test ./...
cd web && npm run build
```
