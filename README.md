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

[Strait](https://strait.dev) runs durable background work: workflows, jobs, schedules, events, retries and approvals. **Your code stays on your infrastructure** (Vercel, Cloudflare, AWS Lambda, Netlify, Express, or a worker). Strait calls it, saves each step, and keeps the run alive. Your host ships the code. This CLI never builds, uploads or hosts code: it signs in, scaffolds and runs a project, operates runs, and tells Strait which code is live.

> **Version note.** CLI 0.2.0 and later work only with a Strait **v2** server. If your server is v1, use CLI 0.1.x.

## Installation

```bash
# Homebrew (macOS / Linux): trust the tap once, then install
brew trust strait-dev/tap
brew install strait-dev/tap/strait

# From source (requires Go 1.27+)
go install github.com/strait-dev/cli/cmd/strait@latest
```

Pre-built binaries for darwin/linux/windows are on [GitHub Releases](https://github.com/strait-dev/cli/releases). Check the install with `strait version --check-server`.

## The 5-minute path

```bash
strait login                                  # approve a code in the browser (CI: set STRAIT_API_KEY)
strait init --host vercel                     # a TypeScript project: one workflow, one test, the scripts
strait dev --detach                           # local stack in Docker plus your app, in the background
strait trigger hello --input '{"name":"Ada"}' --wait   # run a workflow locally, print the final run
strait dev stop                               # stop the app, then the stack
strait sync --url https://app.example.com/api/strait --env production   # in CI, after the host deploys
strait diff && strait apply --env production --yes                      # schedules, environments, subscriptions
```

`strait sync` asks Strait to call your live endpoint and register what it answers with: the code version, the workflows and jobs with their settings, and the schedules the code declares. It needs a Strait v2 server; an older one answers `sync_not_supported` (exit 8). Until the server publishes its v2 image, pass `strait dev --image <ref>` or set `STRAIT_DEV_IMAGE`.

## For coding agents

The CLI is built for agents first. Point your agent at it and say "do it".

```bash
strait guide                     # what Strait is, the loop, the error shape, the exit codes
strait commands --json           # every command, flag, type, default, exit code; no network
strait api list --filter runs    # the operations of the API
strait api describe trigger-job  # parameters and the JSON Schema of the body
strait api call trigger-job -p job_id=job_01H -f payload='{"a":1}' --idempotency-key k1
```

- JSON on stdout whenever stdout is not a terminal; styled text on stderr on a terminal.
- Every error is `{"error": {"code", "message", "field", "hint", "request_id"}}` with a `hint` that names the next command.
- `dev --detach` runs the stack and the app in the background; `dev exec -- <cmd>` runs a command with the stack's environment.
- `trigger --wait` and `runs watch --until-done` wait for a run and exit 9 if it failed or 10 on timeout.
- Keys and secrets are redacted from all output. No command prompts without a terminal; destructive commands need `--yes`.

## Configuration

Precedence, highest first: flags, environment (`STRAIT_SERVER`, `STRAIT_API_KEY`, `STRAIT_PROJECT`, `STRAIT_ORG`, `STRAIT_FORMAT`, `STRAIT_CONTEXT`), the active context, the config file (`.strait.yaml`, else `~/.config/strait/config.yaml`).

**API key.** `STRAIT_API_KEY` wins over anything stored. With it set, a `.strait.yaml` in the current folder cannot choose the server: its `server`, and its contexts' servers, are ignored with a warning. Set `STRAIT_SERVER` or `--server` instead. `strait login` stores the key in the OS keychain, and in a file of mode 0600 when there is no keychain. `strait login --with-token` reads a key from stdin.

```bash
strait context create staging --server https://api.example.com --project proj_01
strait context use staging
strait login --context staging
```

Global flags: `--format`, `--quiet`, `--project`, `--context`, `--server`, `--config`, `--timeout`, `--no-color`, `--no-headers`, `--debug`.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | ok |
| 1 | an unexpected error |
| 2 | the CLI crashed: report it |
| 3 | usage or configuration, or a CLI older than the server accepts |
| 4 | auth: no key, an invalid key, or a key without the permission |
| 5 | not found |
| 6 | conflict |
| 7 | validation: the request or the body is invalid |
| 8 | the server failed or cannot be reached |
| 9 | a run you waited for ended failed, dead_letter, timed_out, canceled or expired |
| 10 | the `--timeout` of a wait ended before the run did |

Full documentation is in [`docs/`](docs/index.mdx) and at [docs.strait.dev](https://docs.strait.dev).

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

Email **security@strait.dev**: see [`SECURITY.md`](SECURITY.md).

## License

[MIT](LICENSE)
