# Strait guide for coding agents

`strait` is the command line of Strait. This guide is embedded in the binary and needs no network. It holds
the loop and the behavior that help text does not show. For exact flags, run `strait <command> --help` or
`strait commands --json`: that list is the truth about this binary, so a command missing from it does not
exist in this build.

## What Strait is

Strait is an open source durable execution engine: durable workflows for AI agents and humans. It runs
workflows, jobs and pipelines, and saves the result of each step, so a run goes on where it stopped after a
crash, a restart or a deploy. A step runs at least once: the one that was running during a crash can run again.
Strait never runs the code: it calls the app over HTTP (on Vercel, Cloudflare, AWS Lambda, Netlify or an
Express server), or sends runs to a worker that connects to it. The host deploys the code; this CLI scaffolds,
runs the stack locally, operates runs, and tells Strait which code is live.

## The loop

Do the steps in order. Each one is done only when its **done when** holds; when it does not, take the branch
it names.

1. **Scaffold.** `strait init --host <vercel|cloudflare|express|lambda|netlify>`, then install the packages
   (`npm install`). Done when the answer lists the files and `npm run typecheck` exits 0.
2. **Start.** `strait dev --detach` starts the local stack and the project's `dev` script in the background,
   and registers the app with the local server (see Local stack). Done when its JSON shows
   `app.running: true` and a `sync` with a `code_version` (a worker app shows `worker.connected: true`
   instead: see Local stack). When `app.running` is false, read `app.exit_code` and `strait dev logs --app`, fix the
   cause, run `strait dev stop`, and start again. When `sync` has `failed: true`, read
   `strait dev logs --app`, fix the app, and run `strait dev sync`.
3. **Run.** `strait trigger <workflow> --input '{...}' --wait`. Done when it exits 0: the run is `completed`
   and stdout is the final run with its `result`. Exit 9: the run failed, go to step 4. Exit 10: the run is
   still going, run `strait runs watch <run-id> --until-done`.
4. **Inspect.** `strait runs steps <run-id>` names the failed step and its error; `strait dev logs --app`
   shows the app's side. Fix the code and repeat step 3. After you add or rename a workflow, run
   `strait dev sync` first. Done when step 3 exits 0.
5. **Test.** `strait test` and `npm run typecheck`. Done when both exit 0.
6. **Stop.** `strait dev stop` ends the app, then the stack. Done when `strait dev status` exits 5 with code
   `dev_not_running`.
7. **Ship.** The host deploys the code. Then CI, with `STRAIT_API_KEY` set, runs
   `strait sync --url <serve-url> --env <env>`, then `strait diff` and `strait apply --yes` (see Sync and
   apply). Done when each exits 0 and `missing_workflows` holds only workflows you meant to remove.

Steps 1 to 6 need no key. Step 7 and every command that reads a remote server need one: `STRAIT_API_KEY` in
CI and in agents, or `strait login` for a person at a browser.

## Local stack

- `strait dev --detach` runs a Strait server, Postgres and Redis in Docker, and the project's `dev` script.
  The app gets four settings in its environment: `STRAIT_API_URL`, `STRAIT_API_KEY`, `STRAIT_WORKER_ADDR`
  and `STRAIT_SIGNING_SECRET`. The JSON answer holds the stack (`api_url`, `worker_addr`, `project_id`) and
  the app (`app.running`, `app.pid`, `app.exit_code` once it ended).
- Once the app answers, `dev` registers it with the local server: a sync of
  `http://localhost:$PORT/api/strait` to the `development` environment, as CI does in production. The app
  gets a free `PORT` unless `PORT` is set; a wrangler project answers on 8787 and a Netlify one on 8888.
  `--app-url` names another URL. After `--detach`, `strait dev sync` registers the app again: run it after
  you add or rename a workflow. The foreground `strait dev` syncs again every few seconds on its own.
- A worker app (one that imports `@strait/ts/worker` and no `@strait/ts/serve` entry) opens no URL: its
  worker connects to the stack itself, so `dev` syncs nothing (`sync.skipped: true`) and waits for the
  worker instead: `worker.connected: true` with its `id`, or `false` with a `message` (read
  `strait dev logs --app`). The worker registers its workflows when it connects. Register its jobs before `createWorker(...).run()` with
  `register(createClient(), app, { worker: true, signingSecret: process.env.STRAIT_SIGNING_SECRET })`: without
  `signingSecret`, Strait signs the job calls with a secret the worker does not know, and each call fails
  with `strait.bad_signature`. A job registered that way keeps the wrong secret: delete the job and
  register again. The worker needs `@bufbuild/protobuf`, `@connectrpc/connect` and
  `@connectrpc/connect-node` installed.
- While the stack runs, a command with no key and no server set (no `STRAIT_API_KEY`, `STRAIT_SERVER`,
  `--server`, config or stored key) uses the stack's server and local key, so the local loop needs no key.
  A key or a server set anywhere wins.
- To run the app yourself or a one-off script, start the stack alone with `strait dev --detach --no-app`,
  then `strait dev exec -- npm run dev` (or `-- node script.js`), and register it with
  `strait dev sync --app-url <its serve URL>`. `exec` adds the four settings to that one command, passes
  its output through, and exits with its code.
- `strait dev status` shows the stack and the app. `strait dev logs [--app|--server] [--follow]` shows both
  logs by default, with lines prefixed `[app]` and `[server]`.
- The local key and signing secret live in the OS keychain (else a 0600 file) and reach only the app's
  environment. All CLI output has them removed.
- `dev` uses the key of its own local server: the key you signed in with stays out of it.
- A person at a terminal runs plain `strait dev`: stack and app in the foreground, and Ctrl-C drains and
  removes both. An agent uses `--detach`, since it cannot hold a foreground process.
- `dev` pulls `ghcr.io/strait-dev/strait:v2`; `--image <ref>` or `STRAIT_DEV_IMAGE` runs another server image.
  An image docker cannot pull fails with `image_not_found`, which names it.
- On Linux with the ufw firewall, the server in Docker cannot reach the app on this machine: runs never
  start and a sync to a local URL fails with `endpoint_unreachable`. Tell the person to run
  `sudo ufw allow in from 172.16.0.0/12` (Docker's default networks); do not change a firewall yourself.
- `strait test` runs the `test` script with `STRAIT_TEST=1` and with no key or server address, so tests run
  offline against the SDK's in-memory engine. It exits with the script's code; a project without a `test`
  script exits 3.

## Runs and waits

- `strait trigger <slug-or-id>`: an id starting `wf_` is a workflow and `job_` a job. A slug is looked up in
  workflows, then jobs; a slug that matches both exits 3 and lists them, so trigger by id or narrow with
  `--env`.
- A wait (`trigger --wait`, `runs watch --until-done`) prints nothing until the run ends, then the final run as
  one JSON document. Its exit code tells how the run ended: 0 `completed`; 9 `failed`, `dead_letter`,
  `timed_out`, `canceled` or `expired` (the reason on stderr, the run on stdout); 10 when `--timeout` ran out
  and the run is still going (error code `wait_timeout`).
- `strait runs watch <run-id>` without `--until-done`, and `runs logs --follow`, print one JSON object per line
  and end with the run.
- `strait runs replay <run-id>` makes a new run; the original stays as it was.
- `strait dead-letters purge <run-id>` deletes for good and needs `--yes`.
- `strait approvals decide <approval-id> --approve|--deny` uses the first reason code the approval allows
  unless you pass `--reason-code`.
- Ids carry a prefix (`run_01H...`, `job_...`, `evt_...`): pass them as they are.

## Sync and apply

- `strait sync` makes Strait send a signed describe call to the live URL and register what the code answers:
  its code version, its per-build URL, its workflows and jobs. Run it on every deploy: the same code answers
  `status: "unchanged"` and exits 0, and a retry after a network error registers nothing twice.
- Workflows the endpoint no longer has are listed in `missing_workflows` and stay on the server.
- A job or workflow that is `updated` lists its `changed_fields`. `schedules` lists each schedule the code
  declares (its name starts with `code:`), and each one the code no longer has, which the sync deleted: a
  status of `created`, `updated` (with `changed_fields`), `unchanged` or `deleted`. Edit such a schedule in
  the code, not with `strait api`: the next sync sets it back to what the code says.
- When the code changes schedules, the key also needs `schedules:write` and `jobs:trigger` or
  `workflows:trigger`; without them the sync fails with `forbidden` (exit 4), and the message names the
  permission. `describe_invalid` (exit 7) is a definition the server cannot read, and `field` names it, such
  as `jobs[0].schedules[1]`. Neither refusal changes anything.
- A sync makes the synced code version current for the environment, older or not: a rollback is a sync of the
  older build.
- The first sync of an endpoint, and the first after its signing secret changed, must send the secret: set
  `STRAIT_SIGNING_SECRET` to the app's value and add `--with-signing-secret` (the key needs `secrets:write`).
  Error code `signing_secret_required` (exit 7) means exactly that. `describe_signature_invalid` means the
  endpoint refused Strait's signature: the two secrets differ.
- Error code `sync_not_supported` (exit 8) means the server has no sync route yet.
- `strait diff [bundle-file]` shows what `strait apply` would CREATE, UPDATE or SKIP in the project's
  configuration: jobs, workflows, pipelines, schedules, environments, job groups and webhook subscriptions.
  `apply` applies exactly the diff it printed, and needs `--yes` without a terminal. A problem in the bundle
  names its path.

## Workers

- `strait workers signing-secret rotate [--env <env>]` makes the secret that signs the workflow calls to your
  workers, and prints it this one time as `secret`. Set it on each worker as `STRAIT_WORKER_SIGNING_SECRET`,
  not `STRAIT_SIGNING_SECRET` (that one stays the secret of signed jobs). `-q` prints the secret alone.
  `--grace` (24h when left out, 168h at most, 0 for none) is how long the old secret still signs.
- `--env` is the environment of the API key the workers connect with. Without it the command means the
  environment of your own key, or the workers whose key has no environment.
- `show` prints the dates only, never the secret; exit 5 means there is no secret yet. `delete` needs `--yes`
  without a terminal, and workers that have `STRAIT_WORKER_SIGNING_SECRET` set refuse workflow calls after it.
- Error code `unsupported_server` means the server is older than 2.1.0 and has no worker signing secret.

## Discover

- `strait commands --json` describes every command: its path, arguments, flags (type, default, required),
  whether it needs a key, and the exit codes. No network.
- Use a task command (`runs`, `trigger`, `sync`, ...) when one exists, and `strait api` for the rest:
  - `strait api list [--filter text]` lists the operations of the API (id, method, path, summary, permission).
  - `strait api describe <operation-id>` prints the parameters and the JSON Schema of the body and answers.
  - `strait api call <operation-id> -p name=value -f field=value [--input file|-] [--paginate]` calls one. The
    body is checked against the schema before it is sent, and an error names the failing field. It takes an
    operation id, so the key goes only to the server of the current context.
  - `--remote` reads the OpenAPI file from the server, which can be newer than this CLI.
- Pass `--idempotency-key` on any call you might repeat, so the server does the work once.

## Output

- Machine output goes to stdout and styled text to stderr. When stdout is not a terminal, or with
  `--format json`, every command prints JSON; `--format table` or `STRAIT_FORMAT=table` prints a table anyway.
  `--quiet` prints only ids, one per line: the `id` of each thing, or its `run_id`.
- A list answers `{"data": [...], "has_more": bool, "next_cursor": "..."}`: pass `--all`, `--paginate`, or the
  cursor back. `--format jsonl` and `--format csv` print the items alone, one per line.
- An unknown `--format`, or `go-template` or `jsonpath` without its expression, exits 3 before any call.
- Keys and secrets are redacted from all output. `strait api call --reveal` shows them: use it only for the one
  answer that creates a key.
- Commands run without input: without a terminal, nothing prompts, and a destructive command needs `--yes`.

## Errors and exit codes

On failure, stdout holds only this object (when stdout is not a terminal, or with `--format json`); `field`,
`hint` and `request_id` appear when set:

```json
{"error": {"code": "validation_failed", "message": "required field is missing", "field": "slug",
           "hint": "read the schema with `strait api describe create-environment`", "request_id": "req_..."}}
```

Branch on `code`, which is stable. Then follow the `hint`: it names the next command. On a terminal the same
error is one styled line on stderr.

| Code | Meaning |
|---|---|
| 0 | ok |
| 1 | an unexpected error |
| 2 | the CLI crashed: report it |
| 3 | usage or configuration: a wrong flag or argument, or a CLI older than the server accepts |
| 4 | auth: no key, an invalid key, or a key without the permission (HTTP 401, 403) |
| 5 | not found (HTTP 404, 410) |
| 6 | conflict: the state of the resource refuses it (HTTP 409) |
| 7 | validation: the request or the body is invalid (HTTP 400, 413, 422) |
| 8 | the server failed or cannot be reached (HTTP 5xx, 429 after the retries, network) |
| 9 | a run you waited for ended failed, dead_letter, timed_out, canceled or expired (its final state is on stdout) |
| 10 | the `--timeout` of a wait ended before the run did: the run is still going |

The CLI already retries HTTP 429 and 503, waiting for `Retry-After` (at most 30 seconds). An exit of 8 after
that means a retry now will fail the same way.

## Configuration

- `STRAIT_API_KEY` is the key and wins over anything stored. `STRAIT_SERVER` is the server URL,
  `STRAIT_PROJECT` the project id, `STRAIT_FORMAT` the default format.
- With `STRAIT_API_KEY` set, a `.strait.yaml` in the current folder cannot choose the server: its server and
  its contexts' servers are ignored with a warning. Set `STRAIT_SERVER` or `--server` instead.
- `strait context create <name> --server <url> --project <id>` and `strait context use <name>` keep several
  servers or projects; `--context` and `--project` override per command.
- Order, highest first: flags, then the environment, then the active context, then the config file. A
  context that `--context` or `STRAIT_CONTEXT` names and the config does not have exits 3.
- Exit 3 with code `upgrade_required` means this CLI is too old for the server: upgrade it.
  `strait version --check-server` checks ahead of time. A 404 on `/v2/me` means Strait 1.x, which needs
  CLI 0.1.x.
