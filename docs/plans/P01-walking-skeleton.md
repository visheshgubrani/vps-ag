# P01 Walking skeleton

Format: 4
Kind: feature
Approved: 2026-12-06 all
Depends on: none
Touches: `go.mod`, `go.sum`, `cmd/kajo/`, `internal/`, `examples/hello/`, `Makefile`, `.golangci.yml`, `.gitignore`, `AGENTS.md`
Read: D001, D002, D004, D005, D006, D011, D012, D013, D014, D015, D016, D017, D020, D021, D022, D023, D024, D025, D026, D029; `docs/DATA-MODEL.md`; `docs/GO.md`; PRODUCT.md areas SERVER, ISOLATION, APP, ROUTING, OBSERVE, AGENT-1–3

## Goal
From a laptop, `kajo server add` turns a fresh Ubuntu or Debian VPS into a kajo server. `kajo deploy` in a repo with a Dockerfile then serves the app over HTTPS, at an sslip.io URL or its own domain. `kajo status` and `kajo logs` show what is running. Every command works with `--json`.

In:
- install over the system `ssh`, or `kajo server install` run on the server;
- preflight; daemon + Caddy; contexts and connection strings with one owner token;
- server-side builds of an uploaded source tree;
- `web` services in the `production` environment;
- HTTPS routing, per-app networks, memory limits and OOM protection;
- status and bounded logs.

Out:
- release retention, rollback, `worker` services and deploy strategies (P02);
- image deploys (P03);
- secrets and environments other than `production` (P04);
- scoped tokens and MCP (P05);
- databases and `kajo run` (P06);
- install from GitHub releases and self-upgrade (P12);
- coexisting with or taking over a busy 80/443 (P13).

## Requirements
Install
C1. `kajo server add <ssh-target>` runs the system `ssh`, so ssh-config aliases, ssh-agent and ProxyJump work. It installs as root or as a passwordless-sudo user, and never asks for or stores a password. It uploads the binary (`--binary <path>`, or the CLI itself when the server's OS/arch matches), then runs `kajo server install` there. On success:
- the daemon runs under systemd and the Caddy container runs;
- a context is saved and made current;
- the owner token is printed once.

C2. `kajo server install`, run as root on a server, does the same install and prints a connection string. `kajo context add <connection-string>` accepts it.
C3. Preflight runs before any change and reports every finding at once:
- unsupported OS or arch → `unsupported_os`;
- Docker present but older than 25 → `docker_too_old`;
- port 80 or 443 bound → `ports_busy`, naming the process or container;
- the network pool overlapping a host route → `subnet_conflict`;
- a host firewall (ufw, or iptables/nftables INPUT rules) that would block 80, 443 or 7443 → `firewall_blocks`, unless `--open-ports` is given, which adds allow rules.

On any failure, nothing on the server has changed: no packages, files, units or containers.
C4. RAM under 2 GB with no swap → a warning that heavy builds may fail. `--swap <size>` creates a swap file; without the flag nothing is created.
C5. Docker is installed from Docker's official apt repository only when missing. An existing Docker install is never upgraded or reconfigured; `daemon.json` is untouched (D021).
C6. Running `server add` or `server install` again on a kajo server replaces the binary and restarts the daemon. The new binary is renamed over the old one, because Linux refuses to overwrite a running binary (`ETXTBSY`). State, token and cert are kept, and app containers and Caddy keep serving throughout.
C7. After installing, the CLI calls the API through the address it saved. If it can't connect → `api_unreachable`, with a hint to open port 7443 in the provider's firewall; the context is still saved.
C8. An `ssh` failure or a 60 s connect timeout → `ssh_failed`, with ssh's last stderr lines. No context is saved.

API and trust
C9. The daemon serves the API over HTTPS on 7443 (configurable) with a self-signed cert generated at install and valid for 10 years. The pin is the SHA-256 of the cert's public key (SPKI), so a renewed cert with the same key keeps every connection string valid. The CLI accepts only the pinned key; anything else → `cert_mismatch`, and the CLI never falls back to unpinned TLS.
C10. A request without a valid token → 401 `unauthorized`. Tokens are 256-bit random values, stored as SHA-256 hashes and compared in constant time. 10 failures from one IP within a minute → that IP gets 429 `rate_limited` for 10 minutes. The failure table holds at most 10,000 IPs, evicting the oldest, so a scan from many IPs can't grow memory. The token never appears in logs, errors, operation output or `--json` output, except its one-time display at install.
C11. The `KAJO_CONNECT` env var holding a connection string overrides the current context. `kajo context add -` reads the string from stdin, keeping the token out of shell history and process lists. A malformed string → `connect_invalid`, with the token masked in the message.

Deploy
C12. In a directory containing `kajo.yaml`, `kajo deploy`:
1. uploads the source: files `git ls-files` would include (all files outside git), minus `.dockerignore` matches;
2. builds the image on the server under the build limits;
3. starts every `web` service's new container on the app network with its memory limit;
4. waits until all of them pass their health checks;
5. switches all routes to the new containers in one atomic Caddy config load;
6. removes the previous containers.

It streams progress and ends with each service's URL.
C13. A failed build or any failed health check leaves every previous container serving: no route is switched, and the new containers are removed. It returns `build_failed` or `health_check_failed` with the last 50 lines of the build or container log. A build that hits its memory cap → `build_oom`.
C14. `kajo.yaml` version 1 holds the app name, plus per service:
- `build` (context, Dockerfile);
- `port`;
- `health` (path, timeout);
- `memory`;
- `domains`.

Defaults: health `GET /` expecting 2xx–3xx within 60 s, memory 512 MB. Validation:
- unknown field → `manifest_invalid` naming it;
- no manifest → `manifest_missing`, with a hint;
- app and service names must match `[a-z0-9-]{1,40}`;
- domains must be valid hostnames.

C15. A service without `domains` is served at `https://<service>.<app>.<dashed-ip>.sslip.io`. Service and app are separate labels, so no label is longer than 40 characters. The address comes from the server's public IPv4: the address the CLI reached, resolved if it is a hostname (`--public-ip` overrides). If that isn't a public IPv4 (a private or Tailscale address, for example), the deploy fails with `public_ip_unknown`, asking for `--public-ip` or `domains`. Certificate failures for any domain show in `kajo status`.
C16. A second deploy to the same app and environment while one runs → 409 `deploy_locked`, naming the running operation. Deploys to different apps run concurrently. The lock is the running operation's row (D026), so it holds across concurrent requests and never outlives a crash. A first deploy creates the app, the environment, its subnet and the operation in one transaction; of two racing first deploys, one gets 409.
C17. Uploads over 500 MB (configurable) → `upload_too_large` before any build. Tar entries that escape the build context (`..`, absolute paths, symlinks pointing outside) → `upload_invalid`. Any environment other than `production` → `env_unsupported`.
C26. Each deploy whose build succeeds records a release: the image digest per service, the resolved manifest and its schema version, the git SHA the CLI reports (HEAD, in a git checkout), and the actor. On success the release becomes `healthy`, and the environment's current release, runtime generation and routes switch in one transaction (D025). A failure after the build leaves the release `failed` and the environment unchanged. A route whose host another app already holds → `domain_taken`, before anything is switched.

Isolation
C18.
- Each (app, environment) gets its own Docker network with a /24 from kajo's pool (D021). Containers of one app cannot reach another app's containers. Caddy joins each app network.
- 100 app networks can exist on one server.
- Caddy's admin API is reachable only through its host unix socket, never from any container.
- Caddy's upstreams always use the container's per-generation alias, derived from the operation that started the container and its service. The alias is unique on the server and at most 63 characters (D015). It is never a shared alias like `web` (Caddy sits on every app network, so one app's traffic could reach another), and never the container name `kajo-<app>-<env>-<service>-<gen>`, which can exceed the DNS label limit. Short aliases are only for traffic inside an app.

C19. Every service runs with its memory limit. The daemon (systemd `OOMScoreAdjust`) and Caddy (`oom_score_adj`) are protected, so the kernel kills an app first. Builds run under a memory cap (default: half the server's RAM).

Status, logs and CLI contract
C20. `kajo status` lists each app and service: state, health, current release (sequence number and image digest), URL, certificate state, and the last deploy's time and result.
C21. `kajo logs <app> [--service s] [--since d] [--grep re] [--lines n] [--follow]` returns at most 200 lines or 32 KB per call (by default and as the maximum), with a cursor to page back. `--follow` streams until interrupted.
C22.
- Every command accepts `--json`. Errors print `{code, message, hint, next}` and exit with a stable non-zero code per error class.
- Without a TTY no command prompts; missing input → `missing_flag`, listing the flags.
- Timestamps are UTC RFC 3339.

C23. Restarting the daemon leaves app containers and Caddy serving. On boot, interrupted operations are marked failed and Caddy's config is reloaded from state (D017). On boot, kajo-labelled app containers that belong neither to an environment's runtime generation nor to a running operation are removed. After a failed operation, only that operation's containers are removed, so a deploy running in another app is never touched and no orphans keep using memory.
C24. Against a server with 20 deployed apps:
- `status` and non-follow `logs` return in under 1 s;
- deploy overhead, excluding build time, is under 30 s for the example app;
- daemon idle RSS is under 50 MB.
C25. After a server reboot, Caddy serves its last config before the daemon starts (`--resume`), and the daemon then reloads config from state. The admin socket's directory is created at boot as root 0700 (systemd-tmpfiles), and the directory, not the socket file, is bind-mounted into Caddy.
C27. The daemon applies pending migrations at start, in one transaction (D029):
- Before applying them, it writes a `VACUUM INTO` snapshot of the state DB into `/var/lib/kajo/snapshots/` (0600, last 3 kept). With nothing pending it writes no snapshot.
- A failed migration leaves the DB unchanged, and the daemon exits with the error.
- A daemon that finds applied migrations newer than it knows starts normally.

## Design
Module `github.com/visheshgubrani/kajo` (D013). The GitHub repo is renamed to `kajo` before T02. Server layout:
- `/usr/local/bin/kajo` and `kajo.service`;
- `/var/lib/kajo/` holds the state DB, `tls/`, `ops/` logs and `snapshots/`;
- `/run/kajo/caddy/` (created by systemd-tmpfiles, bind-mounted into Caddy), holding `admin.sock`.

`kajo.service` runs after and requires `docker.service`. The daemon is Linux-only. Health checks dial container IPs on the app network, so `make test-integration` runs on Linux Docker only (macOS Docker Desktop can't route to bridge IPs).

CLI config: `~/.config/kajo/contexts.yaml` (0600). The daemon runs as root: Docker socket access is root-equivalent anyway.

API `/v1` (D016). The shared types and the error-code → exit-code table live in `internal/api`, the contract owner:
- `GET /v1/server` → server ID and name, version, OS/arch, CPU, memory, disk.
- `POST /v1/apps/{app}/envs/{env}/deploys` (manifest + git SHA + gzipped tar) → 202 `{op_id}`. Errors: 400 `manifest_invalid` | `upload_invalid` | `env_unsupported`, 409 `deploy_locked` | `domain_taken`, 413 `upload_too_large`.
- `GET /v1/ops/{id}` → state, steps, result.
- `GET /v1/ops/{id}/events` → SSE stream of log lines, ending with the final state.
- `GET /v1/apps` → status rows (C20).
- `GET /v1/apps/{app}/envs/{env}/logs?service&since&grep&lines&cursor[&follow]` → lines + cursor, or SSE.

CLI verbs: `server add`, `server install`, `daemon`, `context add|list|use|remove`, `deploy`, `status`, `logs`, `version`.

Error codes are the C-item codes plus `not_found` and `internal`. State is SQLite with forward-only migrations, holding the P01 entities of `docs/DATA-MODEL.md`:
- server: ID, and a name defaulting to the hostname;
- token: the full shape with scopes, but only the owner row in P01;
- app, environment, release, operation and route.

There is no services table; an environment's services are those in its current release's config. Columns are the builder's call within DATA-MODEL.md's rules. The example app `examples/hello/` (Dockerfile + `kajo.yaml`) is used by tests and acceptance.

```mermaid
sequenceDiagram
  participant CLI
  participant D as Daemon
  participant Dk as Docker
  participant C as Caddy
  CLI->>D: POST deploys (manifest + tar)
  D-->>CLI: 202 op_id, or 409 deploy_locked
  CLI->>D: GET ops/{id}/events (SSE)
  D->>Dk: build image under memory cap
  D->>Dk: create container on app network
  D->>Dk: health check via container IP
  D->>C: load config with new upstream (routing lock)
  D->>Dk: remove previous container
  D-->>CLI: final state + URLs
```

Owners (all new):
- API contract and error codes → `internal/api`.
- Persistence and migrations → `internal/store`.
- Docker access → `internal/docker`.
- Caddy config rendering and loading → `internal/caddy`.
- Operations, locks and boot recovery → `internal/ops`.
- Deploy flow → `internal/deploy`.
- Preflight and install → `internal/install`.
- Daemon HTTP server, TLS, token auth, rate limiting and SSE → `internal/daemon`.
- Secret wrapper type → `internal/secret` (leaf).
- CLI output, errors and exit codes → `internal/cli`.

Imports flow: `cmd/kajo` → `internal/cli`, `internal/daemon` → `internal/deploy`, `internal/ops`, `internal/install` → `internal/docker`, `internal/caddy`, `internal/store` → `internal/api`, `internal/secret`. Env reads and `os/exec` are limited to the files and packages GO.md §9 names. Nothing imports `internal/cli` or `internal/daemon`.

| Question | Decision | Rejected | Why |
| --- | --- | --- | --- |
| Build path | Decided by T01 | — | Whether BuildKit through the Engine API takes an uploaded tar and a cgroup memory cap is unknown |
| Deploy switch in P01 | Start new → health → switch → remove old | Stop old, then start new | Zero downtime from day one; P02 adds rollback, the rollback window and retention |
| Getting the daemon onto the server | Copy over ssh (`--binary`, or the CLI itself) | Download from GitHub releases | No releases exist until P12 |
| Which files to upload | `git ls-files --cached --others --exclude-standard`, then `.dockerignore` | A gitignore parsing library | Exactly matches git, including nested and global ignores |
| CLI framework | cobra | stdlib `flag` | Nested verbs, help and completion; a hand-rolled version runs to hundreds of lines |
| SQLite driver | modernc.org/sqlite | mattn/go-sqlite3 | CGO-free cross-compiling (D001) |
| Docker access | Official Docker Go client | Raw HTTP on the socket | Build, network and log streaming APIs are large |
| YAML | go.yaml.in/yaml/v3 with known-fields checking | gopkg.in/yaml.v3 | The gopkg path is archived; the fork is the maintained one |
| CLI credentials | Contexts file (0600) + `KAJO_CONNECT` | OS keychain | Headless agents and CI have no keychain |
| Test diffs | go-cmp | testify, or `reflect.DeepEqual` | Readable diffs with no second assertion dialect (D022) |
| Lint install | Pinned `go install` into `.bin/` | A tool directive in `go.mod`, or `go run …@v` on every check | Keeps lint dependencies out of kajo's module graph, and checks stay fast |
| Vulnerability scan | govulncheck in the Full check | GitHub Dependabot alerts alone | It checks reachable call paths, and the daemon runs as root and faces the internet |
| What the pin hashes | Public key (SPKI) | Leaf cert DER | Cert renewal with the same key keeps connection strings valid |
| Token hashing | SHA-256 + constant-time compare | bcrypt or argon2 | Tokens are 256-bit random; slow hashes would cost CPU on every request on a 1 vCPU server |
| Health check path | Daemon dials the container IP | Probe via `docker exec`, or a temporary published port | No port bookkeeping and no tooling needed in app images; the daemon only runs on Linux |

## Tasks
- [x] P01-T01 Spike: choose the server-side build path
  Done when: the Log records the result against this rule:
  - If the Engine API with BuildKit accepts an uploaded tar context, streams progress, and runs build steps under a cgroup parent with a memory cap → use the API.
  - Else if a `docker buildx build -` subprocess meets all three → use it.
  - Else → block.
- [x] P01-T02 Scaffold the module and the CLI contract
  Done when:
  - C11 and C22 hold, with tests for `--json` errors, exit codes, `missing_flag` without a TTY, and masked malformed connection strings.
  - `make dist` cross-compiles linux/amd64, linux/arm64 and darwin/arm64.
  - `.golangci.yml` enables the linters in GO.md §12: `depguard` encodes the import direction and the `os/exec` allowlist, and `forbidigo` encodes the env and output bans. A deliberate violation of each ban fails `make check`.
  - `make fmt`, `make check` and `make check-full` behave as GO.md §1 says and pass on the scaffold. AGENTS.md lists them as verified commands.
- [x] P01-T03 Build the daemon core: store, HTTPS, tokens, operations
  Done when: C9, C10, C16, C23 and C27 hold, tested for:
  - a wrong cert rejected;
  - 401 on a bad token, 429 on the 11th failure;
  - a concurrent deploy getting 409, including two racing first deploys of a new app;
  - a failed migration leaving the DB unchanged, and a daemon starting on a DB with an unknown newer migration;
  - the failure table staying at 10,000 entries under a many-IP scan;
  - interrupted operations marked failed, and their containers removed, after the daemon is killed mid-deploy.

  Checkpoint: the API, operation and lock seam that every later task and phase copies.
- [x] P01-T09 Fix review findings
  Done when: every finding that Review 1 routes to P01-T09 is fixed, each with a test.
- [x] P01-T04 Manage Caddy and app networks
  Done when: C18, the Caddy part of C19, and the Caddy part of C23 (config reloaded from state on boot) hold. Integration tests against local Docker cover:
  - 100 networks created;
  - Caddy attached to all 100, with start time and memory recorded in the Log;
  - a cross-app connection refused;
  - two apps that both have a `web` service, each routed to its own container;
  - the admin API unreachable from a container;
  - routes restored after Caddy restarts, including with the daemon stopped (C25).
- [x] P01-T05 Deploy a Dockerfile app
  Done when: C12–C17 and C26 hold. Integration tests cover:
  - `examples/hello/`;
  - a failed build, and a two-service app whose second service fails its health check, each leaving every previous container serving and no route switched; the health-check failure also leaves a `failed` release and the current release unchanged;
  - a second app claiming the first app's domain → `domain_taken`;
  - `build_oom`;
  - an oversized upload, an escaping tar entry, and an unknown manifest field.
- [x] P01-T06 Add status and logs
  Done when: C20 and C21 hold, including the size caps, cursor paging, `--grep`, and `--follow` ending cleanly on interrupt.
- [x] P01-T07 Install over ssh and on the server
  Done when: C1–C8, C25 and the daemon part of C19 hold, including a re-install while the daemon is running. The daemon listens on the API port stored in the server row, and rejects an invalid port override. Preflight is tested against recorded fixtures of busy ports, firewalls and overlapping routes, and a failed preflight changes nothing.
- [x] P01-T08 Measure the performance targets
  Done when: C24's three numbers are in the Log, with the command that measured each against 20 deployed copies of `examples/hello/`.
- [x] P01-T10 Fix review findings
  Done when: every finding that Review 2 routes to P01-T10 is fixed, each with a test.

## Acceptance
Auto:
- `make check` → pass
- `make test-integration` (needs Docker on Linux) → pass
- `python3 /home/akira/.claude/skills/clean-dev/scripts/check_docs.py .` → 0 errors
Manual (needs a VPS you can wipe, plus one of your existing servers):
- On a fresh Ubuntu 24.04 VPS: `kajo server add <alias> --binary dist/kajo-linux-<arch>` → context saved. Then `cd examples/hello && kajo deploy` → the HTTPS URL loads with a valid certificate. `kajo status` and `kajo logs hello` show it.
- On an existing server with nginx on 80/443: `kajo server add <alias>` → `ports_busy` naming nginx, and nothing on the server has changed.
- With a curl loop running against the app, `sudo systemctl restart kajo` on the server → no failed requests.
- Reboot the server → the app serves again, and `kajo status` works once the daemon is up.
- Deploy a version whose health check fails → the old version keeps serving, and the error shows the container's log tail.

## Log
### P01-T01 · 2026-12-06
Result: use the `docker buildx build -` subprocess (Docker 29.10, buildx 0.39, cgroup v2, systemd driver).
- Engine API `/build` with BuildKit: accepts the uploaded tar and streams progress (protobuf in `moby.buildkit.trace` aux), but ignores `cgroupparent` and `memory`: RUN steps landed in `system.slice:docker:<id>` and a 300 MB allocation under a 128 MB `memory` option survived. Fails the rule.
- `buildx build -` (tar on stdin, `--progress=plain`, `--cgroup-parent kajo-build.slice`): RUN steps run in `/kajo-build.slice/buildkit/<id>`, so a `MemoryMax=` on that slice caps every step (cgroup v2 limits are hierarchical). Meets all three.
- Not run here: writing `memory.max` on the slice needs root, so the OOM itself is exercised by T05's `build_oom` integration test.
Consequence: the server needs the docker CLI and buildx plugin; install writes `kajo-build.slice` with the build cap.

### Review 1 · 2026-12-06
Checkpoint review of P01-T03 (99c1c9a), in a fresh context.
- `internal/ops/runner.go` `finish` — a failed op that is already an environment's `active_op_id` has its serving containers removed (a switch followed by a cleanup error, or SIGTERM in the last step) — skip cleanup for live op IDs, and test a switch-then-fail op → P01-T09
- `internal/ops/runner.go` `Recover` — one failed orphan removal aborts boot, so the daemon crash-loops — log each failed removal and continue; only store errors stay fatal → P01-T09
- `internal/ops` recovery tests — nothing proves a container of an `active_op_id` survives boot — add that fixture and assert it is kept (unit and integration) → P01-T09
- `internal/cli/root.go` `versionCommand` — `kajo version` fails offline with exit 5 or 6 — keep it local; the client tests cover pinning and auth until `status` lands → P01-T09
- `internal/daemon/config.go` `LoadConfig` — the API port comes from env or `:7443`, while the server row's port is never read, and a bad override is ignored — read the row in the daemon, reject a bad override → P01-T07 (install writes the port) → fixed in P01-T07
- `internal/ops/runner.go` `run`/`finish` — shutdown-time finishing had no deadline — 30 s timeout → fixed
- `internal/ops/runner.go` `Start` — a missing environment became 500 `internal` — map it to `not_found` → fixed
- `internal/ops/logs.go` `write` — op log write errors were dropped — stop writing and log the error once → fixed
- `internal/store` — `SetServerSettings` had no caller; `EnvLockKey` was exported for no importer — deleted; unexported → fixed
- `internal/store/migrate.go` `migrate` — first boot snapshotted an empty database — skip when nothing is applied → fixed
- `internal/store/operations.go` `StartOp` — redundant holder app/env assignment — removed → fixed
- `internal/daemon/ratelimit.go` — full-IPv6 keys and eviction that favours blocked peers → backlog
- `internal/daemon/daemon.go` — unbounded TLS handshake warnings from scanners → backlog
- T04's Done when now names the Caddy part of C23, so the deferral isn't lost → fixed
Choices: all accepted except `kajo version` calling the API (routed above). Checkpoint stays until P01-T09 passes.

### Ready for review · 2026-12-08
P01-T09 (020e01b) addresses the four Review 1 findings routed to it; the T03 checkpoint awaits clearing. Full check → pass. Docs check → 0 errors.

### P01-T03 · cleared · 2026-12-08
P01-T09 (020e01b) verified in a fresh context: all four Review 1 findings fixed. The test helper that sets active_op_id now waits on SQLite locks. A failed FinishOp keeps that op's containers until the next boot's recovery removes them, which is intended.

### P01-T04 · 2026-12-08
Measured by `go test -tags integration -run TestCaddyJoinsHundredAppNetworks -v ./internal/ops/` on local Docker 29.10 (cgroup v2):
- 100 app networks created in 3.6 s;
- Caddy started, joined all 100 and answered on its admin socket in 3.8–4.0 s;
- Caddy memory with 100 networks and an empty config: 15–16 MB.

### P01-T08 · 2026-12-09
Measured by `scripts/measure-c24.sh <context> <ssh-target>` against an Ubuntu 24.04 VPS (x86_64, 4 GB RAM, Docker 29.10) with 21 apps: 20 copies of `examples/hello/` plus `hello`. The CLI ran on a laptop about 170 ms round trip away.
- `status`, slowest of 5: 668 ms (target < 1 s). Server-side 100–120 ms, timed by curl on the server; the rest is three round trips (TCP, TLS, request).
- `logs`, non-follow, slowest of 5: 645 ms (target < 1 s). Server-side 7–10 ms. `hello` writes no log lines, so these pages are empty.
- Deploy overhead, worst of 20: 1.2 s (target < 30 s). Totals were 1.4–1.9 s, with cached builds taking 0.5–0.8 s.
- Daemon RSS after 60 s idle: 24 MB (target < 50 MB).

### Ready for review · 2026-12-10
Full check → pass (lint 0 issues, unit and `-race` integration tests, govulncheck clean, dist). Docs check → 0 errors; 4 warnings about task-numbered Log headings, which the T01/T04/T08 results need. Phase diff → `internal/deploy/deploy.go` at 447 lines is one flow, kept; `memoryBytes`/`diskBytes` are per-OS build-tag variants.
Pre-flight fixes: requirement and decision IDs removed from code comments; install split into `firewall.go`, `units.go`, `docker.go`, and the CLI's ssh session into `ssh.go`; `cmpOr` replaced by `cmp.Or`. The T08 script is now `scripts/measure-perf.sh` deploying `perf-NN` apps (the logged run used `c24-NN`); `scripts/` is outside `Touches:`.
`P01-T07 Print install warnings once` is a follow-on fix found on a real VPS, under T07's ID. The T01–T03 `Follow-up:` trailers are done (buildx in T07, Caddy reload in T04), except the Log-heading warning.
Manual: the builder ran the first step and a re-install under a curl loop (no failed requests) on a test VPS; not marked passed. The nginx, daemon restart, reboot and failed-health steps are not run.

### Review 2 · 2026-12-10
Phase review of BASE edd6ef540c9d..59e1f4a, in a fresh context. `make check-full` rerun → pass. Install and status/logs were read by two sub-reviewers; each finding below was checked against the code, and the first was reproduced with `docker logs` (3000 lines: `--until <line 1000> --tail 1000` returns 0 lines, without `--tail` 1000).
- `internal/observe/logs.go` `Logs` — Docker applies `Tail` before `Until`, so each page asks for the newest 1000 lines and filters them by the cursor: paging back stops after the newest 1000 lines with an empty cursor, and a sparse `--grep` scans only those (C21) — page backwards by time windows without `Tail`; integration test with more than 1000 lines and a sparse grep → P01-T10
- `internal/observe/logs.go` `Logs` cursor — the cursor is a bare timestamp and the next page keeps only lines strictly before it, so lines sharing the boundary time (across services, or split by the 32 KB cut) are never returned — a cursor that can't split equal timestamps; test with equal times at the cut → P01-T10
- `internal/observe/logs.go` `Logs` cursor — a line with no parsable time gets the zero time; as the oldest line it yields a cursor that parses as "no cursor", so paging repeats the newest page — never emit or accept a zero cursor → P01-T10
- `internal/observe/logs.go` `Follow` — the first burst is capped by lines only (no 32 KB budget across containers), and a new generation after a redeploy sends 200 lines whatever `--lines` says (C21) — apply the same line and byte budget to the backlog → P01-T10
- `internal/cli/observe.go` `followLogs` — a stdout write error (`kajo logs -f | head`) or a decode error is reported as `api_unreachable` — return those errors as they are; keep `api_unreachable` for a stream that really ended → P01-T10
- `internal/install/install.go` `Install` — on a re-install `prepareState` opens the store, which migrates and snapshots, while the old daemon still runs on the DB (C27: the daemon applies migrations at its start) — stop the daemon before preparing state, then start it; containers and Caddy are untouched → P01-T10
- `internal/install/install.go` `waitDaemon` — 30 s covers the first Caddy image pull and admin-API wait on a fresh server, and a Caddy that fails to start is only logged while install reports success (C1: the Caddy container runs) — wait longer and check that `kajo-caddy` is running before reporting success → P01-T10
- `internal/install/install.go` `storedPort` — any error reading the stored port (such as a busy DB) falls back to 7443, which `prepareState` then writes over the stored port (C6: state kept) — fall back only when the DB doesn't exist, else fail → P01-T10
- `internal/cli/ssh.go` `sshSession` — a target starting with `-` reaches ssh as an option (`-oProxyCommand=…`) — reject a leading `-` → P01-T10
- `internal/docker` — the build doc comment had a cut sentence; `RoleBuild`, `ContainerInfo.StartedAt` and `ConnectNetwork`'s aliases had no user; `caddy.Manager.Connect` had no caller — fixed, deleted → fixed
- `internal/store/migrations/0002_route_port.sql` — requirement and decision IDs in a comment — removed → fixed
- `internal/observe/status.go` `Status` — one environment's error fails status for every app → backlog
- `internal/observe/status.go` and `internal/cli/observe.go` — `status <app>` probes every app then filters in the CLI, with unbounded probe concurrency → backlog
- `internal/install/preflight.go` `checkPorts` — a container publishing the API port isn't named, and a missing `ss` only warns → backlog
- `internal/install/firewall.go` — `ufw status` hides the default policy (an allow-by-default ufw reads as blocking), app profiles aren't resolved, iptables rules are read loosely; `--open-ports` is the way out → backlog
- `internal/cli/server.go` `serverAdd` — on `api_unreachable` the new token is only in the contexts file, never shown → backlog
- `internal/cli/server.go` — the binary is uploaded to `/tmp`, which fails under `noexec` and is left behind if ssh drops → backlog
Intended: `scripts/measure-perf.sh` outside `Touches:` (AGENTS.md lists it); `memoryBytes`/`diskBytes` are per-OS build-tag variants; `deploy.go` at 447 lines is one flow; the second `P01-T07` commit is a fix found on a real VPS; the flagged `P256` in `tls.go` is a curve name, not an ID; the docs-check warning on task-numbered Log headings is accepted, since the plan asks for those results.
Choices: all accepted. The 32 KB log cap counts log text, not the JSON envelope. The server row's public-IP override, which nothing writes yet, winning over the CLI's address matches DATA-MODEL.

### Ready for review · 2026-12-10
P01-T10 (db436bf) addresses the nine Review 2 findings routed to it, each with a test. Full check → pass. Docs check → 0 errors. The new 2601-line paging integration test fails on the old code (1000 lines). A re-install on a test VPS under a request loop stopped the daemon before touching state and dropped no requests.

### Review 3 · 2026-12-10
Waived by the user: P01-T10 (db436bf) was not verified in a fresh context. Its commit lists a test per Review 2 finding, and the full check passed.

### Outcome · 2026-12-10
Delivered: `kajo server add`/`server install`, `kajo deploy` of a Dockerfile app with HTTPS on sslip.io or its own domain, `kajo status` and bounded `kajo logs`, all with `--json`; C24 measured on a VPS. Verified P01-T09; P01-T10 verification waived.
Specs: none; no C-item was tagged, so they stay in this plan (backlog: write the specs).
Manual: pending: ports_busy with nginx, daemon restart under a curl loop, reboot, failed health check. A fresh install, deploy, status and logs, and a re-install under a curl loop ran on a test VPS without failures.
Backlog: +2

