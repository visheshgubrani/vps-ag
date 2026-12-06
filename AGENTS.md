# kajo

An agent-first deploy tool for VPSes. A daemon on each server runs Docker apps, Caddy, databases, backups and crons. A CLI and an MCP server let developers and their AI agents deploy with scoped tokens instead of SSH keys.
Stack: Go (one static binary for CLI, MCP server and daemon), Docker Engine API, Caddy admin API, SQLite.

## Commands
The Go commands are unverified until P01 creates the module; P01 replaces each with the checked command.
- Setup: `go mod download` (to be verified in P01)
- Format: `make fmt` (to be verified in P01)
- Dev: `go run ./cmd/kajo --help` (to be verified in P01)
- Test one file: `go test ./<package>/ -run <TestName>` (to be verified in P01)
- Fast check: `make check` (to be verified in P01)
- Full check: `make check-full` (to be verified in P01)
- Docs check: `python3 /home/akira/.claude/skills/clean-dev/scripts/check_docs.py .`
- Phase diff: `python3 /home/akira/.claude/skills/clean-dev/scripts/phase_diff.py <phase>`

## Where things live
One owner per concern. P01 creates the first owners and lists them here at its close; until then, search before adding shared code.

## When you change
- A CLI verb is added or changed → keep its `--json` shape and exit codes stable; from P05 on, add or update its MCP tool and the scope that guards it.
- A requirement in docs/PRODUCT.md ships → its built behavior moves into a spec under docs/specs, and PRODUCT.md points there.
- The `kajo.yaml` schema changes → it stays backward compatible (D011).
- A table or persisted file changes → update `docs/DATA-MODEL.md`; the migration follows D029.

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
