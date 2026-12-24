# Ranch: warm standby on k3s, delivered by Argo CD

Plain Kubernetes manifests with kustomize. Nothing here contains a secret value.

| Path | What |
| --- | --- |
| `base/` | Namespace, PostgreSQL StatefulSet (streaming standby of Bristol), web and worker Deployments at **zero replicas** with `SITE_ACTIVE=false`, the cloudflared Deployment, Services |
| `overlays/standby/` | The base unchanged. Normal state. |
| `overlays/active/` | One replica each of web and worker, `SITE_ACTIVE=true`. Failed-over state. |
| `argocd-application.example.yaml` | Example Application to copy into the argocd repository |

Build either overlay locally with `kubectl kustomize deploy/ranch/overlays/standby`.

## Before the first sync

1. **Values.** Edit the placeholders:
   - `base/kustomization.yaml`: the image name and tag (same image as Bristol).
   - `base/settings.env`: the non-secret application settings. They must equal Bristol's
     (`deploy/bristol/.env.example` lists the same names), except `PEER_HEALTH_URL`, which
     here is Bristol's `/healthz` through Bristol's own tunnel hostname.
   - `base/postgres/upstream.env`: Bristol's database address on the site-to-site link,
     the address range Bristol's replication connections come from, and the cluster's pod
     CIDR (`10.42.0.0/16` is the k3s default).
2. **Secrets.** Create these in the `radio` namespace with whatever the cluster already uses
   (Sealed Secrets, External Secrets, SOPS, or `kubectl create secret`). The manifests only
   reference them. Values are identical to Bristol's.

   | Secret | Keys |
   | --- | --- |
   | `radio-secrets` | `DATABASE_URL` (`postgres://radio:<POSTGRES_PASSWORD>@radio-postgres:5432/radio?sslmode=disable`), `STRIPE_SECRET_KEY`, `STRIPE_WEBHOOK_SECRET` (comma-separated: the account endpoint's and the Connect endpoint's signing secrets), `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY`, `TOKEN_SIGNING_KEY`, `IP_HASH_SALT`, `SES_ACCESS_KEY_ID`, `SES_SECRET_ACCESS_KEY`, and when those providers are on: `GOOGLE_CLIENT_SECRET`, `DISCORD_CLIENT_SECRET`, `TWITCH_CLIENT_SECRET`, `APPLE_PRIVATE_KEY`; with the lyrics service: `LYRICS_SYNC_TOKEN` |
   | `radio-postgres` | `POSTGRES_PASSWORD`, `REPLICATION_PASSWORD` (the `replicator` role's password, as set in Bristol's `.env`) |
   | `radio-cloudflared` | `TUNNEL_TOKEN` of the ranch's own tunnel |

   `GOOGLE_CLIENT_ID`, `DISCORD_CLIENT_ID` and `TWITCH_CLIENT_ID` are not secret and live in `base/settings.env`;
   a provider is offered only when both its id and its secret are set.
3. **Optional whisper model** for automatic lyric sync: if Bristol sets `LYRICS_SYNC_MODEL`,
   put the same model file in `/var/lib/radio/models` on the node that runs the worker (the
   worker mounts that host directory at `/models`) and set the same value in `base/settings.env`.
   The small model needs about 1 GiB of the worker's memory while it runs. Or run the lyrics
   service on a faster machine and set `LYRICS_SYNC_URL` instead
   ([deploy/lyrics](../lyrics/README.md); `k8s.example.yaml` there runs it on a chosen node).
4. **Optional `radio-branding` ConfigMap** with the logo, icon and link-preview image
   (mounted at `/branding`; under 1 MiB in total).
5. **Cloudflare tunnel.** Create a second, remotely managed tunnel for the ranch. Give it two
   public hostnames, both to `http://radio-web.radio.svc.cluster.local:8080`:
   the site's hostname (so only the DNS record has to move at failover) and a ranch-only
   origin hostname restricted to the path `^/healthz$` (used by Bristol's site guard and by
   monitoring). Do **not** create a DNS record for the site's hostname on this tunnel; the
   existing record keeps pointing at Bristol's tunnel.
6. **Link.** Bristol's database must be reachable from the pod at `UPSTREAM_HOST:UPSTREAM_PORT`,
   and `radio-postgres-link` (NodePort 30432) must be reachable from Bristol, both only over the
   site-to-site link. Firewall the NodePort to the link.
7. Bristol must be running first: the PostgreSQL pod's init container clones Bristol with
   `pg_basebackup` through the replication slot `ranch` that Bristol's `db-init` service creates.

## How it behaves

- The PostgreSQL pod bootstraps itself as a standby the first time and never deletes data on
  its own. Promotion is a SQL call made by the failover script, not a manifest change.
  A rebuild happens only when `REBUILD_REPLICA` is placed beside the data directory
  (`failback-to-bristol.sh rebuild-ranch` does it).
- `CLIENT_IP_HEADER=CF-Connecting-IP` (in `base/settings.env`) makes per-IP rate limits see
  the real visitor. It is safe only while `radio-web` is reachable solely through the tunnel:
  the Service is ClusterIP. Do not expose it any other way.
- cloudflared runs all the time, so the tunnel is already connected when it is needed.
- Web and worker use `strategy: Recreate` because migrations run at start-up.
- Failover switches the Application's `path` to `overlays/active` in Git. Argo CD self-heal
  stays on. See `deploy/failover/RUNBOOK.md`, "Why a path switch".

## Not tested here

There was no cluster to apply these to. Both overlays build with kustomize and pass
kubeconform against the Kubernetes schemas; the PostgreSQL init scripts were run for real in
Docker containers. The first sync on the real cluster is the first real test.
