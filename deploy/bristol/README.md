# Bristol: primary site under Home Lab Manager

`docker-compose.yml` is a Home Lab Manager (hlm) **Compose stack**: hlm's format for a
multi-container application is a single Compose file plus a `.env`, pasted into
**Catalog → Add a Compose stack**. The file uses only what hlm's parser accepts (no `build`,
`configs`, `secrets`, `profiles`, `include`; one file) and is also valid for plain
`docker compose`.

## Install

1. Build and push the image to your registry (nothing in this repository pushes).
2. In hlm: **Catalog → Add a Compose stack**, name it **`radio`**, paste `docker-compose.yml`,
   and paste a filled-in copy of `.env.example` as the `.env`. **Check**, then **Create the stack**.
   hlm keeps both in its encrypted settings.
3. Put brand assets in `<appdata>/radio/branding/` and, if used, the abuse thresholds in
   `<appdata>/radio/private/` on the Docker host.
4. In hlm's **Tunnel** page add two hostnames to the `radio-web` server's port (published on
   `127.0.0.1:18080`): the site's hostname, and a Bristol-only origin hostname. In Cloudflare,
   limit the origin hostname to the path `^/healthz$`.
5. Once the ranch is up, confirm replication: `deploy/failover/check-replication.sh --role primary`.

## What runs

| Container | Role |
| --- | --- |
| `radio-web` | `-mode=web`. Published on the host's loopback only, for hlm's tunnel connector |
| `radio-worker` | `-mode=worker`. Upload conversion (ffmpeg) and the monthly payout run |
| `radio-db` | PostgreSQL 17: `wal_level=replica`, replication slots, `pg_hba.conf` written from the Compose file at every start; the `replicator` role is admitted only from `PEER_REPLICATION_CIDR`. Published only on `LINK_BIND_ADDR`, the host's address on the link to the ranch |
| `radio-db-init` | One-off: creates the `replicator` role and the `ranch` replication slot. Exits 0; that is normal |

No Cloudflare connector is defined in the stack because hlm runs its own (`hlm-cloudflared`,
host networking) and publishes hostnames to servers' ports. A commented-out `cloudflared`
service is in the file for running without hlm's tunnel.

## Notes

- **Fencing and hlm.** After a failover the stack's containers are stopped with restart policy
  `no` and a fence file is written to the `radio_fence` volume. Pressing **Start** on the stack
  in hlm while fenced does no harm: web and worker exit again with "site-guard: fence file
  exists". Do not delete the stack's volumes.
- **DNS and hlm.** hlm re-publishes its hostnames every 5 minutes, but only touches records
  that carry its own comment. The failover script changes the record's comment when it points
  the hostname at the ranch, so hlm then reports the hostname as a conflict and leaves it
  alone; failback restores hlm's comment.
- `max_slot_wal_keep_size` (20 GB by default) caps the WAL kept for a disconnected ranch. Past
  it the ranch must be rebuilt (`failback-to-bristol.sh rebuild-ranch`), which the replication
  alert tells you about long before.
- `CLIENT_IP_HEADER=CF-Connecting-IP` is trusted because web is published on `127.0.0.1` only,
  so every request comes through the tunnel. Publishing web on a LAN address would let a
  direct client forge the header and dodge the per-IP rate limits.
- `POSTGRES_PASSWORD` goes inside a URL: keep it to letters, digits, `-` and `_`.
- Local connections inside the database container are trusted (the image's default), which is
  what lets the backup and failover scripts use `docker exec radio-db psql` without a password.
  Anyone with Docker access on the host already has the data.

## Verified

- Parsed by a copy of hlm's own Compose parser (`internal/compose`) with no warnings, and by
  `docker compose config`.
- The `db` and `db-init` services were started for real with Docker Compose; a standby built by
  the ranch's init scripts streamed from it. See the runbook's test record.
- Not tested: creating the stack through hlm's UI, and hlm's tunnel publishing.
