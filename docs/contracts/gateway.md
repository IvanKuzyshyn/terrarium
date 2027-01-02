# Gateway contract (v0)

`terrarium gateway` holds the only real credentials: the Anthropic and OpenAI API keys and the
GitHub token. Sandboxes reach it at `gateway:8080`
(inference) and `gateway:3128` (CONNECT proxy) on the internal `terrarium-sandbox` network. The name
comes from the sandbox's hosts file and the gateway's address is fixed, because Docker DNS does not work
under gVisor.

## Run resolution

Every request carries the per-run secret in one of these forms (`platform/internal/credentials`):

| Where | Form | Extract with |
|---|---|---|
| Inference, both harnesses | `Authorization: Bearer terrarium-<secret>` | `credentials.SecretFromBearer` |
| CONNECT | `Proxy-Authorization: Basic base64("terrarium:<secret>")` | – |
| GitHub (`/github/`) | `Authorization: Basic base64("terrarium:<secret>")` | – |

Then `store.GatewayRunBySecretHash(credentials.Hash(secret))`. Unknown → `403`. The hash is stored
when the run starts. Every route requires the run to be `running`, which includes provisioning (the
repository is cloned then); once the run has ended, its secret is refused.
The route's harness must match the run's harness. Never log secrets, bearer values or real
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

**Accepted requests:** all inference routes read the JSON body (at most 10 MB) and forward it
unchanged only if its usage report will cover its whole cost and all its tools run in the sandbox.
Otherwise → `400` naming the problem, and egress event `denied` reason `request` or `model`. The rules
list what may pass (`internal/gateway/request.go`), so new vendor features are refused until added:
- Only known top-level fields. Refused, for example: `mcp_servers`, `container`, `fallbacks`, `thread`
  and `inference_geo` (Anthropic); `background`, `prompt`, `conversation` and `prompt_cache_options`
  (OpenAI). Duplicate field names are refused, so the vendor cannot read another value than the gateway.
- Tools: custom tools and the tools Anthropic defines but the client runs (`bash_*`, `text_editor_*`,
  `memory_*`, `computer_*`, `browser_toolset_*`, `wait_*`); for OpenAI `function`, `custom`,
  `local_shell`, `apply_patch`, `tool_search` with `execution: client`, and `namespace` of these. Tools
  declared inside messages or input items follow the same rule, and only known block and item types pass.
- Standard price only: `service_tier` is absent, `standard_only` (Anthropic) or `default` (OpenAI), and
  `speed` is absent or `standard`. No server-side compaction at Anthropic, which the usage totals leave
  out, and no explicit OpenAI cache breakpoints, which can ask for 12-hour writes.
- The model has a price in `pricing.yaml`: its exact name, optionally followed by a release date.
  `count_tokens` is free and skips this check.

After an update of Claude Code or Codex, check that a run still works.

**Spending limits:** before forwarding inference, if the run has reached `limits.cost_usd` or
`limits.token_budget` → `429` `{"error":"run cost limit of $2.00 reached"}` or
`{"error":"run token budget exhausted"}`, and egress event `denied` reason `budget`. Runs created before
the cost limit existed have none and get no model requests. The worker then stops the agent and the run
fails with the same reason.

What a request costs is known only when its response ends, so requests in flight go over the limit. A run
has at most 4 model requests in flight (`maxParallelRequests`); others wait and then see what was spent.
The overshoot is therefore less than the cost of 4 requests. An agent that works sequentially goes over by
at most one request, usually cents. The theoretical maximum is 4 requests that each write a 1M-token
prompt to the 1-hour cache and get 128K output tokens: about $42 with Claude Opus 5.6, or $106 with the
most expensive priced model, Claude Fable 5.1.

The gateway does not know the daily limit of a user. That is enforced when a run starts, and counts the run with its whole
cost limit, so nothing has to stop it later ([api.md](api.md#daily-limit)).

A response the client abandons is read to its end, for at most an hour, because only the end reports the
usage. This can cost more than letting the vendor stop, but it is exact: the only safe upper bound is
the full 128K output tokens, which with Claude Opus 5.6 is more than the default limit. The request keeps
its slot until then. If a response breaks off without final usage, the run is charged what was reported,
or else the input estimated from the request size, and
`cost_complete` becomes false. If usage cannot be stored, the gateway retries every second and the request
keeps its slot, so at most 4 responses are unrecorded before the run stops spending. Restarting the gateway
loses the usage of requests in flight.

While streaming the response through, parse usage and call `store.AddUsage` once per response:
- Claude SSE: `message_start.message.usage` (`input_tokens` + `cache_creation_input_tokens`, of which
  `cache_creation.ephemeral_1h_input_tokens` has its own price) and the final `message_delta.usage.output_tokens`; non-streaming JSON: top-level `usage`.
- Codex SSE: the `response.usage` of the final event (`response.completed`, `.incomplete` or
  `.failed`); non-streaming JSON: top-level `usage`. `input_tokens` includes
  `input_tokens_details.cached_tokens` and `.cache_write_tokens`, so both are subtracted from it.
Count = uncached input + cache writes + output. The same numbers and `pricing.yaml` give the cost
estimate. Usage parsing must never block or alter the stream.

**Injection guard:** on priced routes (`/anthropic/v1/messages`, `/openai/responses`), when
`spec.guard` is `monitor` or `block`, scan the tool output that is new in this request: Claude's
`tool_result` blocks after the last `assistant` message (Claude Code appends `system` messages
after them), Codex's trailing
`*_call_output` input items. Earlier history was scanned when it was new. Normalize (lowercase,
drop Unicode format characters, collapse whitespace) and match the rules in
`internal/gateway/guard.go` (`override`, `prompt_leak`, `mode_switch`, `chat_markup`).
On a match record egress event `{decision, via: inference, reason: injection, rules, excerpt}`: `monitor` → `flagged`, request forwarded unchanged; `block` → `denied`, `403`
`{"error":"request blocked by injection guard"}`. `off` skips the scan.
The guard is a tripwire for naive payloads, not a boundary.

## GitHub route `/github/` (listener `:8080`)

Sandboxes get `GIT_CONFIG_*` env rewriting `https://github.com/` to
`http://terrarium:<secret>@gateway:8080/github/`, so every git remote goes through the gateway.
Only the run's `spec.repo` is reachable (case-insensitive, `.git` optional); upstream paths use
the spec's spelling.

The repository must also be in `TERRARIUM_GITHUB_REPOS`, a comma-separated list of `owner/name` without
wildcards. The server reads the same list when a run is created; the gateway's check also covers runs from
before the list changed. An empty list allows no repository, and an invalid entry stops both at startup.
Otherwise → `403`, egress event `denied` reason `repository`. Public repositories are no exception: what an
agent reads can carry instructions, and the gateway attaches the token to clones too.

| Route | Upstream | Checks |
|---|---|---|
| `GET /github/{repo}.git/info/refs?service=git-upload-pack` | `https://github.com/{repo}.git/...` | only the `service` query parameter |
| `POST /github/{repo}.git/git-upload-pack` | same | – |
| `GET /github/{repo}.git/info/refs?service=git-receive-pack` | same | GitHub credential required |
| `POST /github/{repo}.git/git-receive-pack` | same | Every ref update creates or updates `refs/heads/terrarium/<run-id>/*` or the inherited branch; no other branch, no tags, no deletes, no signed pushes. Encoded bodies `415` |
| `POST /github/api/repos/{repo}/pulls` | `https://api.github.com/repos/{repo}/pulls` | JSON with only `title`, `body`, `head`, `base` and `draft`, each at most once. `head` is a branch of this run or the inherited branch, `draft` is `true`. The body is encoded again before it is sent |
| `GET /github/check/pulls/{number}` | `https://api.github.com/repos/{repo}/pulls/{number}` | GitHub credential required; see below |
| `GET /github/config` | `https://api.github.com/repos/{repo}/commits`, `/git/trees/{sha}` and `/git/blobs/{sha}` | For the worker, before there is a sandbox; `403` once the run has its settings. See below |
| anything else | – | `403`, egress event `denied` |

So a run cannot merge, approve, comment on or close a pull request, mark it as ready, change its base, enable
auto-merge, or use GraphQL. Creating a pull request refuses GitHub's other fields because `head_repo` takes
the branch from a fork and `issue` turns an existing issue into the pull request. Of the sandbox's headers
only those git needs are forwarded, so `X-HTTP-Method-Override` cannot change what a request does.

**The inherited branch.** A follow-up may also push to the one branch on which the earlier run published its work
([api.md](api.md#follow-ups)). The name must match exactly. It comes from the run's row in the database, where the server
put it when the follow-up was created, from the checked pull request or the pushes that the gateway had allowed.
So it always starts with the prefix of an earlier run of the chain, and nothing a sandbox says later changes it.
Force pushes cannot be told apart from others here, for this branch as for the run's own.

**Checking a pull request.** The gateway asks GitHub and answers:

| Answer | When |
|---|---|
| `200 {"commit":"<head sha>","branch":"terrarium/..."}` | It is open and a draft, and its head is a `terrarium/<run-id>/` branch or the inherited branch in this repository, not in a fork |
| `422 {"error":"it is not a draft"}` | It is not, it does not exist, or there is no GitHub credential |
| `503 {"error":"GitHub's rate limit is reached"}` | GitHub does not answer within 15 seconds or answers anything but `200` and `404`, redirects included |

`submit-result` asks when the agent submits, and the worker asks again at the end of the run with the same
run secret ([api.md](api.md#results)).

**The repository's config file.** The worker asks with the run's secret, and sandboxes cannot: the route is closed as soon as the
file's settings are stored, which is before the run's sandbox exists. The gateway finds the head of the default branch, looks for
`.terrarium.yaml` in its root directory and answers:

| Answer | When |
|---|---|
| `200 {"commit":"<sha>","found":true,"content":"<base64>"}` | The file is there. Without one, `found` is false; in a repository without commits, `commit` is missing too |
| `422 {"error":"..."}` | The repository does not exist or cannot be read. Or the file is not a regular one, is larger than 16 KB or is called `.terrarium.yml` |
| `503 {"error":"..."}` | As for pull requests. The worker tries again |

It works without a GitHub credential for public repositories. The gateway does not look into the file; the worker does. It remembers what the newest
commit of each repository has, so a run costs one request to GitHub, and up to two more after a new commit.

- No `Authorization` → `401` with `WWW-Authenticate: Basic` (git only sends credentials after a
  challenge).
- Real credential: a token of the [GitHub App](../github-app.md) if it is installed on the repository, else the string in
  `TERRARIUM_GITHUB_TOKEN_FILE`. git routes get `Basic base64("x-access-token:<token>")`, the API routes `Bearer <token>`.
- The app's settings are `TERRARIUM_GITHUB_APP_CLIENT_ID` and the file `TERRARIUM_GITHUB_APP_PRIVATE_KEY_FILE`. With one but not the other, or
  an invalid key, the gateway does not start. Its tokens are for one repository, with `contents` and `pull_requests`, and are kept in memory and renewed
  5 minutes before they end. If the app is installed but gives no token → `503` with the reason, not the other token.
- Without either, fetches are forwarded unauthenticated (listed public repositories still clone);
  pushes and PRs → `503`.
- Clones lack the contents of old file versions, so git also fetches during a run, by object id. Each
  such fetch is two requests to GitHub. If one is refused or GitHub is down, the git command fails; it does not
  answer from what it has.
- Pushes and PR creations are recorded as egress events `allowed` (`via: github`, with `refs` or
  `head`); fetches are not.

## Mentions (no route)

With a GitHub App, the gateway does two things for runs that [comments](../github-app.md) start. Both are asked for in the database, because only
the gateway has GitHub credentials, and a route for them could be found by sandboxes.

**Who can write.** The webhook listener adds a row to `github_permission_checks` and waits up to 7 seconds; GitHub's webhooks give up after 10. The
gateway looks twice a second, asks `GET /repos/{repo}/collaborators/{login}/permission` and stores the answer: yes for `admin` and `write`, which include *maintain*,
if the numeric user id is the sender's too. The repository must be in `TERRARIUM_GITHUB_REPOS`. Without an answer, no run starts.

**The result.** The run and its row in `github_replies` are created in one transaction. Every 5 seconds the gateway looks for runs that have
ended, in whatever way, and posts [a comment](../github-app.md#the-comment-with-the-result).

- Before each attempt it counts it. If an earlier one may have succeeded, because the connection broke or the gateway died, it first looks for its own comment with the
  run's id. GitHub has no idempotency keys for comments.
- It tries again after 1, 2, 4 and so on up to 60 minutes, until 24 hours after the run's end. System events of the run name the first failure, and the end of it.
- **Guarantee:** one comment, except in two cases. None, if GitHub refuses it for 24 hours or the app is removed. Two, if GitHub publishes one more
  than a minute after the connection for it broke, or does not list it yet by then.

The tokens for both have only `issues` and `pull_requests`.

## Listener `:3128` (CONNECT proxy)

- Only `CONNECT`; anything else `403`. Require `Proxy-Authorization` (`407` with
  `Proxy-Authenticate: Basic` if missing).
- Allow only port `443` and hosts exactly in the run's `Allow` list. The server computes that list from the
  [network policy](../operations.md#network-policies) when the run is created, and the worker narrows or replaces it with the
  [repository's config file](api.md#config-file-of-the-repository) before there is a sandbox; the gateway knows nothing of `extends` and `deny`.
- The host must resolve to a public address. Private, loopback, link-local and shared (100.64.0.0/10) addresses → `403`.
- After its `200` the gateway reads the client's TLS ClientHello, at most 64 KB and 10 seconds, and sends
  it on only if its server name is the host of the `CONNECT`, in upper or lower case. TLS is not
  terminated. Otherwise the connection is closed; a client that named no or another host first gets the TLS alert
  `unrecognized_name`, which curl, Node and Python show by that name.
- Only the first ClientHello is checked, and what follows is encrypted. What that leaves open is in the
  [threat model](../threat-model.md#allowed-hosts-on-shared-cdns).
- Egress event per decision: `{"decision","via":"connect","host"}`, and for `denied` a `reason`: `method`, `status`,
  `port`, `host`, `address`, `server_name` (with the name as `server_name`), `no_server_name` or `not_tls` (no
  complete ClientHello). `allowed` is recorded after the check, so not when the host cannot be
  reached (`502`), and nothing is recorded if the client leaves without sending anything.

## Events

Write egress decisions with `store.AppendRunEvent(ctx, runID, store.EventEgress, payload)`.
Allowed inference requests are not logged as events (they are visible as harness events); denied
ones are.
