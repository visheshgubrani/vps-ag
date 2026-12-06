# Go standards

How kajo's Go code is written. Follow Effective Go, Go Code Review Comments, and the Google Go Style Guide. clean-dev's lean-code rules apply to every change, and this file does not repeat them:
- one owner per concern;
- no interface before two implementations;
- pure core with I/O at the edges;
- comments explain why;
- validate at trust boundaries;
- dependencies only through a plan.

This file adds only what those leave open, plus kajo-specific rules. Every rule that can be checked is checked by `.golangci.yml`; the table at the end says which linter (D022).

## 1. Toolchain

- The Go version is pinned in `go.mod` (`go 1.27` and `toolchain go1.27.4`).
- **Binaries** are built with `CGO_ENABLED=0` (`go build`, `make dist`; D001).
- **Tests** run with cgo on, because `-race` needs it. The Makefile never exports `CGO_ENABLED` globally.
- golangci-lint v2 (`v2.13.0+`, the first v2 line supporting Go 1.27) is installed once, at a version pinned in the Makefile, into the gitignored `.bin/` with `GOBIN=$(CURDIR)/.bin go install …@vX.Y.Z`. It stays out of `go.mod`, and checks don't recompile it.
- **`make fmt`** applies formatting: gofumpt + goimports through `golangci-lint fmt`.
- **`make check`** is the Fast check. It is read-only and works offline: `golangci-lint fmt --diff`, `go vet ./...`, `go fix -diff ./...`, `golangci-lint run`, `go test -race -short ./...`.
- **`make check-full`** adds:
  - `go mod tidy -diff`;
  - integration tests on Linux Docker;
  - `govulncheck ./...`;
  - `make dist` for every target.
- `//nolint` must name the linter and give a reason (`nolintlint`).

## 2. Layout and packages

- `cmd/kajo/main.go` stays under about 20 lines: it builds the root command and exits with its code. All other code lives in `internal/`; there is no `pkg/`, because nothing is a public library.
- **One package per concern**, named by a short lowercase noun: `docker`, `caddy`, `store`, `deploy`. Never `util`, `common`, `helpers`, `models`, `types` or `base`.
- **No stutter:** `deploy.Run`, not `deploy.DeployRun`. Files are named by concern (`locks.go`, `render.go`), never `utils.go`.
- **Import direction** is the one in the P01 Design (ARCHITECTURE once built), enforced by `depguard`. `internal/api` and `internal/secret` are leaf packages: anyone may import them, and they import nothing internal. Nothing imports `internal/cli` or `internal/daemon`.
- **No `init()` functions and no package-level mutable state.** Dependencies are passed in. A package-level `var` is only for compiled regexps and sentinel errors.

## 3. Design

- **Concrete first.** Write structs and functions. An interface is declared by its consumer, has 1–3 methods, and appears only once a second implementation exists; a test fake counts.
- **Explicit wiring:**
  - Constructors are `New(deps…) *T` and take only what they use.
  - There are two wiring points: `internal/daemon` for the server and `internal/cli` for the CLI.
  - No DI framework and no functional options. More than about 4 parameters → a small config struct.
- **Pure core, thin adapters.** Decisions are functions from data to data:
  - rendering Caddy config;
  - validating a manifest;
  - judging preflight findings;
  - planning a deploy's steps.

  Adapters (Docker, Caddy admin, SQLite, ssh, git, the clock) only do I/O. Pure functions are tested first.
- **Typed string enums** (`type OpState string` plus constants) for values that cross JSON or SQL, so they stay readable there. Switches over them are exhaustive (`exhaustive`).
- **Generics** only when they remove real duplication across two or more types today.
- **Optional pointer fields:** use `new(expr)` (e.g., `new(int64(512))`) instead of `ptr[T]` helper functions.
- **IDs:** use stdlib `uuid` (`uuid.NewV7()` for time-ordered IDs such as operations and releases; `uuid.NewV4()` otherwise). No third-party UUID packages.

## 4. Errors

- **Wrap with context:** `fmt.Errorf("load manifest %s: %w", path, err)`. Messages are lowercase, with no "failed to" and no trailing period. Each layer adds what it knows, once.
- **Handle each error once:** log it or return it, never both.
- **User-facing failures are `*api.Error`:** code, message, hint and next commands. Any package that hits a known condition (`deploy_locked`, `manifest_invalid`) returns one directly.
- **Unexpected errors** stay plain wrapped errors. At the edge (a daemon handler or the CLI) they become `internal`: the full error is logged, and the client sees no internals.
- **Compare errors** with `errors.Is` and `errors.AsType[T]`, never by string (`errorlint`, `go fix`). Add a sentinel or a custom type only when a caller branches on it.
- **Closing:**
  - Closing a reader in a `defer` (`resp.Body`, `rows`, a file opened for reading) may ignore the error. `.golangci.yml` excludes these, so they need no `//nolint`.
  - Closing anything written to (files, uploads, tar writers) must check the error, because that is where write failures surface.
- **No panics** across package boundaries. `panic` is only for programmer errors at startup, such as `regexp.MustCompile`.

## 5. Context, concurrency and time

- **Context:** `ctx context.Context` is the first parameter of anything that does I/O or may block. It is never stored in a struct. `context.Background()` appears only in `main` and daemon startup; tests use `t.Context()`.
- **Every goroutine has an owner** that waits for it (`errgroup` or `sync.WaitGroup`) and can stop it (ctx). Prefer `wg.Go(fn)` over manual `wg.Add(1)` and `defer wg.Done()`. No fire-and-forget goroutines.
- **Every external call has a deadline:** Docker calls take ctx, HTTP clients have timeouts, and ssh and git run under `exec.CommandContext`.
- **Mutexes** sit directly above the fields they guard, with a comment. The lock order is environment lock → routing lock (D017). Never hold a mutex across network I/O; operation locks are the designed exception.
- **Time:** logic that depends on time takes a `now func() time.Time`. Store and return UTC. Durations are `time.Duration`, never bare integers. Concurrent time-dependent logic (timeouts, rate-limiter windows, retries) is tested with `testing/synctest` rather than real sleeps.

## 6. Logging, output and secrets

- **Logging:**
  - The daemon logs with `log/slog`, as JSON to stdout, which lands in journald.
  - The logger is passed in explicitly, never `slog.Default()` inside a package.
  - Messages are lowercase, and keys are snake_case attributes (`sloglint`).
- **`secret.Value`** (leaf package `internal/secret`) wraps tokens, passwords and secret values:
  - Its `String`, `GoString`, `LogValue` and `MarshalText` all emit `[redacted]`. `MarshalText` covers both the JSON and YAML encoders.
  - The raw value comes out only through `.Reveal()`, in the few places that must store or send it: the contexts file, the auth header, the encrypted store.
  - It is the type-level safety net. The output redactor is a separate layer that replaces known secret values inside log and output text with `[secret:NAME]`.
- **CLI output**, human or `--json`, goes only through the output owner in `internal/cli`. `fmt.Print*` and `os.Stdout` are banned elsewhere (`forbidigo`).

## 7. HTTP and API

- **Routing:** stdlib `net/http` patterns (`"POST /v1/apps/{app}/envs/{env}/deploys"`), no router framework.
- **Handlers are thin:** decode → call one function → encode. They use the single set of `decode`, `writeJSON` and `writeError` helpers in `internal/daemon`.
- **Request bodies:** every body goes through `http.MaxBytesReader`, and JSON uses `encoding/json/v2` (`json.UnmarshalRead` with `json.RejectUnknownMembers(true)`, `json.MarshalWrite`); avoid `encoding/json` v1 except where a third-party SDK type requires it. Input is validated there and trusted inward.
- **Server timeouts:**
  - Set `ReadHeaderTimeout` and `IdleTimeout` on `http.Server`.
  - **Never set `WriteTimeout` or `ReadTimeout` on the server:** they would cut SSE streams (operation events, followed logs) and large uploads.
  - Per-route limits use a request `context.WithTimeout` or `http.ResponseController` deadlines.
- **API types:** snake_case JSON tags; `omitzero` (or `omitempty` on slices/maps only where empty and nil differ) instead of plain `omitempty`, since `omitempty` does not omit zero `time.Time` values; times as `time.Time` (RFC 3339, UTC). Changes are additive only (D016).
- **Outgoing requests** carry ctx (`noctx`) and always close the response body (`bodyclose`).

## 8. Persistence

- All SQL lives in `internal/store`: `database/sql` with hand-written queries, no ORM or query builder.
- **Connection setup** for modernc.org/sqlite:
  - Pragmas go in the DSN (`_pragma=journal_mode(WAL)`, `_pragma=busy_timeout(5000)`, `_pragma=foreign_keys(1)`), so every pooled connection gets them. Never a one-off `db.Exec("PRAGMA …")`.
  - Writes go through a pool with `SetMaxOpenConns(1)`; reads may use a second pool.
- **Migrations** are numbered `.sql` files embedded with `embed`, forward-only, and applied at daemon start in a transaction. An applied migration is never edited; add a new one. Migrations are additive (D029), and the model they build is in `docs/DATA-MODEL.md`.
- **Queries name their columns**, never `SELECT *`, so the previous daemon keeps working on a migrated schema (D029).
- **Transactions** go through one `store.Tx(ctx, func(tx) error)` helper. Callers never write `BEGIN` or `COMMIT`.

## 9. Exec, files, config and security

The daemon runs as root, so these are strict.

- **`os/exec`** is allowed only in:
  - `internal/install` (ssh, apt, systemctl);
  - the source-upload code in `internal/cli` (`git ls-files`);
  - `internal/docker`, if the build spike picks the `buildx` subprocess.

  `depguard` enforces the list. Always use `exec.CommandContext` with an argument list, never `sh -c` with interpolated strings (`gosec` G204), and capture stderr for the error message. Remote ssh commands are built only by the one quoting helper in `internal/install`.
- **Files and paths:**
  - Paths that come from outside (tar entries, manifest paths) are opened through `os.Root`, so they cannot escape their root.
  - Permissions are explicit (`0o600`, `0o700`).
  - Writes that must be atomic go to a temp file in the same directory and are then renamed. This includes replacing the running binary.
- **Crypto:**
  - `crypto/rand` only.
  - `subtle.ConstantTimeCompare` for token hashes.
  - TLS verification is turned off only inside the single pinned-key verifier, which checks the SPKI pin itself.
- **Config:**
  - Environment variables are read only in `internal/cli/config.go` (`KAJO_CONNECT`) and `internal/daemon/config.go` (daemon settings). `forbidigo` bans `os.Getenv` and `os.LookupEnv` everywhere else.
  - Flags are parsed in `internal/cli`.

## 10. Tests

- **Tools:** stdlib `testing` plus `github.com/google/go-cmp/cmp` for diffs. No testify, no mocking libraries, no mock generators.
- **Fakes** are hand-written, one per boundary, against the consumer's interface.
- **Table-driven** tests when cases share a shape, with:
  - `t.Run` and readable case names;
  - `t.Parallel()` where safe;
  - `t.Helper()`;
  - `t.TempDir()` and `t.Context()`;
  - `t.Output()` (for wiring test `slog` handlers without noisy stdout) and `testing/synctest` (for deterministic concurrent/timer tests without sleeps).
- **Golden files** live in `testdata/`, for rendered Caddy config and CLI `--json` output. Refresh them with `go test ./... -update`.
- **Integration tests** carry the `integration` build tag, need Linux Docker, and run only in `make test-integration`. Unit tests never touch Docker, the network or the real clock.
- **Black-box first:** `package foo_test` tests exported behavior; in-package tests cover only unexported pure logic.
- **Coverage:** every run uses `-race`, and each requirement's failure case has a test.

## 11. Naming and comments

- **Names:**
  - Go initialisms: `ID`, `URL`, `HTTP`, `TLS`, `SPKI`.
  - Short, consistent receivers.
  - No `Get` prefix.
  - Sentinel errors are named `ErrX`.
  - Booleans read as facts (`healthy`, `locked`).
- **Comments:**
  - Every package has a one-line doc comment saying what it owns.
  - Exported identifiers have doc comments.
  - Other comments explain why, never what.
  - Never plan, task or decision IDs in code.

## 12. What enforces what

| Rule | Enforced by |
| --- | --- |
| Formatting and imports | `golangci-lint fmt --diff` (gofumpt, goimports) |
| Import direction, `os/exec` allowlist, banned packages (`io/ioutil`, `log`, `github.com/pkg/errors`, `github.com/google/uuid`, `encoding/json` v1 outside third-party adapters, testify) | `depguard` |
| Modern Go 1.27 idioms (`errors.AsType`, `wg.Go`, `new(expr)`, `omitzero`, `t.Context`) | `go fix -diff ./...` |
| Env only in the two config files; output only in `internal/cli` | `forbidigo` |
| Error wrapping and comparison; unchecked errors (read-side `Close` excluded) | `errorlint`, `errcheck` |
| Context on outgoing requests; closed bodies | `noctx`, `bodyclose` |
| Exhaustive enum switches | `exhaustive` |
| slog style | `sloglint` |
| Exec, file permissions, crypto, TLS | `gosec`, with documented exclusions only |
| Justified `//nolint` | `nolintlint` |
| Correctness and dead code | `govet`, `staticcheck`, `unused`, `ineffassign` |
| Data races | `go test -race` |
| Tidy modules, known vulnerabilities | `go mod tidy -diff`, `govulncheck` (Full check) |
| Everything else | Review against this file |
