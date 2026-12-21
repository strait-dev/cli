<p align="center">
  <img src=".github/header.png" alt="Strait" width="100%" />
</p>

<p align="center">
  <strong>Command-line interface for the Strait orchestration platform</strong>
</p>

<p align="center">
  <a href="https://github.com/strait-dev/cli/actions/workflows/ci.yml"><img src="https://github.com/strait-dev/cli/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://github.com/strait-dev/cli/releases"><img src="https://img.shields.io/github/v/release/strait-dev/cli" alt="Release" /></a>
  <a href="https://github.com/strait-dev/cli/blob/main/LICENSE"><img src="https://img.shields.io/badge/license-MIT-green" alt="License" /></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/strait-dev/cli"><img src="https://api.scorecard.dev/projects/github.com/strait-dev/cli/badge" alt="OpenSSF Scorecard" /></a>
  <img src="https://img.shields.io/badge/go-1.27.5-00ADD8?logo=go" alt="Go" />
  <img src="https://img.shields.io/badge/platform-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey" alt="Platform" />
</p>

<p align="center">
  <a href="https://strait.dev">Website</a>
  ·
  <a href="https://docs.strait.dev">Documentation</a>
  ·
  <a href="https://github.com/strait-dev/strait">Platform repo</a>
  ·
  <a href="https://github.com/strait-dev/cli/releases">Releases</a>
</p>

---

## What is Strait?

[Strait](https://strait.dev) runs durable background work: workflows, jobs, schedules, events, retries and approvals. **Your code stays on your infrastructure** (Vercel, Cloudflare, AWS Lambda, Netlify, Express, or a worker). Strait calls it, saves each step, and keeps the run alive. This CLI never builds or hosts code: it signs in, scaffolds and runs a project, operates runs, and tells Strait which code is live.

The CLI works with a Strait **v2 server**. Use CLI 0.1.x with a v1 server.

## Installation

```bash
# Homebrew (macOS / Linux)
brew install strait-dev/tap/strait

# From source (requires Go 1.27+)
go install github.com/strait-dev/cli/cmd/strait@latest
```

Pre-built binaries for darwin/linux/windows on [GitHub Releases](https://github.com/strait-dev/cli/releases).

## For coding agents

The CLI is built for agents first. Point your agent at it and say "do it".

```bash
strait guide                 # what Strait is, the loop, the error shape, the exit codes
strait commands --json       # every command, flag, type, default, exit code; no network
strait api list --filter runs    # the operations of the API
strait api describe trigger-job  # parameters and the JSON Schema of the body
strait api call trigger-job -p job_id=job_01H -f payload='{"a":1}' --idempotency-key k1
```

- JSON on stdout whenever stdout is not a terminal; styled text on stderr on a terminal.
- Every error is `{"error": {"code", "message", "field", "hint", "request_id"}}` with a `hint` that names the next command.
- Fixed exit codes: 0 ok, 1 general, 2 panic, 3 usage, 4 auth, 5 not found, 6 conflict, 7 validation, 8 server.
- Keys and secrets are redacted from all output. No command prompts without a terminal.

## Configuration

Precedence, highest first: flags, environment (`STRAIT_SERVER`, `STRAIT_API_KEY`, `STRAIT_PROJECT`, `STRAIT_FORMAT`, `STRAIT_CONTEXT`), the active context, the config file (`~/.config/strait/config.yaml`).

```bash
strait context create staging --server https://api.example.com --project proj_01
strait context use staging
```

Global flags: `--format`, `--quiet`, `--project`, `--context`, `--server`, `--config`, `--timeout`, `--no-color`, `--debug`.

## Development

```bash
make build         # build binary to bin/strait
make test          # run tests with race detector
make lint          # golangci-lint
make check         # vet + lint + test
make hooks         # install lefthook pre-commit hooks
make mutation-dry  # run Gremlins coverage analysis without mutating code
make mutation      # run Gremlins mutation testing → bin/gremlins-report.json
make generate         # regenerate the typed client from internal/spec/openapi.json
make refresh-openapi  # copy the OpenAPI file from a strait checkout (STRAIT_REPO) and regenerate
make e2e           # live end-to-end suite (needs STRAIT_SERVER/STRAIT_API_KEY/STRAIT_PROJECT)
```

Mutation testing is pinned to `go-gremlins/gremlins` `v0.6.0` via `go run`, so no separate install step is needed. Scope local runs with `MUTATION_ARGS`, e.g. `make mutation MUTATION_ARGS="--diff origin/main"`.

### API contract

`internal/spec/openapi.json` is a copy of the server's OpenAPI 3.1 file. The typed client in `internal/api/gen` is generated from it by `oapi-codegen` (a Go tool of this module) after `internal/api/lower` lowers it to 3.0. After a server API change run `make refresh-openapi`, and commit the file and the regenerated client together. `strait api describe` and `strait api call` validate against the embedded file, or against the server's `/reference/openapi.json` with `--remote`.

See [`AGENTS.md`](AGENTS.md) for the contributor operating guide.

## Reporting security issues

Email **security@strait.dev** — see [`SECURITY.md`](SECURITY.md).

## License

[MIT](LICENSE)
