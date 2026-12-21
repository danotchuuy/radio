# Deployment and operations

One container image runs at both sites; `-mode=web|worker` selects the role.

| Path | What |
| --- | --- |
| `../Dockerfile`, `image/` | The image: front end embedded in a static binary, ffmpeg, non-root, health check, and the entrypoint's **site guard** |
| `bristol/` | Primary site: a Home Lab Manager Compose stack (web, worker, PostgreSQL 17 as replication primary) |
| `ranch/` | Warm standby: kustomize manifests for k3s, delivered by Argo CD |
| `failover/` | `failover-to-ranch.sh`, `failback-to-bristol.sh`, `check-replication.sh`, and **RUNBOOK.md** |
| `monitoring/` | Ready-to-use checks for the alerts in the design |
| `backup/` | Nightly dump and the restore test |

## The site guard

`image/entrypoint.sh` runs before the binary in every container and is what keeps a site
that was taken out of service from coming back by itself:

- it refuses to start while the fence file (`/fence/FENCED`) exists;
- when the container is configured active (`SITE_ACTIVE=true`) and `PEER_HEALTH_URL` is set,
  it asks the other site's `/healthz` (through that site's own tunnel hostname) and refuses to
  start if the other site answers `"active":true`. If it cannot reach the internet at all it
  waits instead of starting blind.

Both are off when the fence file is absent and `PEER_HEALTH_URL` is unset, as in development.

The image was built locally from this Dockerfile and run in web and worker mode against a
throwaway PostgreSQL: migrations ran, `/healthz` answered, both containers reported healthy,
the process ran as uid 10001 and ffmpeg was present. It has not been pushed anywhere.

## Things to set up outside this repository before launch

- **Image registry.** Nothing here pushes an image. Build with `make image`, push it to the
  registry both sites pull from, and put that reference in Bristol's `RADIO_IMAGE` and the
  ranch's `base/kustomization.yaml`.
- **Site-to-site link** between Bristol and the ranch carrying PostgreSQL replication in both
  directions. Replication is not TLS-encrypted by these files: the link must be private
  (WireGuard or equivalent).
- **Two Cloudflare tunnels**, one per site, each with the site's hostname and its own
  origin-only hostname limited to `/healthz`.
- **Email (Amazon SES).** The sending domain (the domain of `EMAIL_FROM`) needs SPF, DKIM and
  DMARC records. A new SES account is in the sandbox and delivers only to verified addresses:
  request production access well before launch. Bounces and complaints reach the application
  through an SNS topic (`SES_TOPIC_ARN`) with an HTTPS subscription to
  `PUBLIC_BASE_URL/api/ses/notifications`; the subscription follows the hostname, so it keeps
  working through a failover.
- **Google and Discord sign-in** (optional; each is offered only when both its client id and
  secret are set). Register the callback addresses
  `PUBLIC_BASE_URL/api/auth/oauth/google/callback` and
  `PUBLIC_BASE_URL/api/auth/oauth/discord/callback` with the providers. A change of domain
  means updating both, along with the SNS subscription, the SES sending domain and the
  Stripe webhook endpoint.
- **Secrets** are the same at both sites: Stripe keys, R2 credentials, token-signing key, IP
  hash salt, SES credentials, OAuth client secrets, database passwords. At Bristol they live in
  the stack's `.env` inside Home Lab Manager's encrypted settings; at the ranch in Kubernetes
  Secrets created by the cluster's own secret tooling. None are in this repository.
- **Sessions** live in the database and replicate, so people stay signed in through a failover.
