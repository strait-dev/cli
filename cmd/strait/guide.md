# Strait guide for coding agents

You are driving `strait`, the command line of Strait. This guide is embedded in the binary and needs no
network. Read it once, then discover the rest with `strait commands --json` and `strait api list`.

## What Strait is

Strait runs durable background work: workflows, jobs, schedules, events, retries, approvals. The customer's
code does not run on Strait. It runs on the customer's own infrastructure (Vercel, Cloudflare, AWS Lambda,
Netlify, an Express server, or a worker process). Strait calls that code, saves the result of every step,
and keeps the run alive across failures. Because of that, this CLI never builds, uploads or hosts code. It
signs in, scaffolds a project, runs the stack locally, reads and operates runs, and tells Strait which code
is live.

## The loop

Run these in order (`init`, `dev --detach`, run the app, `trigger --wait`, `runs steps`, `test`). Each step has a command; `strait <command> --help` and `strait commands --json` give
its exact flags. A command that your build does not have yet is missing from `strait commands --json`: that
list is the truth about this binary.

1. `strait login` signs in (a browser approves a code). In CI and in agents set `STRAIT_API_KEY` instead:
   nothing is stored.
2. `strait init --host <vercel|cloudflare|express|lambda|netlify>` writes a TypeScript project with one
   workflow, one test and the scripts. It also writes an `AGENTS.md` section and a skill file.
3. `strait dev` starts the local stack (a Strait server, Postgres and Redis in Docker), runs the `dev` script
   of the project with the stack's settings in its environment, and streams the app's output; Ctrl-C drains
   and removes the stack. An agent cannot hold a foreground process, so it uses `strait dev --detach`: it
   starts the stack only and prints its status as JSON (`api_url`, `worker_addr`, `project_id`), then you run
   the app yourself. `strait dev status`, `strait dev logs [--follow]` and `strait dev stop` manage it. Until
   the server publishes an image, pass `--image <ref>` or set `STRAIT_DEV_IMAGE`. `dev` needs no key: it uses
   the key of its own local server and never reads or sends the one you signed in with.
4. `strait trigger <workflow-or-job> --input '{...}' --wait` starts a run and returns the final run.
5. `strait runs list --status failed`, `strait runs get <run-id>`, `strait runs steps <run-id>` and
   `strait runs logs <run-id>` show what happened. `strait runs replay <run-id> --from start` runs it again.
6. `strait test [-- args]` runs the `test` script with `STRAIT_TEST=1` and without any key or server address,
   so the tests run offline against the SDK's in-memory engine. Its exit code is the script's. No `test`
   script is exit 3.
7. In CI, after the host deploys: `strait sync --url <serve-url> --env production` tells Strait which code
   is live, then `strait apply --env production` applies the project's configuration (schedules,
   environments, subscriptions). `strait diff` shows what apply would change.

Ids carry a prefix: `run_01H...`, `job_...`, `evt_...`. Pass them as they are.

## Discover, never guess

- `strait commands --json` describes every command: its path, text, positional arguments, flags with type,
  default and whether required, and whether it needs an API key. It also lists the exit codes. No network.
- `strait api list [--filter text]` lists the operations of the API, over 300 of them (id, method, path, summary,
  permission). `--filter runs` narrows it.
- `strait api describe <operation-id>` prints one operation: its parameters, the JSON Schema of its request
  body and the schemas of its answers. The body of `api call` is checked against this schema before it is
  sent, and an error names the failing field.
- `strait api call <operation-id> -p name=value -f field=value [--input file|-] [--paginate]
  [--idempotency-key K]` calls any operation. `-p` sets a path, query or header parameter, `-f` sets a body
  field (a dotted name nests), `--input` reads the body from a file or stdin, `--paginate` follows
  `next_cursor` and prints every item. You pass an operation id, never a URL: the key is sent only to the
  server of the current context.
- `--remote` on `strait api ...` reads the OpenAPI file from the server, which can be newer than this CLI.

## Output

- Machine output goes to stdout, styled text to stderr. When stdout is not a terminal, or with
  `--format json`, every command prints JSON. Other formats: `jsonl`, `compact`, `yaml`, `csv`, `table`,
  `go-template`, `jsonpath`.
- A list answers `{"data": [...], "has_more": bool, "next_cursor": "..."}`. Use `--paginate` on `api call`,
  or pass `-p cursor=<next_cursor>` yourself.
- Keys and secrets are redacted from all output. `strait api call --reveal` prints them: use it only for the
  one answer that creates a key.
- `--quiet` prints only ids, one per line, for piping.
- No command ever prompts without a terminal. Destructive commands need `--yes`.

## Errors and exit codes

On failure nothing is printed to stdout except, when stdout is not a terminal or with `--format json`, this
object (the keys `field`, `hint` and `request_id` are left out when empty):

```json
{"error": {"code": "validation_failed", "message": "required field is missing", "field": "slug",
           "hint": "read the schema with `strait api describe create-environment`", "request_id": "req_..."}}
```

`code` is stable, so branch on it. `hint` names the next command to run: do that. On a terminal the same
error is one styled line on stderr. The exit code is fixed:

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

Calls that get HTTP 429 or 503 are retried by the CLI, waiting for `Retry-After` (at most 30 seconds). An
exit of 8 after that means waiting longer will not help yet.

## Configuration

- `STRAIT_API_KEY` is the key. It wins over anything stored. `STRAIT_SERVER` is the server URL,
  `STRAIT_PROJECT` the project id (sent as `X-Project-Id`), `STRAIT_FORMAT` the default format.
- `strait context create <name> --server <url> --project <id>` and `strait context use <name>` keep
  several servers or projects. `--context` and `--project` override per command.
- `strait version --check-server` reads the server's `/health` and says whether this CLI must be upgraded.
  An exit of 3 with code `upgrade_required` means upgrade the CLI. If a call to `/v2/me` answers 404, the
  server is v1 and needs CLI 0.1.x.

## Rules of thumb

- Run `strait commands --json` before you assume a command or a flag exists.
- Prefer a task command (`runs`, `trigger`, `sync`) when one exists, and `strait api call` for the rest.
- Use `--idempotency-key` on a call you might repeat, so the server does the work once.
- Read `hint` on every error before you retry.
