# Gateway contract (v0)

`terrarium gateway` holds the only real credentials: the Anthropic and OpenAI API keys and the
GitHub token. Sandboxes reach it at `gateway:8080`
(inference) and `gateway:3128` (CONNECT proxy) on the internal `terrarium-sandbox` network.

## Session resolution

Every request carries the per-session secret in one of these forms (`platform/internal/credentials`):

| Where | Form | Extract with |
|---|---|---|
| Inference, both harnesses | `Authorization: Bearer terrarium-<secret>` | `credentials.SecretFromBearer` |
| CONNECT | `Proxy-Authorization: Basic base64("terrarium:<secret>")` | – |
| GitHub (`/github/`) | `Authorization: Basic base64("terrarium:<secret>")` | – |

Then `store.GatewaySessionBySecretHash(credentials.Hash(secret))`. Unknown → `403`.
Inference requires `session.Live(status)`; CONNECT and `/github/` require
`session.EgressAllowed(status)` (the repository is cloned while provisioning).
The route's harness must match the session's harness. Never log secrets, bearer values or real
keys; log header names only.

Claude Code gets the placeholder in `ANTHROPIC_AUTH_TOKEN`, which it sends as a bearer token, and
the gateway's address in `ANTHROPIC_BASE_URL`. Codex (experimental) gets it in `OPENAI_API_KEY`,
which a custom provider in `config.toml` names as its `env_key`.

## Listener `:8080`

| Route | Harness | Upstream | Notes |
|---|---|---|---|
| `GET /healthz` | – | – | `200 {"ok":true}` |
| `POST /anthropic/v1/messages` | claude-code | `https://api.anthropic.com/v1/messages` | Keep query string. Set `X-Api-Key` to the real key. Forward `anthropic-beta` unchanged |
| `POST /anthropic/v1/messages/count_tokens` | claude-code | same host | same |
| `POST /openai/responses` | codex | `https://api.openai.com/v1/responses` | Set `Authorization` to the real key |
| anything else | – | – | `403`, egress event `denied` |

Match routes exactly on method + path; reject any request whose `URL.RawPath` is non-empty.
Stream responses (`FlushInterval: -1`).

Headers that authenticate a request or choose the account it is billed to are never forwarded from
the sandbox: `Authorization`, `X-Api-Key`, `Cookie`, `OpenAI-Organization`, `OpenAI-Project`,
`ChatGPT-Account-ID` and `X-OpenAI-Actor-Authorization`.

**Real credentials:** one key per provider, read from a file (trimmed) that `mise run up` fills from
the macOS keychain through a compose secret.

| Provider | File | Keychain item |
|---|---|---|
| Anthropic | `TERRARIUM_ANTHROPIC_API_KEY_FILE` | `terrarium-anthropic-api-key` |
| OpenAI (optional) | `TERRARIUM_OPENAI_API_KEY_FILE` | `terrarium-openai-api-key` |

- No key for a provider → `400` `{"error":"<provider> API key is not configured: ..."}` on its
  routes. The gateway starts without any key, and the other provider still works.
- Upstream `401` → `400` `{"error":"<provider> rejected the configured API key: ..."}`. The upstream
  body is dropped because OpenAI's quotes part of the key.
- Both are `400` because the harnesses retry `503` for up to minutes before showing the message.

**Token budget:** before forwarding inference, if `TokensUsed >= TokenBudget` → `429`
`{"error":"session token budget exhausted"}` and egress event `denied` reason `budget`. While
streaming the response through, parse usage and call `store.AddTokensUsed` once per response:
- Claude SSE: `message_start.message.usage` (`input_tokens` + `cache_creation_input_tokens`) and
  the final `message_delta.usage.output_tokens`; non-streaming JSON: top-level `usage`.
- Codex SSE: the `response.usage` of the final event (`response.completed`, `.incomplete` or
  `.failed`); non-streaming JSON: top-level `usage`. `input_tokens` includes
  `input_tokens_details.cached_tokens` and `.cache_write_tokens`, so both are subtracted from it.
Count = uncached input + cache writes + output. The same numbers and `pricing.yaml` give the cost
estimate. Not counted: server-side tools billed per call, and what a vendor bills for a response the
client abandons (for Claude the output, for Codex everything). Usage parsing must never block or alter the stream.

**Injection guard:** on priced routes (`/anthropic/v1/messages`, `/openai/responses`), when
`spec.guard` is `monitor` or `block`, scan the tool output that is new in this request: Claude's
`tool_result` blocks after the last `assistant` message (Claude Code appends `system` messages
after them), Codex's trailing
`*_call_output` input items. Earlier history was scanned when it was new. Normalize (lowercase,
drop Unicode format characters, collapse whitespace) and match the rules in
`internal/gateway/guard.go` (`override`, `prompt_leak`, `mode_switch`, `chat_markup`,
`outcome_marker`). On a match record egress event `{decision, via: inference, reason: injection,
rules, excerpt}`: `monitor` → `flagged`, request forwarded unchanged; `block` → `denied`, `403`
`{"error":"request blocked by injection guard"}`. `off` or empty (older sessions) skips the scan.
The guard is a tripwire for naive payloads, not a boundary.

## GitHub route `/github/` (listener `:8080`)

Sandboxes get `GIT_CONFIG_*` env rewriting `https://github.com/` to
`http://terrarium:<secret>@gateway:8080/github/`, so every git remote goes through the gateway.
Only the session's `spec.repo` is reachable (case-insensitive, `.git` optional); upstream paths use
the spec's spelling.

| Route | Upstream | Checks |
|---|---|---|
| `GET /github/{repo}.git/info/refs?service=git-upload-pack` | `https://github.com/{repo}.git/...` | only the `service` query parameter |
| `POST /github/{repo}.git/git-upload-pack` | same | – |
| `GET /github/{repo}.git/info/refs?service=git-receive-pack` | same | GitHub token required |
| `POST /github/{repo}.git/git-receive-pack` | same | Every ref update is a branch (`refs/heads/*`) and not a delete. Existing branches (non-zero old id) may be updated; new branches (zero old id) must be `refs/heads/terrarium/<session-id>/*`. GitHub applies an update only if the old id matches, so a non-zero old id cannot create a branch. Encoded bodies `415` |
| `POST /github/api/repos/{repo}/pulls` | `https://api.github.com/repos/{repo}/pulls` | JSON `head` is a branch name of this repository (no `owner:` fork prefix) |
| anything else | – | `403`, egress event `denied` |

- No `Authorization` → `401` with `WWW-Authenticate: Basic` (git only sends credentials after a
  challenge).
- Real credential: token string in `TERRARIUM_GITHUB_TOKEN_FILE`. git routes get
  `Basic base64("x-access-token:<token>")`, the API route `Bearer <token>`.
- Without a token, fetches are forwarded unauthenticated (public repositories still clone);
  pushes and PRs → `503`.
- Pushes and PR creations are recorded as egress events `allowed` (`via: github`, with `refs` or
  `head`); fetches are not.

## Listener `:3128` (CONNECT proxy)

- Only `CONNECT`; anything else `403`. Require `Proxy-Authorization` (`407` with
  `Proxy-Authenticate: Basic` if missing).
- Allow only port `443` and hosts exactly in the session's `Allow` list.
- Forward bytes already buffered after hijack.
- Egress event per decision: `{"decision","via":"connect","host"}`.

## Events

Write egress decisions with `store.AppendEvent(ctx, sessionID, store.EventEgress, nil, payload)`.
Allowed inference requests are not logged as events (they are visible as harness events); denied
ones are.
