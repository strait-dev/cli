# Proposal: the sync route, `POST /v2/endpoints/sync`

From the CLI session (part 7 of P8) to the server session. The CLI's `strait sync` calls this route. The CLI
already ships against it: until the route exists the server answers 404 or 405 and the CLI prints the error
code `sync_not_supported`. The Go types are in `internal/sync/sync.go` (`Request`, `Response`).

## Why

Strait runs on the customer's infrastructure. The customer's host deploys the code; then CI runs
`strait sync --url <serve URL> --env <env>`. Sync (see the glossary) tells Strait which code version is live:
Strait makes a signed Describe call to the live endpoint, and registers what it answers with. The CLI never reads
the endpoint itself, because the signature, the signing secret and the SSRF guard belong to the server.

Today the client would have to read the endpoint and send `POST /v2/workflows/register` with the whole
definition, which needs the signing secret in CI and gives no "what changed" answer.

## Request

`POST /v2/endpoints/sync`, permission `deployments:write` (the same as `workflows/register`), with the
`Idempotency-Key` header. The key is `sync_` plus 32 hex characters, made from the environment, the URL and a
nonce the CLI keeps for retries inside one invocation. A repeat with the same key returns the first answer and
registers nothing.

```json
{
  "url": "https://app.example.com/api/strait",
  "environment": "production"
}
```

| Field | Rules |
|---|---|
| `url` | Required. The address where `serve()` answers. It passes the SSRF guard, as `workflows/register` does. |
| `environment` | Required. The slug of an environment of the project of the key. |

## What the server does

1. Resolves the environment. Unknown: `environment_not_found`, nothing else happens.
2. Makes the signed Describe call to `url` (through the SSRF guard and with the endpoint's signing secret, or the
   one Strait made on first registration). The endpoint answers with its code version, its per-build URL when its
   host has one, and its workflows and jobs, in the shape of `workflows/register`.
3. Refuses the whole sync when the call fails or the answer's signature is wrong. Nothing is registered.
4. Registers the code version, its URL (the per-build URL when there is one, else `url`), and the workflows and
   jobs, all or none, in one transaction.
5. Compares with what the environment had. The same code version with the same definitions registers nothing.
6. Lists the workflows the environment had that the endpoint no longer answers with. It removes nothing.

## Answer, `200`

```json
{
  "code_version": "3f9c2ab",
  "url": "https://app.example.com/api/strait",
  "per_build_url": "https://app-3f9c2ab.vercel.app/api/strait",
  "status": "created",
  "workflows": [
    {"slug": "send-invoice", "status": "created"},
    {"slug": "nightly-report", "status": "updated"},
    {"slug": "welcome", "status": "unchanged"}
  ],
  "jobs": [
    {"slug": "resize-image", "status": "unchanged"}
  ],
  "missing_workflows": ["old-onboarding"]
}
```

| Field | Meaning |
|---|---|
| `code_version` | What the endpoint reported: the host's commit, else a hash of the definitions, else what the user set. |
| `url` | The address registered for this code version. |
| `per_build_url` | The host's address for this one build. Absent when the host has none. |
| `status` | `created` when the code version is new for the environment, `unchanged` when it and its definitions are already registered. |
| `workflows[]`, `jobs[]` | One entry per workflow and job the endpoint answered with. `status` is `created`, `updated` or `unchanged`. |
| `missing_workflows` | Slugs of workflows the environment has that the endpoint no longer has. Always present, empty when none. They stay. |

The CLI prints "unchanged" and exits 0 when `status` is `unchanged` and every entry is `unchanged`.

## Errors

The usual envelope `{"error": {"code", "message", "field", "details"}}`.

| Status | `code` | When |
|---|---|---|
| 400 | `bad_request` / `validation_failed` | `url` or `environment` is missing or malformed; `field` names it. |
| 401 | `authentication_required` | No key or a bad key. |
| 403 | `forbidden` | The key lacks `deployments:write`, or is bound to one environment other than `environment`. |
| 404 | `environment_not_found` | The project has no such environment. |
| 422 | `ssrf_blocked` | `url` fails the SSRF guard. |
| 502 | `endpoint_unreachable` | The Describe call could not reach the endpoint, or it answered a non-2xx. |
| 502 | `describe_signature_invalid` | The endpoint answered, but its signature does not verify. |
| 422 | `describe_invalid` | The answer is signed but is not a valid description (for example more than 100 workflows). |
| 429, 503 | `rate_limited`, `service_unavailable` | The CLI retries these with `Retry-After`. |

A refusal registers nothing. The CLI tells a missing route from a refusal by the code: a 404 or 405 with no
`environment_not_found` code means the server has no route, and the CLI says `sync_not_supported`.

## Open points for the server session

- `/v2/deployments` (with canary, draft, finalize and promote) comes from a hosted-code model. The CLI does not
  use it for sync. Decide what it becomes; the CLI has no canary flag for sync (CLI-040).
- A code version that rolls back: `workflows/register` has `activate`. Sync of an older commit should either
  make that version current again, or the CLI adds `--activate`. The CLI sends nothing for it today.
- Add `Sync`, `Describe call` and `Per-build URL` to the server glossary.
- Add the operation `sync-endpoint` to the OpenAPI file so the CLI can drop its raw call (`internal/sync/http.go`,
  the only file that changes) and use the generated client.
