# Failover runbook

Failover to the ranch is manual and scripted, and takes five to ten minutes. A person
decides, because an automatic switch risks both sites acting as primary when only the link
between them fails.

- [Before you need it](#before-you-need-it)
- [Switching to the ranch](#switching-to-the-ranch)
- [When Bristol cannot be reached](#when-bristol-cannot-be-reached)
- [After a failover](#after-a-failover)
- [Switching back](#switching-back)
- [What can be lost](#what-can-be-lost)
- [The guards](#the-guards)
- [Why a path switch](#why-a-path-switch)
- [Rehearsal checklist](#rehearsal-checklist)
- [What was tested, and what was not](#what-was-tested-and-what-was-not)

## Before you need it

1. Copy `failover.env.example` to `failover.env`, fill it in, `chmod 600`. It holds a
   Cloudflare token limited to DNS edits on the site's zone. Keep the filled-in file, a
   checkout of this repository and a clone of the argocd repository on a machine that is
   **not** at Bristol.
2. That machine needs `bash`, `curl`, `jq`, `git`, `kubectl` (with access to the ranch
   cluster) and `ssh` access to the Bristol Docker host.

The scripts have three modes. **The default changes nothing.**

| Flag | What happens |
| --- | --- |
| (none) | Dry run: prints every step. Contacts nothing. |
| `--check` | Runs the read-only checks for real (health probes, replication state, DNS lookup). Changes nothing. |
| `--execute` | Does it. Before each destructive step you type a word (`fence`, `promote`, `push`, `dns`, ...). Anything else stops the script with nothing further changed. |

Every step can be re-run: a step already done is detected and skipped.
`failover-to-ranch.sh --from-step N` resumes after a failure.

## Switching to the ranch

```
./failover-to-ranch.sh --check      # look first
./failover-to-ranch.sh --execute
```

| Step | Design | What the script does |
| --- | --- | --- |
| 1 | Confirm Bristol is down, not slow, and make sure its application cannot come back on its own | Probes the public `/healthz` 6 times, 10 s apart, plus Bristol's origin address. **If any probe answers, it stops**: slow is not down. Shows the ranch replica's state. Then fences Bristol: writes the fence file into the `radio_fence` volume, stops web and worker with restart policy `no`, then stops the database. |
| 2 | Promote the ranch database replica to primary | Shows when the replica last replayed a change, then `SELECT pg_promote()`, and checks it left recovery. Not reversible. |
| 3 | Scale the ranch application and worker up | Changes the Argo CD Application's path from `overlays/standby` to `overlays/active` in the argocd repository (commit and push), asks Argo CD to refresh, waits for one ready replica each, and checks `/healthz` inside the web pod says `active:true`. |
| 4 | Point the site's hostname at the ranch tunnel | Cloudflare API: sets the hostname's CNAME to the ranch tunnel and changes the record's comment so Home Lab Manager no longer treats it as its own. Waits for the public `/healthz` to answer as active. |
| 5 | Reconcile memberships against Stripe | Runs `radio -reconcile` inside the ranch web pod (`kubectl exec deploy/radio-web -- /usr/local/bin/radio -reconcile`). It re-syncs memberships and charges from Stripe synchronously and exits, so it does not depend on the worker. It is safe to repeat; if it fails the script says so and `--from-step 5 --execute` runs it again. Also do by hand: Stripe dashboard → Developers → Webhooks → resend the events that failed during the outage. |

**A deliberate switch** (maintenance at Bristol, or a rehearsal) uses `--planned`: Bristol is
expected to be up, its application is stopped first, the script waits until the ranch has
replayed Bristol's last write, and only then stops Bristol's database and promotes. Nothing
is lost.

**If the Git host cannot be reached** in step 3, set `ACTIVATE_METHOD=direct` in
`failover.env`: the script turns off automated sync on the Application and applies
`overlays/active` with `kubectl apply -k`. Afterwards commit the path change and turn
automated sync back on.

## When Bristol cannot be reached

Usually Bristol is down because its host, power or line is down, and then nobody can log in
to fence it. The script stops at step 1 and asks you to re-run with `--bristol-unreachable`.
Before you do:

- If anyone can power the host off or pull its network cable, have them do it. That is the
  only complete fence.
- Otherwise these still hold:
  - Step 4 moves the hostname, so a returning Bristol gets no visitors.
  - **Site guard.** When Bristol's containers start (after a reboot or power returning) the
    image's entrypoint asks the ranch's own health address; while the ranch answers as
    active, web and worker refuse to start. With no internet at all they wait.
  - Payout transfers carry idempotency keys, and the play log is the only thing a stale
    Bristol could still write.
- What is **not** covered: a Bristol that never stopped, only lost its connection, keeps
  its worker running against its own, now stale, database until it is fenced. Its web gets
  no traffic. It cannot pay anyone twice (idempotency keys), but anything it writes is
  discarded when it is rebuilt. And if the ranch's connection is down at the very moment
  Bristol restarts, the guard sees no active peer.

As soon as Bristol can be reached again, before anything else:

```
./failover-to-ranch.sh --fence-only --execute
```

## After a failover

- Watch `deploy/monitoring/check-db.sh stripe-webhooks` and `payouts` against the ranch.
- Point the nightly backup at the ranch database (see `deploy/backup/README.md`).
- The replication alerts will fire (there is no standby). Silence them until failback.
- Logins and new sessions now depend on Starlink and the ranch's power. People already
  signed in stay signed in: sessions are in the database and were replicated. Songs in
  progress keep playing from Cloudflare.
- Sign-in by email, Google and Discord, and SES bounce notifications, keep working without
  changes: they all go through the site's hostname, which moved with step 4.
- Never start Bristol's old database as a primary. It is rebuilt from the ranch.

## Switching back

Four phases of `failback-to-bristol.sh`, each a dry run until `--execute`.

1. `rebuild-bristol` (any time; the site keeps running at the ranch). Checks the ranch is
   the primary and Bristol's application is stopped, makes sure the fence file exists,
   creates the slot `bristol` on the ranch, then **deletes Bristol's database files** and
   clones the ranch with `pg_basebackup` over the link, and starts Bristol's database as a
   standby. If Bristol's old data might matter (the last seconds of play log), copy the
   `radio_pgdata` volume aside first.
2. `status` until it says `ready for 'switch'`.
3. `switch`, **in a quiet period**; the site is down for a few minutes. Stops the ranch
   application (path back to `overlays/standby`), waits until Bristol has replayed the
   ranch's final write, promotes Bristol, creates the `ranch` slot, removes the fence,
   starts Bristol's web and worker, points the hostname back at Bristol's tunnel (restoring
   Home Lab Manager's record comment), and runs `radio -reconcile` in Bristol's web container
   (`docker exec radio-web /usr/local/bin/radio -reconcile`).
4. `rebuild-ranch`. Marks the ranch database for rebuild and deletes its pod; the init
   container wipes the data directory and clones Bristol. Normal operation is restored when
   `check-replication.sh` is OK on both sides. Point the backup at Bristol again.

If `switch` fails after the ranch application was stopped and before Bristol was promoted,
the quickest way back up is `./failover-to-ranch.sh --from-step 3 --execute`.

## What can be lost

- **A few seconds of play log**, if Bristol fails before its last changes reach the replica
  (replication is asynchronous). Step 2 shows how old the last replayed change is.
- A Stripe webhook that Bristol had received but not replicated. Stripe keeps the record, and
  step 5's reconcile and resending failed events restore it.
- A sign-in link emailed in those last seconds may not work; the person asks for another.
- **No payments.** Stripe holds every charge, and transfers carry idempotency keys.
- Uploads: originals are in R2. A conversion in flight at Bristol is retried by the ranch
  worker.
- A planned switch (`--planned`) and the switch back lose nothing: the script waits for the
  other side to hold every change before promoting.

## The guards

| Guard | Where |
| --- | --- |
| Payouts and conversion run only where `SITE_ACTIVE=true` | Application; the ranch has `false` until `overlays/active` |
| Payout transfers carry an idempotency key | Application (`payouts.idempotency_key`) |
| A fenced site refuses to start | Fence file checked by the image's entrypoint |
| A site refuses to start as active while the other answers as active | `PEER_HEALTH_URL` check in the image's entrypoint |
| The ranch application cannot be scaled up by accident | Argo CD self-heal reverts anything that is not in Git |
| A stalled or missing replica is found before it is needed | `check-replication.sh` on both sides (`deploy/monitoring`) |
| Two sites answering as active is noticed | `check-health.sh <standby origin> --expect-down` |
| A long-disconnected standby cannot fill the primary's disk | `max_slot_wal_keep_size`; the slot's `wal_status` is alerted on |
| The former primary is never restarted as a primary | It stays fenced until `failback-to-bristol.sh` has rebuilt it |
| Scripts cannot change anything by accident | Dry run by default; typed confirmation before each destructive step |

## Why a path switch

Argo CD self-heal reverts a manual `kubectl scale`, and `SITE_ACTIVE` has to change together
with the replica count, so the failover is a change in Git: the Application's `path` goes
from `deploy/ranch/overlays/standby` to `deploy/ranch/overlays/active`. The two overlays
differ only in the replica counts and `SITE_ACTIVE`.

The alternative, `ignoreDifferences` on `spec.replicas`, was not used: it would let anyone
scale the standby up with `SITE_ACTIVE=false` still set (a site that serves but never
converts or pays), and it would switch off the one thing that keeps the standby at zero.
With the path switch self-heal stays on in both states, the active site is recorded in Git
history, and the database promotion (a SQL call, not a manifest) is the only step Argo CD
does not see. The cost is that failover needs the Git host; `ACTIVATE_METHOD=direct` is the
way out when it is unreachable.

The database is not switched by manifest at all. The StatefulSet is the same in both
overlays; a pod that restarts keeps whatever role its data directory has.

## Rehearsal checklist

Rehearse before launch and after any change to the database setup. Use `--planned`.

- [ ] `failover.env` is complete; every script's dry run and `--check` run clean from the
      machine that would be used in an emergency
- [ ] `check-replication.sh` is OK on both sides; note the lag
- [ ] Bristol's containers show `site-guard` lines in their logs at start (the guard is on)
- [ ] The ranch tunnel has the site's hostname configured; the ranch origin hostname answers
      with Cloudflare's error page while the application is at zero
- [ ] Write a marker row (a test account or play) at Bristol
- [ ] `failover-to-ranch.sh --planned --execute`; time it
- [ ] The site answers through the ranch; the marker row is there; sign in by email link and,
      if enabled, Google and Discord; an existing session is still signed in
- [ ] A song started before the switch kept playing
- [ ] Upload a track at the ranch: conversion completes (ffmpeg in the ranch worker)
- [ ] A Stripe test webhook reaches the ranch and is processed; step 5 logged "reconcile finished"
- [ ] Start Bristol's stack in Home Lab Manager on purpose: web and worker refuse to start
      (fence file), and hlm leaves the DNS record alone (shows a conflict)
- [ ] Remove the fence file by hand on a copy or in the rehearsal, start web: it refuses
      because the ranch is active (peer check). Put the fence back
- [ ] `failback-to-bristol.sh rebuild-bristol`, `status`, `switch`, `rebuild-ranch`; time them
- [ ] Rows written at the ranch are present at Bristol; replication OK on both sides
- [ ] Backup and `restore-test.sh` pass against Bristol
- [ ] Rehearse `--bristol-unreachable` once: block ssh to Bristol and stop its tunnel, fail
      over, then let Bristol's host reboot and confirm its application stays down
- [ ] Record the date, the timings and anything that had to be done by hand

## What was tested, and what was not

Tested for real, on one machine, with throwaway Docker containers:

- Bristol's `db` and `db-init` services from the real Compose file; a standby built with the
  ranch's `bootstrap-replica.sh` and `write-hba.sh`; a row written on the primary appeared on
  the standby; the standby refused writes.
- A full round trip driven by these scripts in `--execute` mode: failover (fence, stop,
  `pg_promote`, writes accepted on the promoted database), `rebuild-bristol`
  (`pg_basebackup` of the promoted database into the old primary's volume), `status`,
  `switch` (catch-up wait, promote, unfence, start), `rebuild-ranch`, with rows written at
  each stage present at the end and `check-replication.sh` OK on both sides.
- Refusal paths: site still answering; a wrong word at a confirmation; Bristol unreachable
  without `--bristol-unreachable`; re-running completed steps.
- The entrypoint's site guard: fence file, active peer, inactive peer, unreachable peer.

**Stand-ins were used for everything outside that machine, so these commands have never run
against the real thing:**

| Not tested for real | What stood in |
| --- | --- |
| `ssh` to the Bristol host (`BRISTOL_SSH`) | Commands ran on the local Docker daemon |
| Every `kubectl` call: `exec` into the PostgreSQL pod, `annotate application`, `get deployment`, `get pods`, `delete pod`, `patch application`, `apply -k` | A stub script; database calls went to a Docker container |
| The StatefulSet's init containers on a cluster, the PVC, and the `REBUILD_REPLICA` path through a pod restart | The same scripts run by hand in Docker |
| Argo CD picking up the path change and its timing | The stub reported replicas from the Git file |
| `ACTIVATE_METHOD=direct` | Dry run only |
| The Cloudflare API calls (record lookup and PATCH) and the real effect of the record comment on Home Lab Manager | A local HTTP stub that accepted the same requests |
| Cloudflare's answer for a tunnel with nothing behind it (the guard assumes an HTTP error, not a 200) | A local stub returning 502 |
| `radio -reconcile` reaching Stripe, and through a real `kubectl exec` | The scripts' step ran `docker exec <web container> /usr/local/bin/radio -reconcile` against the built image with no Stripe key configured |
| `--planned` | Dry run only (its catch-up wait is the same code as the tested switch back) |
| Replication over the real site-to-site link, and its throughput on Starlink | A Docker network |

The first rehearsal on the real sites is therefore the first real test of those rows.
