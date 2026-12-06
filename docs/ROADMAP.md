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
| P01 | Walking skeleton | planned | — |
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
- **P01** `vps server add` (system ssh or a manual one-liner) installs the daemon and Caddy after preflight checks: arch, RAM with a swap offer, and 80/443 (if busy, stop and report). `vps deploy` of a Dockerfile repo, built on the server, serves HTTPS. Includes per-(app, env) networks, default memory limits, OOM scores, an owner token, `--json`, `status`, and bounded `logs`. Depends on: none. Risk: reaching the daemon API securely without a domain.
- **P02** Release records; blue-green or recreate per service; stop grace period; health checks; rollback; auto-rollback window after the switch; deploy locks. Depends on: P01. Risk: switching Caddy upstreams with zero dropped requests.
- **P03** Deploy a local build streamed to the daemon, or a registry image by digest with credentials; arch-mismatch check. Depends on: P02. Risk: streaming large images over the API.
- **P04** Encrypted secrets, `.env` import, redaction, named environments, `vps promote`. Depends on: P02. Risk: secrets key storage and rotation.
- **P05** Scoped tokens and roles, `vps mcp` with curated tools, audit log, hard-deny of privileged actions for non-owners, `promote-only` policy, `vps agent init`. Depends on: P04. Risk: a tool set small enough for agents yet complete.
- **P06** Managed Postgres and Redis on the app network, linking, `vps db connect` tunnel, `vps run`, pre-deploy hook. Depends on: P04. Risk: tunnelling database connections through the daemon API.
- **P07** S3-compatible targets, schedules, retention, restore to new or existing, server rebuild from a bucket. Starts with a spike: restic vs `pg_dump` + tar + age. Depends on: P06. Risk: restore correctness and time.
- **P08** Scheduled crons with timezone, timeout, retry, skip-if-running, history and alerts. Completes the MVP: dogfood by moving existing servers over one at a time. Depends on: P06.
- **P09** `vps init` stack detection, Dockerfile generation, compose import, full-stack starters. Depends on: P04.
- **P10** GitHub Action, git-ref deploys with deploy keys, push webhooks, commit statuses. Depends on: P05.
- **P11** Denials become approval requests bound to the exact action; soft delete; pre-migration snapshots. Depends on: P05, P07.
- **P12** `vps doctor`, signed `vps server upgrade` (until then, re-running the install upgrades in place), disk guard, opt-in hardening, metrics, crash-loop detection, notification channels. Depends on: P02.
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

### Architecture questions
- API transport: REST+JSON with generated OpenAPI, or Connect-RPC; streaming over SSE or WebSocket (planning, 2026-12-06)
- CLI-to-daemon trust without a domain: cert pinned at install, sslip.io, or WireGuard/Tailscale-only; lockouts and rate limits (planning, 2026-12-06)
- Caddy as a host systemd service using published localhost ports, or a container on a shared proxy network (planning, 2026-12-06)
- Rollback and rotated secrets: proposed default is that releases pin image + non-secret config, secrets stay current, and old env is restored only on an explicit flag (planning, 2026-12-06)
- Where the secrets key lives and how it rotates; log storage via Docker json-file or the daemon (planning, 2026-12-06)
- Final product and binary name, locked before P01 (planning, 2026-12-06)
