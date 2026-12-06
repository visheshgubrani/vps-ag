# Decisions

## D001 Go for the daemon, CLI and MCP server — proposed (P01)
Context: The daemon runs on 1 GB VPSes next to user apps; the CLI must install as one file on Linux and macOS.
Decision: One Go module and one static, CGO-free binary for amd64 and arm64. The Docker client, compose-go, Caddy, restic, age and the official MCP SDK are all native Go.
Rejected: Rust — thinner Docker/compose/Caddy libraries and slower iteration, with no real gain at this scale. TypeScript — 80–150 MB memory on a 1 GB server and 60–100 MB compiled binaries.
Consequence: A future web UI is a separate SPA embedded with `go:embed`; types are shared through a generated API contract.
Revisit when: The web UI needs heavy type sharing that a generated contract cannot provide.

## D002 A daemon on every server, the CLI holds contexts — proposed (P01)
Context: Agents must deploy without SSH keys, and users have several unrelated servers.
Decision: Each server runs its own daemon that owns Docker, Caddy, databases, backups and crons. The CLI/MCP keeps a list of servers and talks to each daemon over HTTPS with scoped tokens. SSH is used only at install.
Rejected: A central control-plane server — a single point of failure that needs inbound access to every server. Agentless SSH (Kamal-style) — agents would still need SSH keys.
Consequence: There is no cross-server view beyond what the CLI aggregates locally.
Revisit when: Users manage more than 20 servers, or teams need one shared view → add an optional aggregator.

## D003 CLI and MCP first, web UI later — proposed (P01)
Context: The primary users are developers in terminals and their coding agents.
Decision: Every capability ships as a CLI verb with `--json`, and agent-facing verbs also ship as MCP tools. A web dashboard is a late phase.
Rejected: UI-first — roughly twice the surface to build and secure before anything ships.
Revisit when: Non-terminal users become the main audience.

## D004 Docker Engine API directly, one app environment on one server — proposed (P01)
Context: Apps need containers, networks, volumes and zero-downtime switches on a single server.
Decision: The daemon drives the Docker Engine through the official Go client. Each (app, environment) runs on exactly one server.
Rejected: Docker Swarm or Kubernetes — multi-node machinery a single server does not need, with more memory and failure modes.
Revisit when: Users need one app spread across several servers.

## D005 One Caddy per server, configured through its admin API — proposed (P01)
Context: Every app needs HTTPS and zero-downtime upstream switches.
Decision: One Caddy per server, run apart from the daemon, configured only by the daemon through Caddy's admin API, and re-applied from daemon state on boot.
Rejected: Traefik — routing lives in container labels, and the admin API gives atomic config swaps. Caddy embedded in the daemon — a daemon upgrade would drop all traffic.
Consequence: Whether Caddy runs as a host service or a container is settled in the architecture.

## D006 SQLite for daemon state — proposed (P01)
Context: Each daemon stores apps, releases, secrets, tokens, the operation log and the audit log.
Decision: SQLite in WAL mode through a pure-Go driver, included in server backups.
Rejected: Postgres for daemon state — an extra service of about 100 MB. Flat files — no transactions for the operation and audit logs.
Revisit when: Measured write contention exceeds what SQLite in WAL mode handles.

## D007 Builds on the server by default, images as the alternative — proposed (P03)
Context: Small VPSes run out of memory on heavy builds, but requiring a registry slows the first deploy.
Decision: Source uploads are built with BuildKit on the server by default. A local build streamed to the daemon, or a registry image by digest, is the alternative. Every release is pinned to an image digest.
Rejected: Server builds only — Next.js and Rust builds run 1 GB servers out of memory. Registry only — every user needs a registry before their first deploy.
Consequence: Rollback and promotion reuse the exact image digest and never rebuild.

## D008 Backups to any S3-compatible store, encrypted client-side — proposed (P07)
Context: Users pick their own storage (R2, RustFS, B2, S3), and a backup on the same disk is not a backup.
Decision: Database dumps, volumes and daemon state go to any S3-compatible target, encrypted before upload, with age for archives. The engine is picked by a spike: restic (volumes plus piped `pg_dump`, dedup, retention) vs `pg_dump` + tar + age + S3 with our own retention.
Rejected: A single storage provider — lock-in. Copying raw database data directories — unsafe while the database is live.
Consequence: The backup key is shown once; losing it loses the backups.

## D009 Secret values encrypted per row with XChaCha20-Poly1305 — proposed (P04)
Context: Secrets live in SQLite on each server and must never be returned to non-owner tokens.
Decision: Each value is sealed with XChaCha20-Poly1305 (`x/crypto/chacha20poly1305`) under a per-server key. The API never returns values to non-owners.
Rejected: age for rows — a stream/file format with more overhead per small value; it stays the choice for backups. Requiring Vault or Infisical — too heavy for solo devs; an optional integration later.
Revisit when: A team needs secrets synced centrally across servers.

## D010 Official MCP Go SDK with a curated tool set — proposed (P05)
Context: Agents work best with a small set of well-described tools, and the MCP spec keeps moving.
Decision: Use `modelcontextprotocol/go-sdk` (stable v1.x) and expose about 20 tools that mirror CLI verbs, filtered by the token's scopes.
Rejected: Exposing the whole API as tools — hundreds of tools flood an agent's context. mark3labs/mcp-go — the official SDK is now stable and tracks the spec.
Consequence: Every new agent-facing verb needs a deliberate tool, not an automatic mapping.

## D011 kajo.yaml in the repo declares app config — proposed (P01)
Context: Agents and reviewers must be able to read and diff an app's configuration.
Decision: A `kajo.yaml` committed in the repo declares services, health checks, resources, volumes, domains, jobs and per-environment overrides. Compose files can be imported into it.
Rejected: State held only in the daemon or a UI — agents cannot read or diff it. docker-compose as the format — it has no concept of environments, releases or domains.
Consequence: The manifest schema is a public contract and must stay backward compatible.

## D012 Bootstrap through the system ssh binary — proposed (P01)
Context: Users reach servers through ssh-config aliases, ssh-agent, ProxyJump and hardware keys.
Decision: `kajo server add` runs the system `ssh` binary for the one-time install. Where SSH from the CLI doesn't work, `kajo server install` run on the server does the same install and prints a connection string (D014).
Rejected: `golang.org/x/crypto/ssh` — no ssh_config aliases, ProxyJump or FIDO2 keys without extra work.
Consequence: The CLI depends on an OpenSSH client being installed for automatic bootstrap.

## D013 The product is named kajo — proposed (P01)
Context: The name becomes the Go module, binary, config folders, systemd unit and manifest filename, so it must be fixed before code exists.
Decision: `kajo` (Esperanto for quay): binary `kajo`, daemon run as `kajo daemon`, manifest `kajo.yaml`, unit `kajo.service`, state in `/var/lib/kajo`, CLI config in `~/.config/kajo`.
Rejected: berth (OpenBerth is a deploy CLI with AI tooling), bothy (a funded SaaS company), cleat, pier, croft and slipway (active developer tools with those names), moor (also an ethnic term).
Consequence: npm, PyPI, crates.io and Homebrew were free and no company used the name in December 2026, but no formal trademark search was done; do one before a public launch.

## D014 Daemon API on its own port with a cert pinned at install — proposed (P01)
Context: Most servers have no domain, and CI and agents need one portable credential.
Decision: The daemon serves HTTPS on port 7443 (configurable) with a self-signed cert made at install. The CLI pins the SHA-256 of its public key (SPKI, so renewing with the same key keeps pins valid), captured over SSH or printed by `kajo server install`. A connection string `kajo://<token>@<host>:<port>#sha256:<fingerprint>` carries everything a client needs.
Rejected: Exposing the API through Caddy on a hostname — needs a domain per server, and a broken Caddy would take the control API down with it. A private-network-only API — every laptop, CI runner and agent would have to join a VPN first; kept as an optional bind address.
Consequence: One more open port, guarded by token-only auth and per-IP lockout.
Revisit when: Users ask for publicly trusted certs on the API → optional ACME for an API hostname.

## D015 Caddy runs as a container on each app network — proposed (P01)
Context: Caddy must reach app containers without host-port bookkeeping, and must survive daemon restarts.
Decision: The daemon runs Caddy as a container (restart unless-stopped, certs in a named volume) that publishes 80/443 and joins each app network, so upstreams are container names. Caddy's admin API listens only on a unix socket in a root-only host directory bind-mounted into the container. Caddy runs with `--resume`, so it serves its last config after a reboot even before the daemon starts.
Rejected: Caddy as a host systemd service with apps on daemon-allocated localhost ports — port tracking, and two ports per service for blue-green.
Consequence: Caddy can reach every app, but apps cannot reach each other or the admin API. Because Caddy sees every app network's DNS, upstreams must use globally unique container names, never shared aliases. Caddy's version is pinned by each kajo release.

## D016 JSON over HTTPS with shared Go types, SSE for streams — proposed (P01)
Context: The CLI and daemon live in one Go module; agents mostly go through MCP; a web UI comes much later.
Decision: A versioned `/v1` JSON API whose request and response types live in one Go package used by both the daemon and the CLI. Long-running output (operation progress, followed logs) streams over Server-Sent Events.
Rejected: Connect-RPC or gRPC — a protobuf toolchain and a harder-to-curl API, for polyglot clients we don't have yet. Generating OpenAPI now — deferred until the web UI needs it, generated from the same types.
Consequence: API changes are additive only, so the CLI and daemon each keep working with the previous version of the other.

## D017 Every change runs as a recorded operation under per-environment locks — proposed (P01)
Context: Agents, CI and humans can act on the same app at once, and agents need something to wait on and inspect.
Decision: Each mutation is an operation recorded in SQLite with its steps and a capped log, run by the daemon's operation runner. One operation per (app, environment) at a time; routing changes are serialized by one routing owner; lock order is environment lock → routing lock. On boot, interrupted operations are marked failed and Caddy is reloaded from state.
Rejected: A continuous Kubernetes-style reconcile loop — more moving parts, and Docker restart policies already restart crashed containers. Fire-and-forget API calls — nothing for agents to wait on or audit.
Consequence: Every new mutating verb is an operation type, and it gets op IDs, progress streaming and locking for free.

## D018 A per-server secrets key stored apart from the database — proposed (P04)
Context: Secret rows (D009) need a key the daemon can use unattended after a reboot, and a server must be rebuildable from backups.
Decision: A random 32-byte key in `/var/lib/kajo/keys` (root, 0600), never inside the SQLite file. Backups carry the key wrapped with the backup key (D008). Each secret row records its key ID, so rotation re-encrypts rows in place.
Rejected: OS keyrings or a TPM — absent on most VPSes. A key derived from a passphrase — the daemon could not start unattended after a reboot.
Consequence: This protects copies of the database and backups, not a root compromise of the live server; the docs say so.

## D019 Releases pin config, secrets stay current — proposed (P04)
Context: Rolling back must not bring back a credential that was rotated or revoked since that release.
Decision: A release pins its image digest and resolved non-secret config. Secrets are versioned; deploys and rollbacks use the current versions, and only an owner's `--restore-secrets` brings back the versions a release recorded.
Rejected: Pinning secret values in each release — a rollback would resurrect rotated or revoked credentials.
Consequence: A rollback across a breaking secret change (a renamed variable) needs the owner flag or a new deploy.

## D020 Container logs stay in Docker; operation logs are daemon files — proposed (P01)
Context: Logs must be bounded on small disks and readable through the API.
Decision: App containers use Docker's `local` log driver with rotation (about 10 MB × 3 files each), read through the Engine API. Build and operation logs are capped files owned by the daemon and pruned with their operations.
Rejected: Collecting and storing container logs in the daemon — duplicate I/O and memory for no new capability. Docker's default `json-file` driver without rotation — it can fill the disk.
Revisit when: Users need log search across apps → ship logs to an external store, still outside the core.

## D021 App networks get subnets from kajo's own address pool — proposed (P01)
Context: Docker's default address pools run out at about 30 networks, but 50 apps × 2 environments need 100, and kajo must not edit `daemon.json` on existing servers.
Decision: The daemon creates every app network with an explicit /24 from its own pool (default 10.213.0.0/16, configurable), and preflight rejects a pool that overlaps a host route.
Rejected: Raising Docker's `default-address-pools` in `daemon.json` — changes an existing Docker install and needs a Docker restart that stops every container.
Consequence: Up to 256 app networks per server by default; a larger pool or smaller subnets need the config option.

## D022 Go standards enforced by tooling, stdlib first — proposed (P01)
Context: Agents write most of the code, and prose rules drift.
Decision: docs/GO.md holds the Go rules; golangci-lint v2 (pinned, curated linters) enforces every checkable one, including import direction and owner bans; tests use stdlib testing plus go-cmp; HTTP routing, logging and SQL use the stdlib.
Rejected: testify plus mock generators — a second assertion dialect and mocks that mirror the implementation. go vet alone — it can't enforce import direction or owner rules.
Consequence: New rules land as linter config where possible; prose-only rules are the exception.
Revisit when: A linter costs more in false positives than it catches → remove it, with the reason in the commit.
