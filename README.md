<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/readme-banner-dark.png">
    <img src=".github/readme-banner-light.png" alt="Strait: durable workflows for AI agents and humans" width="100%">
  </picture>
</h1>

<p align="center">
  <a href="https://docs.strait.dev/cli/overview">Docs</a> ·
  <a href="docs/getting-started/quickstart.mdx">Quickstart</a> ·
  <a href="https://github.com/strait-dev/cli/releases">Releases</a> ·
  <a href="https://github.com/strait-dev/strait">Strait</a>
</p>

<p align="center">
  <a href="https://github.com/strait-dev/cli/releases"><img src="https://img.shields.io/github/v/release/strait-dev/cli?label=release&color=FE5722" alt="Latest release" /></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/strait-dev/cli"><img src="https://api.scorecard.dev/projects/github.com/strait-dev/cli/badge" alt="OpenSSF Scorecard" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="License: MIT" /></a>
</p>

`strait` is the command line of [Strait](https://github.com/strait-dev/strait), an open source durable execution
engine. Strait saves each step of your workflows, jobs and pipelines as it runs, so a run continues where it stopped
after a crash, a restart or a deploy. You host Strait yourself, and it never runs your code: it calls your app over
HTTP, or sends runs to a worker that connects to it.

The CLI creates a project, runs Strait and your app on your machine, starts and inspects runs, and tells Strait which
code is live. It never builds or deploys your code. Coding agents are its main users: every command answers JSON when
stdout is not a terminal, and `strait guide` explains the rest.

## Install

```bash
brew trust strait-dev/tap
brew install strait-dev/tap/strait     # macOS
go install github.com/strait-dev/cli/cmd/strait@latest
```

If `strait version` says 0.1.0, you have the old Homebrew formula: run `brew uninstall strait`, then install
again. Binaries for macOS, Linux and Windows are on [Releases](https://github.com/strait-dev/cli/releases). CLI 0.2.0 and
later need Strait 2.0 or later; Strait 1.x needs CLI 0.1.x.

## Quickstart

You need Docker and Node.js 22 or later. You do not need an account or a key.

```bash
strait init ./hello-app --host express   # a TypeScript project: one workflow, one test, AGENTS.md
cd hello-app && npm install
strait dev                               # Strait, PostgreSQL and Redis in Docker, then your app
```

In a second terminal, run the workflow. It ends with `"status": "completed"` and the greeting.

```bash
strait trigger hello --input '{"name":"Ada"}' --wait
```

`strait init` also has templates for `vercel`, `cloudflare`, `lambda` and `netlify`. An agent runs
`strait dev --detach` instead, and `strait dev stop` at the end.

## Commands

| You want to | Run |
|---|---|
| Start a project, run it locally, test it | `strait init`, `strait dev`, `strait test` |
| Start a run and wait for it | `strait trigger <workflow-or-job> --wait` |
| Read, watch, cancel and replay runs | `strait runs`, `strait dead-letters` |
| Decide a pipeline step that waits for a person | `strait approvals` |
| Send an event | `strait events send` |
| Tell Strait which code is live, in CI after your host deploys | `strait sync --url <serve URL> --env <env>` |
| Apply jobs, schedules, environments and more from a bundle | `strait diff`, `strait apply` |
| Make the secret your workers check workflow calls with | `strait workers signing-secret` |
| Call any API operation | `strait api list`, `strait api describe`, `strait api call` |
| Sign in to a server | `strait login`, `strait context` |

`strait <command> --help` shows the flags and examples of each one.

## For coding agents

```bash
strait guide            # how to drive the CLI: the loop, the error shape, the exit codes
strait commands --json  # every command, flag, default and exit code, with no network
```

- stdout is JSON when it is not a terminal. Errors are `{"error": {"code", "message", "field", "hint", "request_id"}}`,
  and the `hint` names the next command.
- Exit codes: 3 usage, 4 auth, 5 not found, 6 conflict, 7 validation, 8 server, 9 the run failed, 10 the wait timed
  out. The full table is in [exit codes](docs/cli-reference/exit-codes.mdx).
- Nothing prompts without a terminal, and a destructive command needs `--yes`. Keys and secrets are redacted from
  all output.

## Configuration

Order, highest first: flags, then the environment (`STRAIT_SERVER`, `STRAIT_API_KEY`, `STRAIT_PROJECT`,
`STRAIT_FORMAT`, `STRAIT_CONTEXT`), then the active context, then the config file (`.strait.yaml` in the current
folder, else `~/.config/strait/config.yaml`). With no key at all, commands use the stack that `strait dev` runs.

`strait login` stores a key in the OS keychain, or in a file only you can read. With `STRAIT_API_KEY` set, a
`.strait.yaml` in the current folder cannot choose the server. More in
[configuration](docs/guides/configuration.mdx).

## Documentation

| You want to | Read |
|---|---|
| Use the CLI | [docs.strait.dev/cli](https://docs.strait.dev/cli/overview), written in [`docs/`](docs/index.mdx) |
| Look up a command | [CLI reference](docs/cli-reference/index.mdx) |
| Run Strait from CI | [CI and CD](docs/guides/ci-cd.mdx) |
| Fix a problem | [Troubleshooting](docs/guides/troubleshooting.mdx) |
| Write workflows and jobs | [`@strait/ts`](https://github.com/strait-dev/strait-ts), the TypeScript SDK |
| Learn Strait itself | [docs.strait.dev](https://docs.strait.dev) |

## Development

```bash
make check   # go vet, golangci-lint and go test -race
make e2e     # end-to-end tests against Docker and a Strait server built from source
```

[AGENTS.md](AGENTS.md) holds the rules for people and coding agents who change the code. The client is generated
from the server's OpenAPI file in `internal/spec/`.

## Support and security

Ask questions in [Strait's Discussions](https://github.com/strait-dev/strait/discussions) and report bugs in
[Issues](https://github.com/strait-dev/cli/issues). Report a vulnerability in private to
[security@strait.dev](mailto:security@strait.dev), as [SECURITY.md](SECURITY.md) explains.

## License

[MIT](LICENSE)
