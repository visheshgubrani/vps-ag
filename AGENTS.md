# kajo

An agent-first deploy tool for VPSes. A daemon on each server runs Docker apps, Caddy, databases, backups and crons. A CLI and an MCP server let developers and their AI agents deploy with scoped tokens instead of SSH keys.
Stack: Go (one static binary for CLI, MCP server and daemon), Docker Engine API, Caddy admin API, SQLite.

## Commands
- Setup: `go mod download`
- Format: `make fmt`
- Dev: `go run ./cmd/kajo --help`
- Test one file: `go test ./<package>/ -run <TestName>`
- Fast check: `make check` (read-only, offline; first run installs the pinned golangci-lint into `.bin/`)
- Full check: `make check-full` (adds tidy, `make test-integration` on Linux Docker, govulncheck, `make dist`)
- Measure performance on a server: `scripts/measure-perf.sh <context> <ssh-target>` (deploys 20 apps)
- Docs check: `python3 /home/akira/.claude/skills/clean-dev/scripts/check_docs.py .`
- Phase diff: `python3 /home/akira/.claude/skills/clean-dev/scripts/phase_diff.py <phase>`

## Where things live
One owner per concern; search before adding shared code.
- API contract, error codes and exit codes, connection strings, the `kajo.yaml` schema → `internal/api`
- Secret wrapper type → `internal/secret`
- CLI verbs, output, errors, contexts, the pinned API client and the source upload → `internal/cli` (env only in `config.go`)
- SQLite state, migrations and every query → `internal/store`
- Docker Engine access, kajo's labels, network names and upstream aliases → `internal/docker`
- Caddy config rendering, the Caddy container and the routing lock → `internal/caddy`
- Operations, locks, op logs and boot recovery → `internal/ops`
- Deploy flow (upload, build, health check, release and route switch) → `internal/deploy`
- Status rows and app logs → `internal/observe`
- Shared integration-test harness (local Docker, test Caddy) → `internal/itest`
- Server install (preflight, Docker, binary, units, state, API cert, owner tokens) → `internal/install`; the ssh bootstrap → `internal/cli/server.go` and `ssh.go`
- Daemon HTTP server, TLS, token auth, rate limiting, SSE and wiring → `internal/daemon` (env only in `config.go`)
- Patterns: a mutating endpoint calls `ops.Runner.Start` with a `store.NewOp`; the lock is the operation row. Every routing change goes through `caddy.Manager.Sync`, reading routes from the store inside it

## When you change
- A CLI verb is added or changed → keep its `--json` shape and exit codes stable; from P05 on, add or update its MCP tool and the scope that guards it.
- A requirement in docs/PRODUCT.md ships → its built behavior moves into a spec under docs/specs, and PRODUCT.md points there.
- The `kajo.yaml` schema changes → it stays backward compatible (D011).
- A table or persisted file changes → update `docs/DATA-MODEL.md`; the migration follows D029.

## Gotchas
- Docker applies a logs `tail` before `until`, so paging back with both returns nothing past the newest lines; page by reading up to the cursor instead.
- A re-install opens the state DB, which migrates: stop the daemon first, since it applies migrations at its start.

## Rules
- Go code follows [docs/GO.md](docs/GO.md); `make check` enforces most of it.
- Never write server IPs, usernames, key paths, tokens or secret values into docs, logs, commit messages or test fixtures.
- Secret values never appear in logs, errors, MCP output or audit entries; redact them as `[secret:NAME]`.
- No API, CLI or MCP path runs commands on the host for a token; `exec` runs only inside app containers.
- The daemon changes routing only through Caddy's admin API, never by editing Caddy files.
- A daemon restart or upgrade never stops app containers or Caddy.
- Destructive or privileged actions are owner-only until approvals exist (P11).

## Workflow
Use the clean-dev skill. Status: [docs/ROADMAP.md](docs/ROADMAP.md). Product: [docs/PRODUCT.md](docs/PRODUCT.md). Decisions: [docs/DECISIONS.md](docs/DECISIONS.md). Architecture: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). Plans: docs/plans. Specs: docs/specs.
- Commit each task as `P07-T03 <task title>` with a `Check:` trailer.
- Never write status or progress in this file.
