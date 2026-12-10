# Product

What we want to build and for whom. This is target behavior, not built behavior. As each phase ships, the behavior it built moves into a spec under docs/specs, and the spec wins over this file. Phase status lives only in [ROADMAP.md](ROADMAP.md). The reasons behind the stack live in [DECISIONS.md](DECISIONS.md).

The product, binary and CLI are named `kajo` (D013). How the parts fit: [ARCHITECTURE.md](ARCHITECTURE.md).

## Problem

Indie devs and small teams run apps on a handful of VPSes. Each server ends up deployed a different way: a different user, key, proxy and deploy script, and backups that may or may not exist. AI coding agents can deploy today only if they are handed root SSH. That lets them delete anything and read every secret, with no audit trail and no undo.

Existing tools miss this:
- **Coolify:** heavy, with an MCP server that has only a few tools (no create, no rollback).
- **Dokploy:** its MCP story is disputed; one report has it exposing its whole API as about 500 tools.
- **Kamal:** works over SSH, with no agent interface, databases or backups.
- **Haloy, Sidekick:** CLIs in beta, with no agent interface.

**The core job:** a developer, or the agent working for them, says "deploy" and gets a running HTTPS app with its database, secrets, backups and crons. The agent works through a narrow, scoped, audited interface. Nobody hands out SSH keys.

## Personas

- **Solo/indie dev:** 1–10 VPSes (Hetzner, Oracle, DigitalOcean and similar) and several projects. Wants deploys to just work. Uses Claude Code, opencode or Codex.
- **Small team (up to 10 people):** shares servers and runs staging and production with CI. Needs per-person and per-agent access, and a record of who did what.
- **AI coding agent:** acts for a developer. Needs a small, discoverable, machine-readable interface, and must never be able to do irreversible damage without a human.
- **CI runner:** deploys on push with a token limited to one app and environment.

## Use cases

- **UC1 Add a server.** `kajo server add <ssh-target>` runs through the system `ssh` binary, so ssh-config aliases, ssh-agent, ProxyJump and FIDO2 keys all work. It installs Docker, the daemon and Caddy. Where the CLI can't reach the server over SSH, running `kajo server install` on the server does the same install and prints a connection string for `kajo context add`. A one-line `curl` installer arrives with signed releases. On an existing server it never touches what is already running. If ports 80/443 are taken, it stops before changing anything and reports what holds them (takeover and coexist modes: UC15).
- **UC2 First deploy of a repo.** `kajo init` writes `kajo.yaml`, plus a Dockerfile if one is missing. `kajo deploy` returns an HTTPS URL: a custom domain, or `app.<ip>.sslip.io` when there is no domain.
- **UC3 Full-stack app.** Web + worker + Postgres + Redis + cron declared in one `kajo.yaml`. Services reach each other by name on the app's private network, and `DATABASE_URL`/`REDIS_URL` are injected.
- **UC4 Agent deploys.** Over MCP the agent inspects the project, plans (a dry-run diff), deploys, streams progress, health-checks and reports the URL. On failure it gets the relevant excerpt, not thousands of log lines.
- **UC5 Env and secrets.** Set values or import a `.env` per environment. Agents can set values and list names, but the API never returns values to them.
- **UC6 Environments.** Staging and production per app, with separate secrets, databases and domains, optionally on different servers. Promoting staging to production reuses the same image digest. Preview environments per pull request come later.
- **UC7 Rollback.** `kajo rollback` takes seconds. If a new release fails its health check, the old one keeps serving. If it fails inside the window after the switch, the tool switches back by itself.
- **UC8 Databases.** Managed Postgres and Redis first, MySQL/MariaDB and MongoDB later. They are private to their app's network. Humans connect through `kajo db connect`, a tunnel.
- **UC9 Backups and restore.** Scheduled, encrypted database dumps and volume backups to any S3-compatible store (Cloudflare R2, RustFS on another VPS, Backblaze B2, AWS S3), with retention. Restore goes to a new database by default. A new VPS can be rebuilt from the bucket.
- **UC10 Jobs.** One-off `kajo run app -- npm run migrate`, a pre-deploy hook for migrations, and scheduled crons. All run in the release image with the app's env.
- **UC11 CI/CD.** A GitHub Action or `kajo deploy` with a CI token, push-to-deploy webhooks, and image deploys built in CI.
- **UC12 Observe and debug.** `kajo status` and bounded `kajo logs` from the first release. `kajo doctor`, metrics and notifications later.
- **UC13 Access.** Create, scope, expire and revoke tokens for agents, CI and teammates, with an audit log of who did what and when.
- **UC14 Approve risky actions.** Non-owner tokens are first hard-denied privileged actions, with a hint naming the command an owner would run. Later the denial becomes an approval request that a human approves with `kajo approve <id>` or from a notification. An approval is bound to that exact action and its parameters.
- **UC15 Adopt existing servers.** Coexist with or take over an existing nginx or Caddy, bring pm2/systemd/compose apps in as containers, and move an app between servers.
- **UC16 Upgrade the tool.** Upgrading the daemon never stops apps or Caddy.

## Security model

This section states what is a security boundary and what is not, so nobody is misled about what an agent token protects.

- **Hard boundary, enforced by token scopes and the API.**
  - A token acts only on the servers, apps and environments it was issued for.
  - No token gets a host shell or host files.
  - A staging deployer cannot touch production, other apps, other apps' databases, or the host.
  - Non-owner tokens cannot delete apps, databases or volumes, restore over existing data, read secret values, manage tokens, or change server settings.
- **Not a boundary: redaction.** Any token that can ship *code* to an environment can make that code print or send that environment's secrets. Redaction (`[secret:NAME]` in logs, MCP output, errors and audit entries) stops *accidental* leaks into an LLM's context, not deliberate exfiltration.
- **So production is protected by policy, not by redaction.**
  - An environment can be set to `promote-only`: it accepts only promoted or CI-built images, never source uploads from agents.
  - Production deploys can require approval.
  - Staging and production secrets are always separate.

## Requirements

IDs are area-prefixed (`DEPLOY-3`) so phase plans can cite them. They are never renumbered.

### SERVER
- SERVER-1 Bootstrap runs through the system `ssh` binary with root or a sudo user and any ssh-config host. Running `kajo server install` on the server is the fallback; it prints a connection string (D014).
- SERVER-2 Preflight before any change checks:
  - OS and arch;
  - RAM and swap (offers `--swap 2G` when RAM is under 2 GB and there is no swap);
  - whether ports 80/443 are free;
  - existing services and containers.

  If 80/443 are busy, the install stops and reports what holds them.
- SERVER-3 The daemon runs under systemd and upgrades itself from signed releases.
- SERVER-4 A disk guard prunes old images and build cache when free space runs low, and never touches images of retained releases.
- SERVER-5 `server list`, `server status`, `server upgrade`, `server remove`.
- SERVER-6 Opt-in hardening (firewall, unattended upgrades, SSH password login off) and `doctor` come later; each hardening step is asked for separately.

### ISOLATION
- ISOLATION-1 Each (app, environment) gets its own Docker network. Its services and databases reach each other by name, and nothing is reachable across apps unless explicitly linked.
- ISOLATION-2 Every service has a default memory limit, overridable in `kajo.yaml`.
- ISOLATION-3 The daemon, Caddy and managed databases get protective OOM scores (systemd `OOMScoreAdjust`, container `oom_score_adj`), so the kernel kills a runaway app first.

### APP and BUILD
- APP-1 `kajo.yaml`, committed in the repo, declares:
  - services (web, worker) with ports, health check, resources, volumes and domains;
  - jobs;
  - per-environment overrides.
- APP-2 There are four ways to supply an app:
  - Source upload (respects `.gitignore`/`.dockerignore`), built with BuildKit on the server under CPU and memory limits, with a build cache.
  - A local build streamed to the daemon, with no registry needed.
  - A registry pull of an image by digest, with registry credentials.
  - A git URL + ref with a deploy key (later, with CI/CD).
- APP-3 The CLI warns when the image arch doesn't match the server (an arm64 laptop building for an amd64 server).
- APP-4 A generated Dockerfile is written into the repo so it is visible and editable.
- APP-5 docker-compose files can be imported into `kajo.yaml`; running compose files as-is is not supported.

### DEPLOY and RELEASE
- DEPLOY-1 A release is immutable: image digest, resolved non-secret config, git SHA, and actor. The last N releases (default 10) are kept with their images.
- DEPLOY-2 Deploy strategy is set per service:
  - `blue-green` is the default for stateless web services: start the new container, health-check it, switch Caddy, keep the old one through the auto-rollback window, then drain it.
  - `recreate` is the default for any service with a volume, and for workers. It avoids two writers on one volume, at the cost of brief, documented downtime.
- DEPLOY-3 `stop_grace_period` sets how long a container gets after SIGTERM before SIGKILL.
- DEPLOY-4 If a new release fails its health check, the old one keeps serving and the release is marked failed. If it fails inside the post-switch window, traffic switches back automatically.
- DEPLOY-5 One deploy per app/environment at a time; a second caller gets an error naming the operation that holds the lock.
- DEPLOY-6 A pre-deploy hook runs once in the new image before the switch (for migrations). If it fails, the deploy stops and the old release keeps serving.
- DEPLOY-7 `kajo rollback` switches to an earlier retained release.

### ROUTING
- ROUTING-1 One Caddy per server, configured only by the daemon through Caddy's admin API. Config is re-applied from daemon state on boot and never hand-edited.
- ROUTING-2 Automatic HTTPS. Multiple domains per service, redirects, basic auth and IP allowlists.
- ROUTING-3 Without a domain, an app gets an sslip.io URL derived from the server IP.
- ROUTING-4 DNS-01 wildcard certificates and Cloudflare DNS automation come later.

### ENV and SECRETS
- SECRETS-1 Secrets are encrypted at rest. Values are redacted everywhere listed in the security model.
- SECRETS-2 `.env` import per environment. Export needs the owner scope.
- SECRETS-3 Database credentials are generated and stored as secrets.
- SECRETS-4 Secrets are not pinned to releases: deploys and rollbacks use the current secret versions, and only an owner can restore the versions a release recorded (D019).
- SECRETS-5 Every value set through the API or imported from `.env` is a secret; non-secret values are declared in `kajo.yaml` (D028).

### ENVIRONMENTS
- ENV-1 Environments are named per app (production, staging, custom names). Each has its own overrides, secrets, databases and domains, and can live on a different server.
- ENV-2 `kajo promote <from> <to>` deploys the same image digest to another environment.
- ENV-3 Each environment has a policy: `promote-only`, and later approval-required.

### DATA
- DATA-1 Managed Postgres and Redis/Valkey, then MySQL/MariaDB and MongoDB.
- DATA-2 Databases are private to their app's network and have resource limits.
- DATA-3 `kajo db connect` opens a tunnel for humans; there is no public database port by default.

### BACKUP
- BACKUP-1 Targets: any S3-compatible store, or local disk with a warning that it is not a real backup.
- BACKUP-2 Backups cover database dumps, named volumes, and the daemon's own state. A live Postgres data directory is never copied raw.
- BACKUP-3 Backups are encrypted client-side with a key shown once at setup. Losing that key loses the backups, and the docs say so plainly.
- BACKUP-4 Each backup has a schedule and retention (for example 7 daily, 4 weekly, 6 monthly).
- BACKUP-5 Restore goes to a new database by default. Restoring over existing data is owner-only, and later goes through approval.
- BACKUP-6 A whole server can be rebuilt from a bucket: apps, databases, secrets and routes.

### JOBS
- JOBS-1 One-off `kajo run <app> -- <command>` runs in the current release image with the app's env.
- JOBS-2 Scheduled crons in `kajo.yaml` have an explicit timezone (default UTC), timeout, retry, and skip-if-still-running.
- JOBS-3 Job history, logs and failure alerts.

### CICD
- CICD-1 Official GitHub Action, and generic token-based deploys from any CI.
- CICD-2 Push-to-deploy webhooks with signature verification.
- CICD-3 Commit status updates.

### OBSERVE
- OBSERVE-1 `kajo status` shows every app's health, current release and URL.
- OBSERVE-2 `kajo logs` supports since, grep and follow. Output is capped by default at 200 lines / 32 KB, with pagination.
- OBSERVE-3 Later:
  - events and CPU/memory/disk per app;
  - crash-loop detection;
  - notifications to Discord, Slack, Telegram, email or a webhook;
  - `kajo doctor`.
- OBSERVE-4 No metrics or log-search stack (Prometheus, Grafana, ELK) in the core.

### AGENT
- AGENT-1 Every command supports `--json` and has stable exit codes.
- AGENT-2 Errors are structured as `{code, message, hint, next}`, where `next` lists commands that would move forward.
- AGENT-3 Without a TTY the CLI never prompts; it fails and lists the missing flags.
- AGENT-4 `kajo plan` shows what would change. `apply` and `deploy` are idempotent.
- AGENT-5 Long operations return an operation ID that can be watched with `kajo op wait` and `kajo op logs`.
- AGENT-6 Failures come back summarized: the failing build step, the crash exit code, the last relevant lines, and likely causes (port mismatch, missing env var).
- AGENT-7 `kajo mcp` (stdio) offers a curated set of about 20 tools mirroring CLI verbs, and only the tools the token's scopes allow.
- AGENT-8 `kajo agent init` writes:
  - an instructions snippet for AGENTS.md/CLAUDE.md;
  - a Claude Code skill;
  - MCP config for Claude Code, opencode and Codex.

  The docs also ship as `llms.txt`.
- AGENT-9 `kajo exec` runs only inside an app container and needs its own scope. No interface runs commands on the host.

### ACCESS
- ACCESS-1 A token has a name, a kind (human, agent, ci), scopes, a resource selector (server, app, environment) and an expiry. Tokens are stored hashed.
- ACCESS-2 Built-in roles:
  - `owner`: everything.
  - `deployer`: deploy, rollback, logs, set env, list secret names.
  - `viewer`: read-only.
  - `ci`: deploy one app/environment.
- ACCESS-3 Privileged actions are hard-denied for non-owners, with a hint. Later the denial becomes an approval request bound to the exact action.
- ACCESS-4 The audit log is append-only. Each entry records actor, action, target, redacted parameters, result and time. The audit log is backed up.
- ACCESS-5 Later safety nets: soft delete for N days, and a database snapshot before migrations and destructive database actions.

## Non-functional targets

These are the source for ROADMAP `Constraints:`.

- **Scale:** solo devs and teams of up to 10 people plus their agents and CI, each with 1–10 servers. Designed for up to 50 apps per server and 20 servers per user, about 10× typical use.
- **Must never be lost:** database data, volumes, secrets, the backup key, the audit log.
- **Latency:**
  - CLI read commands under 1 s;
  - rollback under 10 s;
  - deploy overhead, excluding build and image pull, under 30 s;
  - install under 3 min;
  - first deploy of a repo with a Dockerfile under 10 min from a bare VPS.
- **Footprint:**
  - Daemon idle memory under 50 MB.
  - A 1 vCPU / 1 GB VPS runs the daemon, Caddy and small apps.
  - Heavy on-server builds (Next.js, Rust) need 2 GB RAM or swap; otherwise build locally or in CI.
  - No paid service is required, and there is no telemetry by default.
- **Platforms:** servers on Ubuntu 22.04/24.04 and Debian 12/13, amd64 and arm64. CLI on Linux and macOS, with Windows later.
- **Availability:**
  - A daemon restart or upgrade never stops app containers or Caddy.
  - CLI and daemon each support the previous version of the other.

## Not doing

- Kubernetes, Swarm, or one app spread across several servers.
- A hosted SaaS control plane.
- Serverless functions, email hosting, DNS hosting.
- Running docker-compose files as-is (import only).
- Non-Docker runtimes; pm2 and systemd apps are migrated into containers instead.
- Windows servers.
- Metrics or log-search stacks.
- Any shell on the host for agents.

## Feature tiers

- **MVP (P01–P08):**
  - install, deploy, HTTPS, status and logs;
  - releases and rollback, image deploys;
  - env, secrets and environments;
  - agent tokens, MCP and audit;
  - databases and one-off jobs, backups, crons.

  That is enough for all new deploys, and to move existing servers over by hand one at a time, starting with a server whose ports 80/443 are free or have been freed manually.
- **v1 (P09–P13):** project detection and templates, CI/CD, approvals and safety nets, server health and notifications, adopting existing servers.
- **Later:** web dashboard, preview environments, DNS automation, MySQL and MongoDB, self-hosted service templates (analytics, automation, uptime monitors), an optional team-wide aggregator across servers.
