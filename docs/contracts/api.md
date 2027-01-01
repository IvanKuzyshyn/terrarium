# HTTP API contract (v1)

Base URL: `http://127.0.0.1:8080`. JSON in and out. Machine-readable spec: `GET /openapi.yaml`
(OpenAPI 3.1, `platform/internal/api/openapi.yaml`); interactive docs: `GET /docs` (Scalar). Tests fail if a
REST route or response shape differs from the spec, so update it with every API change. Errors: `{"error": "<message>"}` with a 4xx/5xx
status.

**Auth:** every endpoint except `/healthz` and `/login` requires `Authorization: Bearer <token>`,
the user's token from `POST /login`. Missing or unknown token → `401`. Every user can list and read
every run; only its owner (the user who created it) can cancel it, anyone else → `403`.

The same operations are available as MCP tools: [mcp.md](mcp.md).

## Endpoints

| Method | Path | Body | Success |
|---|---|---|---|
| `GET` | `/healthz` | – | `200 {"ok":true}` |
| `POST` | `/login` | `{"name":"alice"}` | `200 {"name","token","created"}`. Creates the user on first use; the same name always gets the same token. Name: lowercased, 1–39 of `a-z 0-9 . _ -`, starting with a letter or digit (`400` otherwise). No password: answered only when the addressed host (`X-Forwarded-Host` from the web UI, else `Host`) is in `TERRARIUM_LOGIN_ALLOWED_HOSTS` (default `localhost`, which includes `127.0.0.1` and `::1`), else `403` |
| `GET` | `/whoami` | – | `200 {"name":"alice"}` |
| `GET` | `/presets` | – | `200 {"presets":[{"name":"default"},{"name":"explore"}]}` |
| `POST` | `/runs` | `{"name":"...", "harness":"claude-code"\|"codex", "prompt":"...", "repo":"owner/name"?, "preset":"default"?, "model":"..."?}`, optional header `Idempotency-Key` | `202 Run`; see [Runs](#runs) |
| `GET` | `/runs` | query `status` (comma-separated), `limit` (1–200, default 50), `offset` | `200 {"runs":[Run], "total": <matching count>}`, newest first, without `prompt` |
| `GET` | `/runs/{id}` | – | `200 Run` |
| `POST` | `/runs/{id}/cancel` | – | `200 Run` |
| `GET` | `/runs/{id}/events` | query `after`, `kind`, `limit` (1–1000, default 500) | `200 {"events":[RunEvent],"next_after":<id>}`; with `Accept: text/event-stream` an SSE stream |

Validation: `name` required, 1–120 characters after trimming, not unique (runs are identified by `id`
only). `prompt` non-empty, ≤ 100 KB. `repo` is `owner/name` (GitHub repository, cloned into
`/home/agent/work`). Unknown query values → `400`.

## Runs

A run is one request with at most one outcome: a fresh sandbox, one agent process, and the sandbox is
always removed at the end. The preset is resolved once, at creation, so later preset edits do not
affect the run. Its default limits are $2 and 30 minutes (`limits` in `platform/config/presets.yaml`).
A Temporal workflow with the run's id executes it (`platform/internal/orchestration`).

| Status | Can become |
|---|---|
| `queued` | `running`, `failed` (could not be started), `cancelled` |
| `running` | `succeeded`, `failed`, `needs_input`, `cancelled` |
| `succeeded`, `failed`, `needs_input`, `cancelled` | – (terminal) |

| Ends as | When |
|---|---|
| `succeeded` | The agent reported success and exited with status 0 |
| `failed` | Anything else, with the reason in `error`: provisioning failed, the agent failed or exited without a result, the step limit, token budget or cost limit was reached (`cost limit of $2.00 reached`), the sandbox was lost, or the run took longer than the preset's `ttl_seconds`, counted from `started_at` and including provisioning (`timed out after 30m0s`) |
| `cancelled` | The owner cancelled it |
| `needs_input` | Not used yet |

Agents exit normally even when they could not do the task, so they report that themselves: every
sandbox's `CLAUDE.md` / `AGENTS.md` tells the agent to end its final reply with
`TERRARIUM_OUTCOME: failed - <reason>` in that case, and the run is then `failed` with error
`agent reported failure: <reason>`. This is a convention, not a guarantee: an agent can still claim
success.

**Starting.** `POST /runs` also answers `202` when Temporal is down. The run stays `queued`, and the
worker starts it within about 30 seconds after Temporal is back. There is no limit on runs at once.

**Idempotency.** With an `Idempotency-Key` header (1–255 printable ASCII characters, no spaces), a
retry returns the run the first request created, in its current state, even if the preset has changed
since. The same key with a different body → `409`. Keys are per user and do not expire.

**Cancel.** A queued run becomes `cancelled` at once. A running run gets `cancel_requested: true`;
its agent gets TERM, then KILL after 10 seconds, its last output is stored, and the sandbox is removed.
It may still end with another outcome if it finishes first. Cancelling a finished run changes nothing
and returns it with `200`, so a cancel that loses the race against completion is not an error; check
`status` for the outcome.

```jsonc
// Run
{
  "id": "uuid",
  "owner": "alice",
  "name": "fix flaky test",
  "status": "queued|running|succeeded|failed|needs_input|cancelled",
  "cancel_requested": false,       // true once a running run was asked to stop
  "harness": "claude-code|codex",
  "preset": "default",
  "repo": "owner/name",            // omitted if none
  "model": "...",                  // omitted if harness default
  "prompt": "...",                 // omitted in lists
  "error": "...",                  // why a run failed
  "tokens_used": 12345,            // uncached input, cache writes and output
  // Estimate in USD from API list prices (platform/config/pricing.yaml). The vendor's invoice is
  // authoritative. Can exceed the cost limit, and can still grow for a while after the run
  // ends, when an interrupted response is charged (docs/contracts/gateway.md).
  "cost_usd": 0.42,
  // false if a response broke off without reporting its usage (cost_usd is then a lower bound)
  "cost_complete": true,
  // Container runtime the run's sandbox was created with: "runsc" is gVisor, anything else a plain
  // container ("runc"), which is unsafe. Omitted until there is a sandbox, and for runs from before
  // it was recorded. Requests cannot choose it
  "runtime": "runsc",
  "created_at": "RFC3339",
  "started_at": "RFC3339",         // omitted until it starts
  "ended_at": "RFC3339"            // omitted until it ends
}

// RunEvent
{"id": 42, "run_id": "uuid", "kind": "lifecycle|harness|stderr|egress|system", "payload": {...}, "ts": "RFC3339"}
```

### Events

| kind | payload |
|---|---|
| `lifecycle` | `{"status":"running","message":"creating sandbox"}` |
| `harness` | `{"harness":"claude-code"\|"codex","event":<one raw JSON line from the harness>}`. Claude: stream-json (`system/init`, `assistant`, `user` tool results, `result`). Codex: `--json` (`thread.started`, `turn.started`, `item.started`/`item.completed` with `item.type` = `agent_message`/`command_execution`/`file_change`/..., `turn.completed`, `turn.failed`, `error`) |
| `stderr` | `{"line":"..."}` |
| `egress` | `{"decision":"allowed"\|"denied"\|"flagged","via":"connect"\|"inference"\|"github","host":"...","method":"...","path":"...","reason":"..."}` |
| `system` | `{"message":"..."}` |

NUL characters and broken Unicode in an agent's output are replaced with U+FFFD.

SSE format:

```
id: 42
event: harness
data: {RunEvent JSON}

```

The server sends events with `id > after` in order, then follows new ones (poll interval ≤ 1 s).
A comment line `: ping` is sent every 15 s. Resuming from the last received id (`after` or
`Last-Event-ID`, whichever is larger) neither loses nor repeats events. An invalid cursor → `400`. The
agent's output is stored before the run ends, and the stream ends once the run has ended and its
events are sent.
