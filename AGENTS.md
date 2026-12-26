# AGENTS.md

How to change the `strait` CLI. If this file and a direct request from the user disagree, the request wins.

## What this is

- The `strait` binary: Go 1.27.5, module `github.com/strait-dev/cli`, a client of the Strait REST API
  (API routes are under `/v2`).
- Strait is an open source, self-hosted durable execution engine that saves each step. It never runs customer
  code: it calls the app over HTTP, or sends runs to a worker that connects to it. The CLI never deploys code.
- Its main user is a coding agent. What the CLI promises that agent lives in `cmd/strait/guide.md`, embedded as
  `strait guide`: read it before you change a command's behavior or output, and keep it true.
- The server's OpenAPI file, copied to `internal/spec/openapi.json`, is the only contract with the server. No
  Go module is shared with it.

## Layout

```
cmd/strait/     commands: read flags, call one module, print (guide.md is `strait guide`)
internal/       the modules; internal/AGENTS.md maps them and holds their rules
e2e/            end-to-end tests: build tag e2e, need Docker, git and network
tools/genapi/   regenerates internal/api/gen
docs/           the Mintlify site, plus docs/llms.txt and docs/llms-full.txt for agents
```

## Rules the build enforces

1. **Output** goes through `printData(state, ...)` or `state.out()`, so `--format` and `--quiet` work.
   `TestRunEHandlersDoNotBypassPrintData` fails on `os.Stdout` and `fmt.Print*`. A bypass that is truly
   needed (a subprocess passthrough, the top-level fatal handler) carries `// printdata-ok: <reason>`, and the
   reason says why `state.out()` is impossible.
2. **The outside world is injected.** Commands read the environment through `environment.Getenv` and reach the
   server through `internal/api`. The `forbidigo` linter refuses `os.Getenv`, `http.DefaultClient` and
   `fmt.Print*`. Each package reads the real environment in one place, marked `//nolint:forbidigo` with the
   reason.
3. **`internal/api/gen` is generated.** To change it, change `internal/spec/openapi.json` (`make
   refresh-openapi` copies it from a strait checkout), then run `make generate`.
4. **Errors** wrap with `%w` and say what failed. A bad flag or argument returns `api.Usagef(hint, ...)`
   (exit 3). The exit codes are fixed in `internal/api/exitcode.go`.
5. **Lint.** Every `//nolint` names one linter and gives the reason. The limits in `.golangci.yml` stay as
   they are: split the code instead.
6. **Tests** are table-driven with `t.Parallel()`, and API tests use `httptest.NewServer`. New behavior comes
   with a test that proves it; a bug fix comes with a test that fails before the fix.
7. **No emojis** in code, comments, logs, docs, commits or pull requests.

## When a command changes

Update these in the same pull request:

- the command's `Long` and `Example`;
- `cmd/strait/guide.md`, when an agent would see the change (then `make llms`);
- its page in `docs/cli-reference/`, then `make llms` to rebuild `docs/llms-full.txt`;
- the exit code tables in `guide.md`, `README.md` and `docs/cli-reference/exit-codes.mdx`, which copy
  `internal/api/exitcode.go` (also `docs/guides/errors.mdx`);
- `TestLaunchCommandList`, when a command is added or removed;
- `## Unreleased` in `CHANGELOG.md`.

## Checks

```bash
make check     # go vet, golangci-lint with --build-tags e2e, go test -race
make e2e       # e2e/ against Docker and a Strait server built from source (minutes)
make release-smoke VERSION=x.y.z   # after a release: checksums, each binary this machine runs, and Homebrew
```

The one CI job that runs is `.github/workflows/windows-credentials.yml`: on real Windows it checks that the
saved login file is readable only by its owner. It runs for pull requests that touch `internal/credentials/`,
and `release.yml` runs it before GoReleaser. A `[skip ci]` commit skips the pull request run, so start it by
hand with `gh workflow run windows-credentials.yml --ref <branch>` and merge only when it passes.

A change is done when `make check` passes, `make e2e` passes if the change touches `dev`, `login` or
`internal/localstack`, and the summary names the commands run and their results.

## Commits and pull requests

- Conventional Commits: `type(scope): summary`, lowercase, imperative. Types: `feat`, `fix`, `docs`, `test`,
  `refactor`, `perf`, `build`, `ci`, `chore`, `revert`. A breaking change adds `!` and explains it in the body.
- Commit hooks run on every commit. When one fails, fix what it reports and commit again; `--no-verify` is
  never used.
- Commits and pull requests carry no AI attribution: no `Co-Authored-By` trailer, no "Generated with" line.
- A pull request description says what changed and why, the commands run with their results, and the tests
  added or changed. One logical change per pull request.
