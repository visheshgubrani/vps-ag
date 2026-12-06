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

## D011 vps.yaml in the repo declares app config — proposed (P01)
Context: Agents and reviewers must be able to read and diff an app's configuration.
Decision: A `vps.yaml` committed in the repo declares services, health checks, resources, volumes, domains, jobs and per-environment overrides. Compose files can be imported into it.
Rejected: State held only in the daemon or a UI — agents cannot read or diff it. docker-compose as the format — it has no concept of environments, releases or domains.
Consequence: The manifest schema is a public contract and must stay backward compatible.

## D012 Bootstrap through the system ssh binary — proposed (P01)
Context: Users reach servers through ssh-config aliases, ssh-agent, ProxyJump and hardware keys.
Decision: `vps server add` runs the system `ssh` binary for the one-time install. A `--manual` one-liner with a short-lived join token covers setups the CLI cannot reach.
Rejected: `golang.org/x/crypto/ssh` — no ssh_config aliases, ProxyJump or FIDO2 keys without extra work.
Consequence: The CLI depends on an OpenSSH client being installed for automatic bootstrap.
