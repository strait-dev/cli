# Changelog

All notable changes to the Strait CLI are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project adheres
to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## Unreleased

## [0.4.0] - 2026-12-28

### Added

- `strait workers signing-secret show|rotate|delete`: a new security feature. Make, rotate and delete the secret that signs the workflow calls to your workers, which they read from `STRAIT_WORKER_SIGNING_SECRET`. `rotate` prints the secret once (`-q` prints it alone) and keeps the old one signing for `--grace` (24h by default). The commands need Strait 2.1.0 or later. The API file is the one of strait 2.1.0 (340 operations).

## [0.3.4] - 2026-12-27

### Changed

- The README, the docs and `strait guide` describe Strait as it is now, with the new brand: an open source durable execution engine that runs workflows, jobs and pipelines, calls your app or a worker, and runs each step at least once.
- The API file is the one of strait 2.0.1 (c8d94f665, 337 operations, no change for the CLI): `strait api describe` says that approval routes and a pipeline's `version_policy` have no effect today, how a step without a backoff retries, and that resuming a job group starts only the jobs its pause stopped.
- The help of `runs get`, `trigger` and `apply` says what they print and hold: `runs get` and `trigger --wait` show one row on a terminal and the whole run off it; `--input` and `--input-file` cannot be used together; a bundle holds jobs, workflows, pipelines, schedules, environments, job groups and webhook subscriptions.

### Fixed

- `strait context create --format`, `--server` and `--project` set the context only. They also counted as the global flags, so `strait context create prod --format yaml | cat` printed a table instead of JSON.
- `brew install strait-dev/tap/strait` installs this CLI again: the tap no longer has the old 0.1.0 formula. If `strait version` says 0.1.0, run `brew uninstall strait`, then install again.

## [0.3.3] - 2026-12-26

### Changed

- The help texts and docs say "Strait", not "Strait v2", and no longer ask for `--image`: `strait dev` pulls the published `ghcr.io/strait-dev/strait:v2`. The version note reads: CLI 0.2.0 and later need Strait 2.0 or later; Strait 1.x needs CLI 0.1.x.

## [0.3.2] - 2026-12-26

### Fixed

- With `STRAIT_API_KEY` set, a `.strait.yaml` in the current folder no longer chooses the server: its `server` and its contexts' servers are ignored with a warning on stderr. Set `STRAIT_SERVER` or `--server` to use another server.
- The environment wins over the active context and the config file, as the README says: `STRAIT_SERVER`, `STRAIT_API_KEY`, `STRAIT_PROJECT`, `STRAIT_ORG` and `STRAIT_FORMAT` were ignored when the context or the config file set the same setting. Upgrade if a command of yours in CI or a script sets them.
- A context that `--context` or `STRAIT_CONTEXT` names and the config does not have exits 3 (usage), except for `login`, `logout` and the `context` commands. It was ignored.

- `strait dev` runs a worker app, one that imports `@strait/ts/worker` and no serve entry, without waiting two minutes for a URL it never opens: it syncs nothing and waits for the worker to connect instead, so `strait trigger` finds the jobs right after; `--detach` shows `worker.connected` and the `register` call that lets the worker's jobs run. `strait dev sync` says a worker has no URL to sync. The guide and the `dev` page show the worker setup.
- `strait dev` names the image it could not pull, and its hint names `--image` and `STRAIT_DEV_IMAGE`; a tag missing from the registry is now `image_not_found` with every Docker store.
- The README no longer calls the sync route a proposal.
- An unknown `--format`, a `go-template` or `jsonpath` format without its expression, and a template or JSONPath that does not parse exit 3 (usage) with a hint that names the formats. They exited 1. A bad format from the flag or `STRAIT_FORMAT` is refused before any call.
- `--quiet` prints the ids of a trigger, a single run and a `strait api call` page; it printed JSON or nothing for them. A thing with no `id` prints its `run_id`.
- `--format jsonl` and `--format csv` print the items of a list, not the page around them.
- `--format table` and `STRAIT_FORMAT=table` print a table when stdout is not a terminal; they printed JSON.
- YAML uses the JSON keys of every answer and keeps large integers exact.
- A bad root flag hints `strait --help`, not `strait strait --help`.
- The `whoami` help lists the `api_key` kind, the `approvals decide` examples use an `apr_` id, and the README and quickstart trigger `hello` with the input it needs.

### Added

- `strait --version` prints the version.

## [0.3.1] - 2026-12-25

### Added

- `strait sync` shows what a sync changed: the `changed_fields` of each updated job or workflow, and `schedules`, each schedule the code declares (named `code:...`) as created, updated, unchanged or deleted. A sync that changes only schedules counts as `changed`. Needs a server with strait v2 #341.
- `strait sync` explains two new refusals: `forbidden` (exit 4) names the schedule permissions a key needs (`schedules:write`, and `jobs:trigger` or `workflows:trigger`), and `describe_invalid` (exit 7) names the definition at fault. Neither changes anything.

### Changed

- The API file is the strait v2 one at 8effdd6d2 (337 operations): `strait api` knows `get-run-journal`, `download-run-value`, the `declared_in_code` field of a schedule and the comma form of `statuses` on `GET /v2/runs`.

## [0.3.0] - 2026-12-24

### Changed

- `strait init` writes apps for `@strait/ts` 0.8: the dependency is `^0.8.0`, a workflow is named by `slug`, the test calls `testWorkflow(hello, input)`, and the Cloudflare entry passes `signingSecret`. Apps made by an earlier `strait init` keep working with 0.7; to move them, follow the migration guide of `@strait/ts` 0.8.

## [0.2.3] - 2026-12-22

### Added

- `strait dev` registers the app with the local server once it answers, by a sync of its serve URL, so `strait trigger` works right after `strait dev`. The app gets a free `PORT` unless one is set, and `--app-url` names another URL. The foreground `dev` syncs again every few seconds; `strait dev sync` does it by hand after `--detach`.
- While a `strait dev` stack runs, a command with no key and no server set uses the stack's server and local key, so the local loop needs no key, as `strait guide` says. A key or a server set anywhere wins.

### Fixed

- `strait init` templates work with the published `@strait/ts` 0.7.0: Express, Lambda and Cloudflare use its `toExpressHandler`, `toLambdaHandler` and `toCloudflareHandler` adapters, Vercel and Netlify mount `serve` from `@strait/ts/serve`, and the sample test matches the run outcome with `toMatchObject`. Before, every template failed `npm run typecheck`.

## [0.2.2] - 2026-12-22

### Added

- `strait sync --with-signing-secret` sends the app's signing secret from `STRAIT_SIGNING_SECRET`, for the first sync of an endpoint and after its secret changed. Without the flag the secret is never sent, and it is never printed. The server's `signing_secret_required` refusal names the flag.

### Fixed

- Troubleshooting, the `dev` reference and `strait guide` explain that ufw on Linux blocks the local server from reaching the app, and give the command that allows it.
- `strait dev stop` and `dev status` no longer count a program that is just starting under a reused pid as the app the CLI started, so `dev stop` cannot signal it.

### Changed

- The Homebrew cask removes the macOS quarantine flag with install steps instead of a Ruby hook, which goreleaser deprecated; its description is updated for v2.
- A Windows CI job checks that the saved login file is readable only by its owner. It runs for changes to the credential store and before each release.
- `make release-smoke VERSION=x.y.z` checks a published release: every checksum, and each binary this machine can run.
- `strait dev` seeds the local stack with the server's `strait seed-dev` command, and falls back to the internal routes only for an older server image without it.
- The embedded OpenAPI file follows the server at strait v2 commit 81a7f7b31: `strait api list` and `api call` know `sync-endpoint`, and `strait sync` is checked against its schema.

## [0.2.1] - 2026-12-21

### Changed

- `strait guide`: every step of the loop ends on a "done when" check and names the branch to take when the check fails; the reference is grouped by topic (local stack, runs and waits, sync and apply, discover, output, errors, configuration).
- `strait init` writes a shorter `AGENTS.md` section: the layout and the rules for workflow code, and one instruction to run `strait guide` and follow its loop, instead of a copy of the loop. The `strait` skill points to that section and to `strait guide`.
- The install docs add `brew trust strait-dev/tap`, which Homebrew needs once before it installs from the tap.
- The released binary no longer reads `STRAIT_INTERNAL_TEST_INTERACTIVE_LOGIN`: only the binary the login end-to-end test builds with the `e2e` tag does.

## [0.2.0] - 2026-12-21

CLI 0.2.0 works only with a Strait v2 server. Use CLI 0.1.x with a v1 server. Strait v2 is orchestration-only: your code runs on your own infrastructure, your host ships it, and the CLI never builds, uploads or hosts code.

### Added

- Base: `strait api list|describe|call` (every operation of the API by operation id, with the body checked against its JSON Schema, `--paginate`, `--idempotency-key`, `--reveal`, `--remote`), `strait commands --json` (every command, flag and exit code as data) and `strait guide` (an embedded guide for coding agents).
- A typed client generated from the server's OpenAPI file, retries of 429 and 503 that honor `Retry-After`, and one error shape on stdout when stdout is not a terminal: `{"error": {"code", "message", "field", "hint", "request_id"}}`. Keys and secrets are redacted from all output.
- Exit codes 3 to 8 by kind of failure, and two new ones for waits: 9 (a run ended failed, dead_letter, timed_out, canceled or expired) and 10 (the wait timed out while the run still goes).
- `strait login` (device flow in the browser, or `--with-token` from stdin), `strait logout` and `strait whoami`. Keys are kept in the OS keychain, else in a file of mode 0600. `STRAIT_API_KEY` wins over a stored key. `strait version --check-server` and the `upgrade_required` error.
- On-call commands: `strait runs list|get|steps|logs|watch|cancel|replay`, `strait trigger <workflow-or-job> [--wait]`, `strait events send`, `strait dead-letters list|replay|purge`, `strait approvals list|decide`. `trigger --wait` and `runs watch --until-done` return the final run and set the exit code.
- Local developer loop: `strait init --host <vercel|cloudflare|express|lambda|netlify>` writes a TypeScript project with one workflow, one test, the scripts, an `AGENTS.md` section and a skill file. `strait dev` runs a local stack (server, Postgres, Redis in Docker). `strait test` runs the project's tests offline with `STRAIT_TEST=1`.
- `strait dev --detach` starts the stack and runs the app's `dev` script in the background, with `dev status`, `dev logs [--app|--server] [--follow]` and `dev stop`. `strait dev exec -- <command>` runs any command with the stack's environment. `--no-app` starts the stack alone.
- Stack secrets (the local key and signing secret) are kept in the credential store (OS keychain, else a 0600 file) and never written to `dev.json`. Output of the app and of `dev exec` has secrets removed.
- `strait sync --url <serve URL> --env <env> [--wait-ready]` tells Strait which code is live: Strait calls the endpoint and registers the code version and the workflows. It is idempotent and removes nothing. The server route is still a proposal (`docs/proposals/sync-route.md`): until it ships, sync fails with the code `sync_not_supported` and exit 8.
- `strait diff` and `strait apply` for the configuration bundle (schedules, environments, subscriptions). `apply` applies exactly the diff it printed, needs `--yes` without a terminal, and deletes nothing.
- Docs rewritten for v2: README, the Mintlify site in `docs/`, `llms.txt` and `llms-full.txt`.

### Changed

- The CLI works with a Strait v2 server only. A call to `/v2/me` that answers 404 means the server is v1.
- JSON on stdout whenever stdout is not a terminal; styled text on stderr on a terminal. No command prompts without a terminal.
- A strict golangci-lint configuration now passes across the tree.
- Go 1.27.5. Dependencies updated: lipgloss v2 (`charm.land/lipgloss/v2`), `go-keyring` 0.2.9, `golang.org/x/term` 0.49.0, `golang.org/x/sys` 0.51.0, and new `oapi-codegen` runtime and `jsonschema` v6. The bubbletea, termenv and `strait-go` dependencies are gone.

### Removed

- Every v1 command: `auth`, `jobs`, `job-groups`, `workflows`, `workflow-runs`, `triggers`, `webhooks`, `event-sources`, `log-drains`, `secrets`, `api-keys`, `team`, `projects`, `env`, `analytics`, `billing`, `usage`, `deploy`, `deployments`, `sync` (v1), `endpoint`, `worker`, `dev` (v1), `init` (v1), `migrate`, `tui`, `extension`, `export`, `llms`, `debug`, `upgrade`, and the rest. `strait api call <operation-id>` reaches what they reached: find the operation with `strait api list --filter <text>`, read it with `strait api describe <operation-id>`, call it with `strait api call`.
- `--ci`, `--non-interactive`, `--verbose` and `--api-key`. The CLI never prompts without a terminal, and the key comes from `STRAIT_API_KEY` or the keyring.

### The most used v1 commands in v2

| v1 | v2 |
|---|---|
| `strait auth login` | `strait login` |
| `strait auth whoami` | `strait whoami` |
| `strait jobs trigger <job>` | `strait trigger <job> [--wait]` |
| `strait workflows trigger <workflow>` | `strait trigger <workflow> [--wait]` |
| `strait runs list\|get\|cancel` | `strait runs list\|get\|cancel` |
| `strait runs events <run>` | `strait runs logs <run>` |
| `strait workflow-runs steps list` | `strait runs steps <run-id>` |
| `strait sync` (from `strait.json`) | `strait sync --url <serve URL> --env <env>` |
| `strait deploy push` | removed: your host deploys, then `strait sync` |
| `strait dev` (tunnel) | `strait dev` (local stack and app) |
| `strait init --template <name>` | `strait init --host <host>` |
| any other (`jobs list`, `secrets ...`, `team ...`) | `strait api list`, then `strait api call <operation-id>` |

## Before 0.2.0 (v1 work that never shipped in a release)

### Orchestration-only refactor (STR-505)

Strait pivoted from a managed-compute platform to **orchestration-only**.
Customer code now runs on customer infrastructure (Vercel, Cloudflare Workers,
AWS Lambda, Netlify, Express, Kubernetes, Go) and Strait orchestrates execution
via signed HTTPS push (`strait.serve`) or a long-lived gRPC worker stream
(`strait.worker`). The CLI surface was rewritten to match.

### Added

- `strait endpoint set|get|verify` — manage the registered HTTPS push endpoint
  for an SDK-defined job. `verify` posts an HMAC-signed canary payload
  (`X-Strait-Verify: 1`) to the registered URL and asserts the receiver
  returns a recognisable `serve()` response. Useful for confirming a
  freshly-deployed serve adapter is wired up correctly.
- `strait worker status|drain` — list active gRPC workers for a project and
  graceful-disconnect a specific worker. Workers themselves run on customer
  infrastructure via `github.com/strait-dev/strait-go/worker.Run`; scaffold
  one with `strait init --template go-worker` or `--template k8s-worker`.
- `strait sync` — `strait.json`-driven upsert of jobs and workflows
  defined in `strait.json`. Supports `--dry-run`, `--prune` (with
  `--yes` for non-interactive sessions), and produces a structured
  `{created, updated, skipped, failed, results}` summary. SDK-side
  introspection of TS/Go projects lands once `strait-go v0.2.0` ships;
  until then the manifest is the canonical input.
- `strait dev` — replaces the legacy local-server `dev` command. Launches a
  Cloudflare Quick Tunnel, patches each `strait.json` job's `endpoint_url` to
  `<tunnel-url>/<slug>`, and restores the previous endpoints on shutdown
  (pass `--keep-endpoint` to keep the tunnel URLs in place).
- `strait init --template <name>` — template-driven scaffolder backed by
  embedded starter projects. Templates: `vercel`, `cloudflare`, `lambda`,
  `netlify`, `express`, `k8s-worker`, `go-chi-serve`, `go-worker`. Use
  `strait init --list` to see the full set.
- `strait migrate inngest|trigger|hatchet` — best-effort converter that turns
  an Inngest/Trigger.dev/Hatchet export into Strait `defineJob` TypeScript
  sources plus a `strait.json` manifest. Conversion notes are surfaced
  inline as `// TODO: review` comments.
- `internal/sdk/` — forward-looking shim that new commands consume in place of
  `internal/client/`. The shim becomes a thin wrapper around `strait-go` once
  v0.2.0 is published; existing commands continue to use `internal/client/`
  until they are individually migrated. See `internal/AGENTS.md`.
- `runs events` — moved here from the deleted top-level `events` command.
- `triggers stream` — long-poll adapter that prints newly-arrived event
  triggers as JSON lines. Replaces the top-level `listen` command.
- `triggers send <key>` now accepts `--raw` to dispatch through `/v1/events`
  in addition to the typed event-trigger endpoint.
- `analytics performance` — replaces `perf`/`profile`.
- `team audit` — replaces top-level `audit`.
- `workflow-runs steps {list|approve|retry|skip|force-complete}` — collapses
  the previous flat `approve-step`/`retry-step`/`skip-step`/`force-complete-step`
  set under a single subgroup.
- `debug bundle` / `debug profile` / `debug request` — diagnostics
  consolidation. `debug profile` runs round-trip probes against the configured
  server and pairs the timings with the server's performance analytics snapshot.
- `strait tui` — interactive dashboard (k9s-style) with read-only panes for
  jobs, runs, workflows, and workflow runs. Tab/arrows switch panes; `r`
  refreshes the active pane; `?` shows keybindings. Write actions remain in
  the regular CLI surface; the TUI is the single GUI surface for the CLI.

### Removed

#### Managed-mode artifacts (STR-516)

- Top-level `deploy` (Docker build+push), `build`, `verify`, `deployments`,
  `code_deploy`.
- Internal packages: `internal/deploy/`, `internal/codedeploy/`,
  `internal/pack/`, `internal/manifest/`, `internal/devtest/`.
- Types: `MachinePreset`, `DeploymentStrategy*`, `DeploymentVersionStatus*`,
  `ExecutionModeManaged`, plus `Job.MachinePreset`/`ImageURI`/`Region`/
  `PreferredRegions`/`MachineID` and the `JobRun` mirrors.
- Client methods: `CreateDeploymentVersion`, `FinalizeDeployment`,
  `PromoteDeployment`, `RollbackDeployment`, `ListDeployments`,
  `CreateCodeDeployment`, `ConfirmCodeDeployment`, `GetCodeDeployment`,
  `ListCodeDeployments`, `RollbackCodeDeployment`, `GetServerCapabilities`.

#### `worker start` and `worker logs`

`worker start` was never implementable from the CLI alone (it needs the user's
compiled Go handlers); `worker logs` requires a server-side log-tail endpoint
that doesn't exist yet. Both are removed. Run workers on customer infra via
`strait-go/worker` (scaffold with `strait init --template go-worker`) and use
`strait worker status` / `strait worker drain` for admin operations.

#### Non-canonical commands (STR-522)

Hard-cut commands removed from the surface. Running them produces cobra's
standard "unknown command" error; use the canonical replacement instead:

| Removed | Replacement |
|---|---|
| `deploy` (Docker form) | `strait sync` (SDK-defined jobs) |
| `build` | `strait sync` |
| `verify` | `strait endpoint verify <slug>` |
| `deployments` | `strait sync` |
| `dev` (server-stack form) | `strait dev` (orchestration mode) |
| `init` (interactive wizard) | `strait init --template <name>` |
| `top` / `tui` / `agent` | use the dashboard |
| `validate` / `apply` / `diff` | `strait workflows dry-run` / `strait jobs update --dry-run` |
| `doctor` / `diagnose` / `check` / `status` / `health` / `api` | `strait debug bundle` |
| `stats` / `perf` / `profile` | `strait analytics performance` |
| `send` | `strait triggers send <key>` |
| `listen` | `strait triggers stream` |
| `drain` | `strait worker drain` |
| `events` | `strait runs events` |
| `trigger` (singular) | `strait jobs trigger` |
| `whoami` / `login` / `logout` | `strait auth whoami/login/logout` |
| `audit` | `strait team audit` |
| `schema` / `backup` / `cleanup` / `trace` / `ci` / `open` / `run` / `create` / `docs` / `update` / `fixtures` / `job-groups` / `notifications` | not in canonical surface |

#### Reshaped command tree

- `project` → `projects` with canonical `list/switch/get/create/delete` plus
  the existing `export`/`import`.
- `environments` → `env`. The `environment`/`envs`/`env` aliases were dropped.
- `auth status` → `auth whoami`.
- `jobs` dropped `describe`, `edit`, `add-dependency`; renamed `bulk-trigger`
  → `batch`. Final: `list/get/create/update/delete/clone/trigger/health/versions/dependencies/batch`.
- `runs` dropped `last`, `diff`, `tool-calls`, `usage`. Added `events`.
- `workflows` dropped `describe`, `runs`, `visualize`.
- `secrets` dropped `local`. Final: `list/create/delete` (server-side only).
- `extension` set is unchanged: `list/install/run/create/remove`.

### Migration guide

#### Managed compute → orchestration

If you were using `strait deploy` to build and push a Docker image, that
workflow is gone. Instead:

1. Adopt the Strait SDK in your codebase: `npm install @strait/ts` or
   `go get github.com/strait-dev/strait-go`.
2. Define your jobs with `defineJob({...})` (TypeScript) or `strait.DefineJob`
   (Go). See `strait init --template <name>` for working scaffolds.
3. Deploy your code to the platform of your choice (Vercel, Cloudflare,
   Lambda, your own Kubernetes cluster, etc.).
4. Run `strait sync` to upsert your SDK-defined jobs into the
   orchestrator.
5. Run `strait endpoint set <job-slug> <url>` and `strait endpoint verify
   <job-slug>` to wire up the signed-push integration.

#### Common command renames

```
strait login              → strait auth login
strait whoami             → strait auth whoami
strait events             → strait runs events
strait listen             → strait triggers stream
strait send <event>       → strait triggers send <event>
strait drain              → strait worker drain
strait perf               → strait analytics performance
strait audit              → strait team audit
strait workflow-runs approve-step → strait workflow-runs steps approve
```

## v0.1.0

Initial public release of the managed-compute CLI. Superseded by the
orchestration-only refactor in this minor.
