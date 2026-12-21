# AGENTS.md

This file is the operating guide for contributors and AI agents working on this repository.

**Read this document before making any change.**
If instructions conflict, use this priority order:
1. Direct user request
2. Repository conventions in this file
3. Existing code patterns
4. Personal preference

---

## 1) What this project is

- **Project**: Strait CLI
- **Language**: Go 1.27.5
- **Module**: `github.com/strait-dev/cli`
- **Purpose**: Standalone command-line interface for the Strait v2 orchestration platform. Strait is **orchestration-only**: customer code runs on customer infrastructure (Vercel, Cloudflare Workers, AWS Lambda, Netlify, Express, a worker) and Strait calls it, saves each step, and keeps the run alive.
  - The main user is a coding agent: the CLI describes itself (`strait commands --json`, `strait api list|describe`, `strait guide`), is typed (client generated from the server's OpenAPI file), answers JSON when stdout is not a terminal, and never blocks.
  - Everything is under `/v2` on the server. Task commands (`runs`, `trigger`, `sync`, ...) are thin; `strait api call <operation-id>` reaches every other operation.
  - Fixed exit codes (0 ok, 1 general, 2 panic, 3 usage, 4 auth, 5 not found, 6 conflict, 7 validation, 8 server) and one error shape: `{"error": {"code", "message", "field", "hint", "request_id"}}`.

This repo was extracted from `strait-dev/strait` (monorepo `apps/strait/`) to ship CLI updates independently of the server.

Core technical model:
- `internal/spec/openapi.json` is a copy of the server's OpenAPI 3.1 file. `make refresh-openapi` copies it from a strait checkout and regenerates the client.
- `internal/api/gen` is generated from it (`make generate`); `internal/api` wraps it. Do not edit `api.gen.go`.
- No shared Go module dependency between CLI and server. The OpenAPI file is the contract.

---

## 2) Repository map (how to navigate)

```
cmd/strait/              Cobra commands and the entrypoint (thin: flags, one module call, print)
internal/
  api/                   Client: generated typed operations (gen/), retries, *api.Error, ExitCode, Pages, raw Call
  api/lower/             Lowers OpenAPI 3.1 to 3.0 for the generator
  spec/                  Embedded OpenAPI file: Operations, Describe, Validate (JSON Schema)
  cmdinfo/               Machine description of the command tree for `strait commands --json`
  output/                Renderers (table, json, yaml, ...), redaction of keys, the JSON error shape
  styles/                Terminal styling (lipgloss v2)
  config/                Config file and context resolution
  credentials/           API keys of contexts: STRAIT_API_KEY, OS keychain, 0600 file
  login/                 Device-code login against /v2/device-codes
tools/genapi/            Regenerates internal/api/gen
```

Support files:
- `.github/workflows/ci.yml` — CI (test + lint + goreleaser check)
- `.golangci.yml` — linter config
- `.goreleaser.yaml` — cross-platform binary releases
- `Makefile` — build/test/lint targets

---

## 3) Engineering rules (non-negotiable)

1. **No server dependencies**
   - This is a pure REST API client. Never import server-internal packages (store, queue, worker, api, etc.).
   - Types come from `internal/api/gen`, generated from the OpenAPI file, never from the server's `domain` package.

2. **Error handling**
   - Wrap with `%w` and include contextual message.

3. **Collection helpers**
   - Prefer `samber/lo` where it improves readability.

4. **Testing style**
   - Table-driven tests with `t.Parallel()`.
   - Use `httptest.NewServer` for API client tests.
   - Every new functionality needs tests. Every bug fix needs a regression test.

5. **No emojis**
   - In code, comments, logs, docs, commits, PR text.

6. **Output discipline**
   - TTY: rich styled output to stderr via `styles` package.
   - Non-TTY/piped: machine-readable JSON to stdout via `printData(state, ...)` or `state.out()`. Never use `os.Stdout`, `fmt.Print`/`Println`/`Printf`, or the `print`/`println` builtins for primary output — `TestRunEHandlersDoNotBypassPrintData` will fail the build.
   - If a bypass is genuinely necessary (e.g. subprocess stdout passthrough, top-level fatal handler that runs without `appState`), suppress the audit on that line with `// printdata-ok: <reason>`. The reason must explain why routing through `state.out()` is impossible, not why it would be inconvenient.
   - All commands must support `--format json` and `--quiet` modes.

---

## 4) Validation commands (before proposing merge)

```bash
go build ./...
go test ./...
go test -race ./...
golangci-lint run --timeout=5m ./...
```

Or via Makefile:
```bash
make check    # vet + lint + test
make build    # build binary to bin/strait
make install  # install to $GOPATH/bin
```

---

## 5) Commit and PR conventions

### 5.1 Conventional Commits (mandatory)

Every commit must follow Conventional Commits. No exceptions.

```text
type(scope): short summary
```

Examples:
- `feat(client): add bulk cancel API method`
- `fix(auth): handle expired keychain tokens`
- `docs(cli): clarify runs watch output modes`
- `test(client): add regression for pagination edge case`

Allowed types:
- `feat`, `fix`, `docs`, `test`, `refactor`, `perf`, `build`, `ci`, `chore`, `revert`

Rules:
1. lowercase type/scope
2. imperative summary
3. include scope when useful
4. use `!` for breaking changes and explain in body
5. avoid vague messages (`update`, `misc`, `fix stuff`)
6. **never** add "Co-Authored-By" lines to commit messages
7. **never** add AI attribution of any kind to commit messages or PR descriptions

### 5.2 PR expectations

PR descriptions must be clear, complete, and easy to review.

Every PR description should include:
- **Summary**: what this PR does
- **Why**: context/problem and motivation
- **What changed**: key implementation points
- **Validation**: exact commands run + outcomes
- **Testing impact**: what tests were added/updated

---

## 6) Workflow for implementing changes

1. Understand request and constraints.
2. Read relevant code paths.
3. If ambiguous, ask user and wait.
4. Share a concise implementation plan for non-trivial work.
5. Implement minimal targeted change.
6. Add/update tests (mandatory for new functionality and bug fixes).
7. Run validations and report results.

Keep scope narrow: one logical change per PR.

---

## 7) DOs and DON'Ts

### DO
- Do confirm assumptions when requirements are ambiguous.
- Do follow existing package boundaries and naming patterns.
- Do keep changes small, focused, and reversible.
- Do add tests for every new functionality.
- Do include regression tests for bug fixes.
- Do maintain backward compatibility unless user requests breakage.
- Do update README for user-facing changes.

### DON'T
- Don't guess API contracts or type shapes — check the server repo.
- Don't make unrelated refactors in the same PR.
- Don't ship new behavior without tests.
- Don't bypass failing tests/lint without explicit user approval.
- Don't import server-internal packages.
- Don't mark work as complete without validation evidence.

---

## 8) Testing quality bar (mandatory)

- Every behavior change should be protected by tests.
- New functionality should include meaningful assertions (not only "no error").
- For critical paths (client, auth, config), prefer multiple tests covering:
  - success path
  - validation/error path
  - edge cases
- When fixing defects, add a regression test that would fail before the fix.

---

## 9) Definition of done

A change is done only when all apply:

1. Code compiles (`go build ./...`)
2. All tests pass (`go test ./...`)
3. Race detector passes (`go test -race ./...`)
4. Lint passes (`golangci-lint run ./...`)
5. README/docs updated for user-facing behavior changes
6. Summary provided: what changed, why, and how validated

---

When in doubt, prefer established project patterns over novelty, ask clarifying questions early, and keep changes explicit and verifiable.
