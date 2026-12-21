# Changelog

All notable changes to the Strait CLI are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project adheres
to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## Unreleased

### v2 base (breaking)

The CLI now works with a Strait v2 server and needs one. Use CLI 0.1.x with a v1 server.

- Added `strait api list|describe|call` (every operation of the API by operation id, with the body checked against its JSON Schema), `strait commands --json` (every command, flag and exit code as data), and `strait guide` (an embedded guide for coding agents).
- Added a typed client generated from the server's OpenAPI file, retries of 429 and 503 that honor `Retry-After`, and one error shape: `{"error": {"code", "message", "field", "hint", "request_id"}}` on stdout when stdout is not a terminal.
- Keys and secrets are redacted from all output (`strait api call --reveal` shows them).
- Removed every v1 command: `auth`, `jobs`, `runs`, `workflows`, `workflow-runs`, `triggers`, `webhooks`, `event-sources`, `log-drains`, `secrets`, `team`, `projects`, `env`, `analytics`, `billing`, `usage`, `deploy`, `deployments`, `sync` (v1), `endpoint`, `worker`, `dev` (v1), `init` (v1), `migrate`, `tui`, `extension`, `export`, `llms`, `debug`, `upgrade`, and the rest. `strait api call <operation-id>` reaches what they reached. `strait runs`, `trigger`, `login`, `init`, `dev`, `test` and `sync` return in v2 form.
- Removed `--ci`, `--non-interactive`, `--verbose` and `--api-key`; the CLI never prompts without a terminal, and the key comes from `STRAIT_API_KEY` or the keyring.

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
