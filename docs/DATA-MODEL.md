# Data model

This file lists the state kajo keeps, says where the truth for each fact lives, and gives the rules every phase's schema follows. It is the target model for all phases. The Phase column names the phase whose migration adds each entity, and each phase plan states its schema delta against this file. Columns live in the migrations in `internal/store`; the reasons behind the rules live in [DECISIONS.md](DECISIONS.md).

## Sources of truth
Each fact has one home (D023):
- **Daemon SQLite** holds desired state and history: each environment's current release and runtime generation, its routes, secrets and resources, plus operations, tokens and audit entries.
- **Docker and Caddy** hold observed state only. The daemon rebuilds them from SQLite on boot, after a failed operation, and after a server rebuild. It never reads desired state back from container labels or from Caddy's config.
- **`kajo.yaml`** is input. At deploy time it is resolved for one environment and frozen into the release (D011). The daemon keeps no live copy.
- **The CLI's `contexts.yaml`** holds each server's address, pin and token, plus the server's ID and name. It never holds app state.
- **Files in `/var/lib/kajo/`** (directories 0700, files 0600):
  - `tls/`;
  - `ops/<op-id>.log` (D020);
  - `keys/` (D018, from P03);
  - `snapshots/` (D029);
  - `builds/`, holding each running deploy's unpacked upload; it is deleted when the deploy ends and emptied at daemon start.
- **Host files `kajo server install` writes** (rewritten only when their content changes; a re-install keeps the state above):
  - `/usr/local/bin/kajo`, written beside it and renamed over it;
  - `/etc/systemd/system/kajo.service` and `kajo-build.slice` (build memory cap: half the RAM);
  - `/etc/tmpfiles.d/kajo.conf`, creating `/run/kajo/caddy` at boot;
  - with `--swap`, `/swapfile` and its `/etc/fstab` line; when Docker was missing, Docker's apt key and source list.

## Unit of state
The **environment** is the unit of state. Its network, lock, placement on a server, current release, runtime generation, routes, secrets and resources all hang off it (D004, D017).

An **app** row is only a name holder, kept on each server that hosts one of the app's environments. Across servers an app is identified by its name, and a server by its own ID and name (D024).

## Entities
Daemon SQLite, one database per server:

| Entity | Identity | Holds | Phase |
| --- | --- | --- | --- |
| server | single row; `id` v4; `name` (defaults to the hostname) | public-IP override, network pool, API port (written by install, read by the daemon at start). `GET /v1/server` returns the ID and name | P01 |
| token | `id` v4; `hash` unique | Holds: name, kind, **scopes** (what the token may do), role (the preset it was made from), selector (app and env names, or `*`), expiry, `revoked_at`, `last_used_at` (written at most once a minute). Tokens are revoked, never deleted | P01 (owner row only); P05 uses roles and selectors |
| app | `id` v4; `name` unique | the name | P01 |
| environment | `id` v4; (app, name) unique; `subnet` unique | Holds: its /24 (D021); `current_release_id` and `active_op_id`, both nullable, which switch together. P02 adds `standby_release_id`, `standby_op_id` and `standby_until`. P04 adds policy | P01 (`production` only) |
| release | `id` v7; (env, `seq`) unique | Immutable: image digest per service; resolved config with its schema version; git SHA; source (upload, local build, registry, git, promote); `promoted_from` as a value snapshot (server ID, env, release ID); actor snapshot; ID of the op that created it. Mutable: `state`, `image_retained` | P01; P02 adds retention and rollback |
| operation | `id` v7 | Holds: kind; `lock_key` (nullable); state; steps; redacted params; result or error code; actor snapshot (token ID, name, kind); release ID; times. P06 adds a nullable, indexed `job_name` | P01 |
| route | `host` unique | Maps one host to one (env, service) and holds the service's port, copied from the release config when routes switch, so Caddy reloads from state alone. Kind: `default_sslip`, `custom` or `redirect`. P02 adds options (basic auth, IP allowlist) | P01 |
| volume | (env, name) unique | Docker volume name. Which services mount it lives only in the release config | P02 |
| registry | `host` unique | username, sealed password | P03 |
| secret, secret version | (env, name); (secret, `version`) | Versions are append-only. Each holds a sealed value (D009, D018) whose AEAD additional data binds the secret ID and version. Unsetting writes a tombstone version. P06 adds `managed_by`, so a generated database credential can't be unset or overwritten by hand | P04 |
| release secret version | (release, secret version) | The versions a release recorded at its first deploy. A version still referenced can't be deleted | P04 |
| database | (env, name) unique | engine, version, container and volume, references to its credential secrets, limits | P06 |
| link | (consumer env, database) | explicit cross-app access (ISOLATION-1) | P06 |
| cron state | (env, job) | last fired time, so a restart never fires a job twice | P08 |
| backup target, backup schedule | target `name`; (subject, target) | Desired state. A target holds sealed credentials. A schedule's subject is a `database`, a `volume` or `server_state` (BACKUP-2) | P07 |
| backup | object key | A cached catalog of the self-describing bucket, rebuilt from it (BACKUP-6) | P07 |
| audit entry | integer autoincrement | Holds: time, actor snapshot, action, target path, redacted params, result, op ID (a plain correlation ID), client address. Append-only: triggers reject UPDATE and DELETE | P05 |
| approval, webhook, notification channel | defined with their phase | Each holds its own sealed credential columns | P10–P12 |

There is no services table. An environment's services are those in its current release's config.

```mermaid
erDiagram
  APP ||--|{ ENVIRONMENT : has
  ENVIRONMENT ||--o{ RELEASE : records
  ENVIRONMENT ||--o{ OPERATION : runs
  ENVIRONMENT |o--o| RELEASE : "current"
  ENVIRONMENT |o--o| OPERATION : "runtime generation"
  ENVIRONMENT ||--o{ ROUTE : serves
  ENVIRONMENT ||--o{ VOLUME : owns
  ENVIRONMENT ||--o{ DATABASE : owns
  ENVIRONMENT ||--o{ SECRET : holds
  SECRET ||--|{ SECRET_VERSION : versions
  RELEASE ||--o{ RELEASE_SECRET_VERSION : recorded
  SECRET_VERSION ||--o{ RELEASE_SECRET_VERSION : "used by"
  DATABASE ||--o{ LINK : "shared through"
  ENVIRONMENT ||--o{ LINK : consumes
  ENVIRONMENT ||--o{ CRON_STATE : schedules
  BACKUP_TARGET ||--o{ BACKUP_SCHEDULE : receives
  BACKUP_TARGET ||--o{ BACKUP : stores
```

Server, token, registry and audit entries stand alone.

## Releases and runtime generations
D025:
- A release row is created once its image exists, so a failed build leaves only a failed operation.
- Only the deploy operation that created a release changes its `state`.
- A **runtime generation** is the operation whose containers are serving an environment. Every operation that replaces containers starts a new one, and its ID becomes `active_op_id`:
  - a deploy;
  - a rollback whose containers are gone;
  - a secret-change restart (P04).
- `current_release_id`, `active_op_id` and the environment's routes change in one transaction. Routes are reconciled from the target release's config in that transaction, so `host` uniqueness catches a domain claimed by another app.
- Rollback re-points the environment to a retained release and creates no release row. If the rollback fails, the rollback operation is marked failed, and the target release stays `healthy`.
- A release's recorded secret versions are fixed at its first deploy (D019).

```mermaid
stateDiagram-v2
  [*] --> pending: image built
  pending --> healthy: health checks pass, environment switched
  pending --> failed: pre-deploy hook or health check fails
  healthy --> failed: auto-rollback inside the window (P02)
```

Operations go from `running` to `succeeded` or `failed`. On boot, every operation still `running` is marked failed.

## Locks
D026:
- The lock is a partial unique index: `operations(lock_key) WHERE state = 'running' AND lock_key IS NOT NULL`.
- Keys:
  - `env:<id>` for anything that changes an environment;
  - `server` for server-wide changes;
  - `cron:<env>:<job>` (P08), so a job that is still running is skipped.

  Non-exclusive operations such as `kajo run` have no key.
- Inserting a conflicting operation fails, and the API returns 409 naming the holder.
- A first deploy creates the app, the environment, its /24 and the running operation in one write transaction. Of two racing first deploys, one gets 409. A failed first deploy leaves the environment with no current release.
- The routing lock stays in-process and is taken after the environment lock (D017).

## Docker objects
- **Containers** are named `kajo-<app>-<env>-<service>-<gen>`, where `<gen>` is short for the generation's op ID. The name is for humans only and is never resolved.
- **Upstreams.** Caddy reaches each container through a network alias derived from (op ID, service). The alias is unique on the server and at most 63 characters (D015). Short aliases such as `web` or `db` are only for traffic inside an app.
- **Networks** are `kajo-<app>-<env>`, on the environment's subnet. **Volumes** are `kajo-<app>-<env>-<volume>`.
- **Labels.** Every object kajo creates carries:
  - `dev.kajo.managed=true`;
  - `dev.kajo.role`: `app`, `database`, `job`, `build` or `caddy`;
  - `dev.kajo.app`, `dev.kajo.env`, `dev.kajo.service`;
  - `dev.kajo.release`, `dev.kajo.op`.

  Labels exist for cleanup and debugging, never as desired state.
- **Orphans.** An `app` container is kept only if its `dev.kajo.op` label matches one of:
  - its environment's `active_op_id`;
  - its `standby_op_id` while `standby_until` is in the future;
  - an operation that is still running.

  A `database` container is kept while its database row exists. Cleanup after a failed operation touches only that operation's containers.
- **Images** are pruned only when no retained release in any environment on the server references their digest.

## Resources and secrets
- **Resources outlive releases (D027).** A database or volume belongs to its environment. A release that stops declaring one detaches it and never deletes it. Deleting one is an explicit, owner-only operation.
- **Values set through the API are secrets (D028).** `kajo env set` and `.env` import write secrets. Plain config lives in `kajo.yaml` and is frozen into the release.
- **Infrastructure credentials** are sealed columns on their own rows (registry, backup target, webhook, channel), never secrets in an environment, so their names never collide.
- **Redaction before persistence.** Op params, op logs and audit params are redacted before they are written. Secret values and token plaintext never reach SQLite unsealed.

## Migrations and compatibility
D029:
- Migrations are forward-only and additive. A new column is nullable or has a default.
- The store names its columns and never uses `SELECT *`. The migrator skips applied versions it doesn't know. Together these let the previous daemon run on a migrated database.
- When migrations are pending, the daemon writes a `VACUUM INTO` snapshot to `snapshots/` first and keeps the last 3.
- A release's resolved config carries its own schema version. Every newer daemon reads every older version, so rollback keeps working after an upgrade.

## Conventions
- **IDs** are TEXT UUIDs from the stdlib `uuid`: v7 for releases and operations, v4 for everything else. Audit entries use an integer sequence.
- **Time** is stored as INTEGER Unix milliseconds, UTC. The API and CLI emit RFC 3339 UTC.
- **JSON TEXT** holds immutable snapshots: release config, op params and result, audit params. Anything a query filters on gets its own column.
- **Foreign keys** are on, with RESTRICT as the default.
  - The environment's pointers to a release and an operation are nullable, because the references are circular. They are set to NULL before an environment is deleted.
  - IDs that can outlive their target are plain columns, never foreign keys: the audit op ID, a release's op ID, `promoted_from`, and actor token IDs.

## Retention
| What | Kept |
| --- | --- |
| Operations other than job runs | last 200 per environment (and 200 server-wide), never one an environment points at; their log files go with them |
| Job runs | last 100 per (environment, job), plus failures for 30 days |
| Releases | rows for the last 100 per environment; images for the last 10 by default (DEPLOY-1) |
| Secret versions | while any release references them, plus the last 10 per secret |
| Snapshots before migrations | last 3 |
| Audit entries | never pruned automatically |

## Gaps later phases must close
- **Server rebuild (P07) and cross-server promote (P04).** An image built from a source upload exists only on its server. Rebuilding a server, or promoting to another server, needs the image or the source tarball of each current release, in the bucket or sent along.
- **Rebuild on a new IP (P07).** `default_sslip` routes are regenerated for the new server's IP.
- **Environments on other servers (P04)** name their server by the server name and ID that exist from P01.
