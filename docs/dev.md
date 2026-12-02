# Development guide

## Layout

| Path | Responsibility |
|---|---|
| `pkg/api` | Wire contract: request/response types, error codes, route paths, HTTP client |
| `internal/space` | Space classification and write policies (same rules for every caller) |
| `internal/vault` | Path validation (`CleanPath`, `CheckInside`) and file helpers |
| `internal/auth` | Bearer token verification, caller in context |
| `internal/config` | Env + YAML configuration |
| `internal/ofm` | Obsidian Flavored Markdown parser (frontmatter, wikilinks, headings, blocks, tags) |
| `internal/index` | In-memory snapshot: files, notes, link resolution, queries (search, grep, ls, tags, lint) |
| `internal/gitx` | git CLI wrapper |
| `internal/store` | The only writer: batch apply, hashes, atomic writes, commits, external-change commits |
| `internal/service` | Business layer behind REST and MCP: validation, space rules, untrusted labels |
| `internal/server` | HTTP routing and middleware (auth, Host/Origin, rate limit, logging, metrics, health) |
| `internal/mcpsrv` | MCP tools over streamable HTTP |
| `internal/app` | Wiring and background loops |
| `cmd/obs-srv`, `cmd/obs-cli` | Binaries |
| `skills/obs-cli` | Agent skill describing obs-cli usage |
| `testdata/vault` | Hand-written sample vault used by all automated tests |
| `deploy/` | Dockerfile, docker compose, kustomize |
| `tools/compare` | Scripts comparing obs-srv with Obsidian |

The design document is `docs/2026-11-30-obs-srv-erd.md` (Chinese).

## Rules

- **Public repository.** Never commit real vault content, internal service names, personal paths, hostnames or tokens. Tests use `testdata/vault` or temporary directories only. Local-only material goes under `/local/` (git-ignored).
- **Contracts.** `pkg/api` types and the exported signatures in `internal/*` are the contract between packages. Do not change them without updating every caller in the same PR and saying so in the PR description.
- **Errors.** The service layer returns `*api.Error` only. Lower layers may return `*api.Error` for caller-facing conditions (not found, conflict, forbidden) and plain errors for internal failures.
- **Context.** Every I/O function takes a `context.Context` and honours cancellation. git commands run with `exec.CommandContext`.
- **Concurrency.** Index snapshots are immutable after `Build`; never mutate a snapshot's maps or notes. Writes go through `store.Store` only.
- **Paths.** Vault paths are slash-separated, relative, validated by `vault.CleanPath`. Lookups are case-insensitive (macOS volumes are case-insensitive by default).
- **Logging.** `log/slog`, JSON in production. Never log note content or tokens.
- **Dependencies.** Prefer the standard library. Add a module only when it saves real work; run `go mod tidy`.

## Tests

- Table-driven unit tests next to the code.
- `go test -race ./...` must pass; `go vet ./...` and `staticcheck ./...` must be clean; code is `gofmt`ed.
- Tests that need git create a repository in `t.TempDir()`.
- Test names describe behaviour, not tickets or tasks.

## Git and PRs

- Branch from `main`, one PR per coherent change, squash-merge.
- Commit messages and PR descriptions in English, describing what changed and why.
- Before opening a PR: rebase on `origin/main`, run `go mod tidy`, the full test suite, vet and staticcheck.

## Releasing

Push a `vX.Y.Z` tag on `main`. The `release` workflow runs the tests, builds the linux and darwin (amd64, arm64) archives with `make dist`, smoke-tests one archive on each OS, and creates the GitHub release with the archives and `SHA256SUMS`. A tag with a `-` (for example `v0.2.0-rc.1`) is published as a prerelease.

To rehearse, run the workflow by hand: Actions, release, Run workflow, with a version such as `v0.0.0-dryrun`. It builds and tests but never creates a release; the archives stay in the run's artifacts. Locally, `make dist VERSION=vX.Y.Z` writes `dist/` (git-ignored).

The same workflow pushes a multi-arch image (`linux/amd64`, `linux/arm64`) to `ghcr.io/foolzzz/obs-srv` with the tag `<version>`, plus `latest` unless the tag contains `-`. A manual run builds both platforms and smoke-tests the amd64 image without pushing. The GitHub release is created only after the image is pushed.

The first push creates the package, linked to this repository through the `org.opencontainers.image.source` label. For v0.1.0 the package was public without any manual step: an anonymous `docker pull` worked right after the release. If a pull ever asks for credentials, open the package settings (Package settings, Danger Zone, Change visibility) and set it to public. Verify with `docker logout ghcr.io && docker pull ghcr.io/foolzzz/obs-srv:<version>`.
