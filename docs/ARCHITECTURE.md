# Architecture

## Overview
kajo is one Go binary with two roles: the **CLI** a developer, agent or CI runner uses (including `kajo mcp`), and the **daemon** that runs on every server (D001, D002). The CLI talks to each server's daemon over HTTPS on its own port, with a cert pinned at install and a token (D014). SSH is used only to install. The daemon owns everything on its server:
- Docker, through the Engine API (D004);
- one Caddy container that routes traffic to apps over per-app networks (D015, D021);
- its state in SQLite (D006).

Every change is a recorded operation under a per-environment lock (D017). Nothing is built yet. P01 builds the solid lines below; dashed lines arrive in later phases.

```mermaid
flowchart LR
  dev[Developer] --> cli[kajo CLI]
  ci[CI runner] --> cli
  agent[AI agent] -.-> mcp[kajo mcp]
  cli -->|HTTPS :7443, pinned cert, token| daemon
  mcp -.->|same API| daemon
  cli -->|ssh, install only| sshd[sshd]
  subgraph server[Each server]
    sshd -->|installs once| daemon[kajo daemon]
    daemon -->|Engine API| docker[Docker Engine]
    daemon -->|admin API, unix socket| caddy[Caddy container]
    daemon --> state[(SQLite state)]
    caddy -->|per-app networks| apps[App containers]
    apps -.-> dbs[(Managed databases)]
  end
  visitors[Visitors] -->|80/443| caddy
  caddy -->|ACME| ca[Let's Encrypt / ZeroSSL]
  daemon -.->|encrypted backups| s3[(S3-compatible storage)]
  daemon -.->|image pulls| registry[Container registry]
```

## Modules
| Package | Owns |
| --- | --- |
| `cmd/kajo` | the binary's entry point |
| `internal/cli` | CLI verbs, flags, output, errors, exit codes, contexts file |
| `internal/api` | API types, error codes with their exit and HTTP codes, connection strings, the `kajo.yaml` schema and its validation (leaf) |
| `internal/secret` | `secret.Value`, which never prints its value; token generation and hashing (leaf) |
| `internal/store` | SQLite state: connections, embedded migrations with snapshots, all queries, operation locks |
| `internal/docker` | Docker Engine API client, kajo's object labels, app network names and upstream aliases |
| `internal/caddy` | rendered Caddy config, the Caddy container, and the routing lock around every admin-API load |
| `internal/ops` | operation runner: start under lock, steps, capped log files, SSE follow, boot recovery and routing restore |
| `internal/deploy` | the deploy flow: upload checks and unpacking, builds, new containers, health checks, the release and route switch, removing previous containers |
| `internal/observe` | status rows (container state, live health probe, served certificate, release, last deploy) and app logs (paging, caps, grep, follow) |
| `internal/install` | turning a machine into a kajo server: read-only preflight, Docker from its apt repo, the binary, systemd units, state, the API cert and owner tokens |
| `internal/daemon` | HTTPS API on 7443, token auth, per-IP lockout, SSE, process wiring |

## Glossary
- **Server**: a VPS with the kajo daemon installed. Each server is independent; there is no central control plane.
- **Context**: the CLI's saved entry for one server: name, address, pinned cert fingerprint and token. The current context is the default target.
- **Connection string**: `kajo://<token>@<host>:<port>#sha256:<fingerprint>`, a context in one line, used by CI and agents through `KAJO_CONNECT`.
- **Daemon**: `kajo daemon`, the root systemd service on a server that owns Docker, Caddy and kajo's state there.
- **App**: one project declared by one `kajo.yaml`, made of services.
- **Environment**: a named copy of an app (`production`, `staging`) with its own network, secrets, databases and domains.
- **Service**: one container type inside an app: `web` services serve HTTP through Caddy; `worker` services have no route.
- **Manifest**: the `kajo.yaml` file in an app's repo that declares its services and per-environment overrides (D011).
- **Deploy**: building or pulling an image and switching an environment's services to it.
- **Release**: the immutable record of one deploy's image digest, resolved non-secret config, git SHA and actor. It is created once the image exists, and a deploy that fails after its build leaves a `failed` release (D019, D025).
- **Runtime generation**: the operation whose containers are serving an environment. Any operation that replaces containers starts a new one (D025).
- **Resource**: a database or volume that belongs to an environment and outlives releases (D027).
- **Operation**: one recorded, locked unit of change in the daemon, with an ID, steps, a capped log and a final state (D017).
- **Route**: a domain-to-service mapping that the daemon renders into Caddy's config.
- **Token**: a credential for the daemon API, with a kind (human, agent, ci), scopes, a resource selector and an expiry. Stored hashed.
- **Owner**: a token or local root user with every permission, including privileged actions.
- **Policy**: per-environment rules such as `promote-only` or approval-required.
- **Job**: a one-off or scheduled command run in an app's release image with its env.
- **Backup target**: an S3-compatible bucket, or a local path, that backups go to.

## Topic docs
- [PRODUCT.md](PRODUCT.md): personas, use cases, security model and target requirements.
- [GO.md](GO.md): Go coding standards and the linters that enforce them.
- [DATA-MODEL.md](DATA-MODEL.md): daemon state, sources of truth, lifecycles, locks and retention.
