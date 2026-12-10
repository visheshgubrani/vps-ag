# Roadmap

Goal: Indie devs, small teams and their AI agents deploy full-stack apps to their own VPSes with one command (database, secrets, HTTPS, backups, crons and rollbacks included), through scoped, audited tokens instead of SSH keys. Product detail: [PRODUCT.md](PRODUCT.md).
Not doing: Kubernetes, Swarm, or one app across several servers; a hosted SaaS control plane; serverless, email or DNS hosting; running compose files as-is; non-Docker runtimes; Windows servers; metrics or log-search stacks; host shell for agents.
Constraints:
- Users: solo devs and teams of up to 10 people plus their agents and CI, each with 1–10 servers, reached through the CLI, MCP and CI. Designed for 50 apps per server and 20 servers per user.
- Data: databases up to tens of GB per server. Must never be lost: database data, volumes, secrets, the backup key, the audit log.
- Latency:
  - CLI reads under 1 s;
  - rollback under 10 s;
  - deploy overhead, excluding build and image pull, under 30 s;
  - install under 3 min;
  - first deploy from a bare VPS under 10 min.
- Budget: a 1 vCPU / 1 GB VPS runs the daemon (idle memory under 50 MB), Caddy and small apps. Heavy builds need 2 GB or swap, or build elsewhere. No paid service required.
- Runs on: Ubuntu 22.04/24.04 and Debian 12/13 servers, amd64 and arm64; CLI on Linux and macOS.

## Phases

### MVP

| ID | Phase | Status | Plan |
| --- | --- | --- | --- |
| P01 | Walking skeleton | built | [plan](plans/P01-walking-skeleton.md) |
| P02 | Releases and rollback | planned | — |
| P03 | Image deploys | planned | — |
| P04 | Env, secrets and environments | planned | — |
| P05 | Agent access | planned | — |
| P06 | Databases and one-off jobs | planned | — |
| P07 | Backups and restore | planned | — |
| P08 | Scheduled jobs | planned | — |

### v1

| ID | Phase | Status | Plan |
| --- | --- | --- | --- |
| P09 | Detection and templates | planned | — |
| P10 | CI/CD | planned | — |
| P11 | Approvals and safety nets | planned | — |
| P12 | Server health and notifications | planned | — |
| P13 | Adopt and migrate | planned | — |

### Later

| ID | Phase | Status | Plan |
| --- | --- | --- | --- |
| P14 | Web dashboard | planned | — |

Outlines:
- **P02** Release retention and image pruning; named volumes; blue-green or recreate per service; stop grace period; health checks; rollback; auto-rollback window after the switch, with standby state kept in SQLite. Depends on: P01. Risk: switching Caddy upstreams with zero dropped requests.
- **P03** Deploy a local build streamed to the daemon, or a registry image by digest with credentials, which are sealed under the per-server key this phase introduces (D018); arch-mismatch check. Depends on: P02. Risk: streaming large images over the API; sealing key storage.
- **P04** Encrypted secrets, `.env` import, redaction, named environments, `kajo promote`. Depends on: P03. Risk: secrets key rotation; promoting to another server when the image exists only on the source server.
- **P05** Scoped tokens and roles, `kajo mcp` with curated tools, audit log, hard-deny of privileged actions for non-owners, `promote-only` policy, `kajo agent init`. Depends on: P04. Risk: a tool set small enough for agents yet complete.
- **P06** Managed Postgres and Redis on the app network, linking, `kajo db connect` tunnel, `kajo run`, pre-deploy hook. Depends on: P04. Risk: tunnelling database connections through the daemon API.
- **P07** S3-compatible targets, schedules, retention, restore to new or existing, server rebuild from a bucket. Starts with a spike: restic vs `pg_dump` + tar + age. Depends on: P06. Risk: restore correctness and time; a rebuild needs the images of current releases, which exist only on the old server unless backed up.
- **P08** Scheduled crons with timezone, timeout, retry, skip-if-running, history and alerts. Completes the MVP: dogfood by moving existing servers over one at a time. Depends on: P06.
- **P09** `kajo init` stack detection, Dockerfile generation, compose import, full-stack starters. Depends on: P04.
- **P10** GitHub Action, git-ref deploys with deploy keys, push webhooks, commit statuses. Depends on: P05.
- **P11** Denials become approval requests bound to the exact action; soft delete; pre-migration snapshots. Depends on: P05, P07.
- **P12** Install from signed GitHub releases (with a one-line `curl` installer), `kajo doctor`, signed `kajo server upgrade` (until then, re-running the install upgrades in place), disk guard, opt-in hardening, metrics, crash-loop detection, notification channels. Depends on: P02.
- **P13** Coexist with or take over an existing nginx/Caddy, import pm2/systemd/compose apps, move apps between servers. Can move up to right after P08 if moving servers by hand is too slow. Depends on: P08.
- **P14** Read-mostly web UI embedded in the binary. Depends on: P05.

## Backlog

### Product
- Preview environments per pull request with automatic teardown (planning, 2026-12-06)
- DNS-01 wildcard certificates and Cloudflare DNS automation (planning, 2026-12-06)
- MySQL/MariaDB and MongoDB as managed databases (planning, 2026-12-06)
- Self-hosted service templates: analytics, automation, uptime monitors (planning, 2026-12-06)
- Optional team-wide aggregator across servers (planning, 2026-12-06)
- Scheduled restore drills that verify backups (planning, 2026-12-06)
- Windows CLI build (planning, 2026-12-06)

### Platform
- Root-only unix socket so the CLI works on the server itself without a token (P01 design, 2026-12-06)
- Auth lockout keys IPv6 peers by /64 and evicts unblocked entries before blocked ones (P01 review, 2026-12-06)
- Sample or drop TLS handshake errors from scanners in the daemon log (P01 review, 2026-12-06)
- `kajo status` returns the other apps' rows when one environment fails, with an error on that row (P01 review, 2026-12-10)
- `kajo status <app>` filters in the daemon, and status probes run under a concurrency limit (P01 review, 2026-12-10)
- Preflight names a container publishing the API port, and treats a missing `ss` as a finding (P01 review, 2026-12-10)
- Firewall preflight reads ufw's default policy and app profiles, and iptables rules more precisely (P01 review, 2026-12-10)
- `server add` shows the connection string when the API is unreachable after install (P01 review, 2026-12-10)
- `server add` uploads the binary somewhere `noexec` can't block, and removes it if ssh drops (P01 review, 2026-12-10)
- Write `docs/specs` for P01's shipped areas (install, deploy and routing, status and logs) and point PRODUCT.md at them (P01 close, 2026-12-10)
- `server add` takes an identity file, or documents using ssh-agent or ssh config for one (P01 VPS test, 2026-12-10)
- Check that Let's Encrypt rate limits on sslip.io don't block default URLs at scale; Caddy falls back to ZeroSSL (P01 design, 2026-12-06)
