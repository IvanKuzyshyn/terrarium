# MCP contract (v1)

The server offers the run operations of the [HTTP API](api.md) as MCP tools, so another agent (Claude
Code, Codex, Cursor...) can start, follow, continue and cancel runs. Code: `platform/internal/api/mcp.go`.

- Endpoint: `POST http://127.0.0.1:8080/mcp`, Streamable HTTP, stateless (no `Mcp-Session-Id`), JSON
  responses. Same process and port as the HTTP API.
- Auth: `Authorization: Bearer <API token>`; missing or unknown → `401`. Create one per client in the web UI,
  under **Account**, so that each can be revoked. Runs started over MCP belong to the token's user.
- Requests from the sandbox network → `403`, as for the HTTP API. Request bodies are limited to 200 KB.
- The tools call the same functions as the HTTP handlers, so validation, limits, idempotency and
  [authorization](api.md#authorization) are the same. Snapshots and the [log of trigger deliveries](api.md#triggers) are available only over HTTP. Caller mistakes come back as
  tool errors (`isError: true`) with the message, internal failures as "internal error".
- When a client disconnects, its call stops. The run itself goes on.

## Tools

| Tool | Input | Output |
|---|---|---|
| `list_options` | – | `harnesses[]` (`name`, `experimental`); `sandboxes[]` (`name`, `cost_limit_usd`, `time_limit_seconds`, `token_budget`, `max_agent_steps`, `allowed_hosts`); `spending` (`used_usd`, `limit_usd`, `resets_at`), what is left of the caller's [daily limit](api.md#daily-limit) |
| `start_run` | `name`, `harness`, `prompt`, `repo`?, `sandbox`? (without one, the [repository's config file](api.md#config-file-of-the-repository) can choose), `model`? (as `POST /runs`; the error for a `repo` that is not allowed lists those that are), `idempotency_key`? (as the `Idempotency-Key` header; both share the same keys) | Result |
| `follow_up_run` | `id` of a run that has ended, `prompt`, `name`?, `model`?, `start_clean`?, `idempotency_key`? (as `POST /runs/{id}/follow-up`) | Result of the new run |
| `get_run` | `id` | Result |
| `list_runs` | `status[]`?, `limit`? (1–50, default 20), `offset`? | `{runs[], total}`, newest first, without `prompt` and `result` |
| `wait_for_run` | `id`, `timeout_seconds`? (1–50, default 30) | Result, as soon as the run has ended. At the timeout: its current state with `timed_out: true`; call again to go on waiting |
| `get_run_events` | `id`, `after`?, `kind`?, `limit`? (1–50, default 20) | `{events[], next_after, has_more}`, oldest first. `payload` is the event's JSON as a string |
| `cancel_run` | `id` | Result |

A Result is the `Run` of the HTTP API, including the `result` that the agent submitted, the state of its `snapshot` and the caller's `allowed_actions`, plus
`final_message`, the agent's last message, once the run has ended. If the run did not succeed, that can be
an intermediate message. A run that ended as `needs_input` asks for something in `result.summary`; answer with `follow_up_run`.

At the daily limit `start_run` and `follow_up_run` return an error with what was used, the limit and when it resets. A run that has to
wait comes back as `queued`, and its `queue` says for what ([api.md](api.md#queue)); `wait_for_run` also waits through that time.

The wait is at most 50 seconds because common MCP clients give up on a call after 60.

Long text is cut and ends with `... [cut, N bytes in total]`: `final_message`, `result.answer` and `result.report` at 20,000 bytes, `error` at
2000 (200 in lists), `prompt` at 1000, each event payload at 2000. A page of events holds at most 20,000
bytes of payload. The HTTP API returns everything in full.

Agent output is untrusted. The tool descriptions say so, but a client can still be influenced by it.

## Client setup

Create a token in the web UI under **Account**, which also shows the command for Claude Code with the token in it.

```bash
export TERRARIUM_TOKEN=trm_...
claude mcp add --transport http --scope user terrarium http://127.0.0.1:8080/mcp \
  --header "Authorization: Bearer $TERRARIUM_TOKEN"
codex mcp add terrarium --url http://127.0.0.1:8080/mcp --bearer-token-env-var TERRARIUM_TOKEN
```
