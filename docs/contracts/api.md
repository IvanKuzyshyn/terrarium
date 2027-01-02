# HTTP API contract (v1)

Base URL: `http://127.0.0.1:8080`. JSON in and out. Machine-readable spec: `GET /openapi.yaml`
(OpenAPI 3.1, `platform/internal/api/openapi.yaml`); interactive docs: `GET /docs` (Scalar). Tests fail if
routes, requests or answers differ from the spec, or if it has something that no test uses, so update it with every API change. Errors: `{"error": "<message>"}` with a 4xx/5xx
status.

**Auth:** every endpoint except `/healthz`, `/login/{provider}`, `/openapi.yaml` and `/docs` requires `Authorization: Bearer <token>`
with an API token or a session token, see [Authentication](#authentication). Missing or unknown token → `401`. What a user may do
with a run: [Authorization](#authorization).

The same operations are available as MCP tools: [mcp.md](mcp.md).

## Endpoints

| Method | Path | Body | Success |
|---|---|---|---|
| `GET` | `/healthz` | – | `200 {"ok":true}` |
| `POST` | `/login/{provider}` | for `password`: `{"name":"alice","password":"...","previous_token":"..."?}` | `200 {"name","token","expires_at"}`, a session token |
| `POST` | `/logout` | – | `204`. Session token only |
| `POST` | `/password` | `{"current_password":"...","new_password":"..."}` | `204`; `403` if the current one is wrong. Session token only |
| `GET` | `/tokens` | – | `200 {"tokens":[{"id","name","created_at","last_used_at"?,"expires_at"?}]}`, your own, newest first. Session token only |
| `POST` | `/tokens` | `{"name":"laptop","expires_in_hours":24?}` | `201`, the same fields and `token`, which is not shown again. Session token only |
| `DELETE` | `/tokens/{id}` | – | `204`; `404` if you have no such token. Session token only |
| `GET` | `/whoami` | – | `200 {"name":"alice","admin":false,"spending":{"used_usd":3.2,"limit_usd":10,"resets_at":"RFC3339"}}`; see [Daily limit](#daily-limit) |
| `GET` | `/sandboxes` | – | `200 {"sandboxes":[{"name":"browser"},{"name":"default"},{"name":"explore"}]}` |
| `POST` | `/runs` | `{"name":"...", "harness":"claude-code"\|"codex", "prompt":"...", "repo":"owner/name"?, "sandbox":"default"?, "model":"..."?}`, optional header `Idempotency-Key` | `202 Run`; see [Runs](#runs) |
| `GET` | `/runs` | query `status` (comma-separated), `limit` (1–200, default 50), `offset` | `200 {"runs":[Run], "total": <matching count>}`, newest first, without `prompt` and `result` |
| `GET` | `/runs/{id}` | – | `200 Run` |
| `POST` | `/runs/{id}/cancel` | – | `200 Run` |
| `POST` | `/runs/{id}/follow-up` | `{"prompt":"...", "name":"..."?, "model":"..."?, "start_clean":false?}`, optional header `Idempotency-Key` | `202 Run`, the new run; see [Follow-ups](#follow-ups) |
| `GET` | `/runs/{id}/snapshot` | – | `200`, a `.tar.gz` file; see [Downloading a snapshot](#downloading-a-snapshot) |
| `GET` | `/runs/{id}/events` | query `after`, `kind`, `limit` (1–1000, default 500) | `200 {"events":[RunEvent],"next_after":<id>}`; with `Accept: text/event-stream` an SSE stream |
| `GET` | `/trigger-deliveries` | query `limit` (1–200, default 50), `offset` | `200 {"deliveries":[Delivery],"total":n}`, newest first; see [Triggers](#triggers) |

Validation: `name` required, 1–120 characters after trimming, not unique (runs are identified by `id`
only). `prompt` non-empty, ≤ 100 KB. `repo` is `owner/name` (GitHub repository, cloned into
`/home/agent/work`) and on the operator's list `TERRARIUM_GITHUB_REPOS`, else `400` with the allowed ones;
an empty list allows none. Unknown query values → `400`.

## Authentication

There is no sign-up. Whoever runs the deployment manages users with `mise run users`, which writes to the
database; no endpoint creates users. A user name is 1–39 of `a-z 0-9 . _ -`, starting with a letter or digit,
and is not case-sensitive at login. A password has at least 15 characters.

| | Session token `trs_...` | API token `trm_...` |
|---|---|---|
| From | `POST /login/{provider}` | `POST /tokens`, or **Account** in the web UI |
| Works until | 7 days, logout, a password change or reset, or the user is disabled | It is revoked or expires, or the user is disabled |
| Can | Everything | Everything but log out, change the password and manage tokens (`403`), so a leaked one cannot create others |

Both are random, and only their sha256 is stored. Disabling a user deletes their API tokens; enabling the
user brings neither kind back. A request still open when its token stops working, such as an event
stream, is closed within 10 seconds.

**Login.** Refused logins get the same `401` whether the password is wrong or the user is unknown, disabled
or without a password, and take as long. Login is served only when the addressed host (`X-Forwarded-Host` from
the web UI, else `Host`) is in `TERRARIUM_LOGIN_ALLOWED_HOSTS` (default `localhost`, which includes
`127.0.0.1` and `::1`), and never to a page of another origin, else `403`.

**Repeated failures.** After 5 failures for a user name, each further attempt has to wait after the last refusal: 1 second, then twice
as long each time, up to a minute. Earlier attempts get `429` with `Retry-After`, and the password is not checked.
Fifteen minutes without an attempt, or a success, reset the count. Attempts with `previous_token`, any session
token of that user from the last 90 days, ended or not, are counted by that token instead, so failures of
strangers do not stop a browser that has logged in before. The counts are in memory. `429` also means that too
many logins are waiting to be checked.

**Providers.** A way to log in implements `Provider` (`platform/internal/auth`): it turns the body of
`POST /login/{provider}` into a user. Sessions, tokens and disabling are the same for all. `password` is the only
one; OpenID Connect is planned.

## Authorization

Every user can list and read every run, its events included. Only the run's owner and admins can cancel it,
follow up on it or download its snapshot; anyone else gets `403`. The kind of token makes no difference.

- `allowed_actions` of a run says which of these the caller may do. It does not say whether the run's status
  allows it now. The web UI and MCP clients use it instead of knowing the rule.
- The owner is the user who started the run. A follow-up belongs to whoever starts it, also when an admin continues
  the run of someone else: it counts toward the [daily limit](#daily-limit) of that admin, not of the earlier run's owner.
- A run that a [trigger](#triggers) started belongs to `trigger:<name>`. That is no user, so only admins can act on it.
- The run's events name who cancelled it, continued it or downloaded its snapshot.

The rule is a `Policy` (`platform/internal/authz`), separate from how users log in. The HTTP API and MCP ask it before
every action. Viewing is not part of it. `OwnerOrAdmin` is the only implementation; another one is set in
`platform/cmd/terrarium/server.go`.

## Runs

A run is one request with at most one outcome: a fresh sandbox, one agent process, and the sandbox is
always removed at the end. The settings come from the
[sandbox file](../operations.md#sandboxes-and-network-policies) that `sandbox` names. They are read once, at creation, so later edits do
not affect the run. With a `repo`, the repository's own file is applied once more when the run starts, see
[Config file of the repository](#config-file-of-the-repository). The shipped limits are $2 and 30 minutes.
A Temporal workflow with the run's id executes it (`platform/internal/orchestration`).

| Status | Can become |
|---|---|
| `queued` | `running`, `failed` (could not be started, or the daily limit was reached), `cancelled` |
| `running` | `succeeded`, `failed`, `needs_input`, `cancelled` |
| `succeeded`, `failed`, `needs_input`, `cancelled` | – (terminal) |

| Ends as | When |
|---|---|
| `succeeded` | The agent submitted a result with this status |
| `needs_input` | The agent submitted a result with this status: it cannot go on without information or a decision, which `result.summary` asks for. Answer with a [follow-up](#follow-ups) |
| `failed` | The agent submitted a result with this status (`agent reported failure: <summary>`), or there is no valid result. The reason is in `error`: the [repository's config file](#config-file-of-the-repository) is invalid or could not be read, provisioning or a setup command failed (`setup command 2 of 3 exited 1: <last error line>`), the agent failed, exited without submitting a result or left an invalid one, the step limit, token budget or cost limit was reached (`cost limit of $2.00 reached`), the sandbox was lost, the [daily limit](#daily-limit) was reached before it could start, or the run took longer than the sandbox's `ttl_seconds`, counted from when the repository's config file was read and including provisioning and setup commands (`timed out after 30m0s`) |
| `cancelled` | The owner or an admin cancelled it before a result was submitted |

**Starting.** `POST /runs` also answers `202` when Temporal is down. The run stays `queued`, and the
worker starts it within about 30 seconds after Temporal is back.

**Idempotency.** With an `Idempotency-Key` header (1–255 printable ASCII characters, no spaces), a
retry returns the run the first request created, in its current state, even if the sandbox file has changed
since. The same key with a different body → `409`. Keys are per user and do not expire.

**Cancel.** A queued run becomes `cancelled` at once. A running run gets `cancel_requested: true`;
its agent gets TERM, then KILL after 10 seconds, its last output is stored, and the sandbox is removed.
It still ends with the result if the agent had submitted one. Cancelling a finished run changes nothing
and returns it with `200`, so a cancel that loses the race against completion is not an error; check
`status` for the outcome.

```jsonc
// Run
{
  "id": "uuid",
  "owner": "alice",                // or "trigger:<name>"
  "name": "fix flaky test",
  "status": "queued|running|succeeded|failed|needs_input|cancelled",
  "cancel_requested": false,       // true once a running run was asked to stop
  "harness": "claude-code|codex",
  "sandbox": "default",            // name of the sandbox file; the repository's file can change it when the run starts
  "repo": "owner/name",            // omitted if none
  "model": "...",                  // omitted if harness default
  "prompt": "...",                 // omitted in lists
  "error": "...",                  // why a run failed
  "result": {"status": "succeeded", "summary": "...", "answer": "..."}, // see Results; omitted in lists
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
  // What the sandbox can reach besides the model API and the run's repository. Fixed at creation, or with a repository once
  // there is a repo_config. Omitted in lists.
  // No "policy" without one, and for runs from before it was recorded
  "network": {"policy": "package-registries", "allowed_hosts": ["registry.npmjs.org"]},
  // See Config file of the repository. Omitted until it was read, without a repository and for runs from before there was one
  "repo_config": {"commit": "<sha>", "found": true},
  // See Snapshots. Omitted until the run has ended, and for runs that ended before there were snapshots
  "snapshot": {"status": "available", "size_bytes": 48211, "expires_at": "RFC3339"},
  // See Follow-ups. Omitted if the run does not continue another one
  "follow_up": {"of": "uuid", "start_clean": false, "branch": "terrarium/<run id>/...", "inherited": "conversation"},
  "follow_ups": ["uuid"],          // the runs that continue this one, oldest first; omitted in lists and if none
  "allowed_actions": ["cancel", "follow_up", "download_snapshot"], // see Authorization; can be empty
  "queue": {"waits_for": "slot", "position": 3}, // see Queue; only while it is queued, omitted in lists
  "created_at": "RFC3339",
  "started_at": "RFC3339",         // omitted until it starts
  "ended_at": "RFC3339"            // omitted until it ends
}

// RunEvent
{"id": 42, "run_id": "uuid", "kind": "lifecycle|harness|stderr|egress|system", "payload": {...}, "ts": "RFC3339"}
```

### Config file of the repository

A run with a `repo` uses the repository's `.terrarium.yaml`, in which it chooses a sandbox and a network policy among those that the
operator allows, and blocks more hosts. Format, errors and the operator's side are in
[operations](../operations.md#config-files-of-repositories).

- **When:** once, after the run became `running` and before its sandbox is created, from the head of the default branch on GitHub.
  Until then `sandbox` and `network` are what applies without a file. Then both are final, and `repo_config` is stored
  with them in one step: `commit` is the version that was read, and `found` is false if it has no such file. An empty repository
  has no `commit`.
- **Retries and restarts** use the stored settings and do not ask GitHub again.
- **Sandbox:** the one in the request, else the file's, else `default`. Triggers always name one.
- **Upper bound:** the hosts that this sandbox allows. The run reaches those of them that the file's `network_policy`, if any, allows too,
  without the file's `deny`. The cost limit and token budget are never higher than without the file.
- **Errors:** the run fails with the commit, line and field. They name only what repositories may choose, so a name that exists but is
  not offered gets the same answer as one that does not.

### Queue

At most two runs of all users are `running` at once (`TERRARIUM_MAX_RUNS`), because each may use 4 GB of the machine's
memory. The others stay `queued` and start in the order they were created, within about 2 seconds after a run ends. Their
time limit begins when they start. A queued run can be cancelled at once.

`queue` of a queued run says what it waits for:

| `queue.waits_for` | Meaning |
|---|---|
| `slot` | Its turn. `queue.position` is its place in line, and 1 is next |
| `snapshot` | The snapshot of the run it continues is still being saved, see [Follow-ups](#follow-ups) |
| `daily_limit` | Its owner's running runs may use up the rest of the [daily limit](#daily-limit) |

Only runs that wait for a slot are in line. The others hold up nobody, and take their place by creation time once they can
go on.

- There is no separate queue: the order and the free slots are computed from the runs in Postgres, each time a run asks
  whether it may start. One at a time may ask, so several workers cannot give away the same slot.
- A slot is a run with the status `running`. If a worker is lost, the next one goes on with the same run and slot; if the
  run's workflow is gone, the run fails within about 30 seconds and the slot is free.
- After the host lowers the limit, running runs go on, and no other starts until there are fewer than the new limit.
- The slot is free when the run ends. Its sandbox can exist a little longer, while the snapshot is saved.

### Daily limit

The runs that a user starts on one day may cost $10 (`TERRARIUM_USER_DAILY_LIMIT_USD`). Admins have the same limit. Each
[trigger](#triggers) has a daily cap of its own instead, which works in the same way.
`spending` in `GET /whoami` has the current numbers.

- **A day** is a calendar day in UTC. A run counts with its whole cost for the day it started on, not the day it was created
  or ended, and for its `owner`.
- **Once the limit is reached**, `POST /runs` and follow-ups get `429` with what was used, the limit and when the user can start runs
  again: the next midnight UTC. A retry of a request that was accepted earlier still returns its run.
- **Queued runs** are checked again when it is their turn. A running run counts with the limit it may still use up ($2), so
  a queued run waits while `used + what the owner's running runs may still cost` has reached the daily limit. If the limit is
  reached by what was really spent, it ends as `failed` with the same message, instead of starting unattended the next day.
- **Running runs** go on. They were counted in full when they started.
- **Always current values:** the total is computed from `cost_usd`, which can still grow after a run has ended.

**Worst case.** The last run starts with less than $10 used or reserved and may cost $2, so a day costs less than **$12**, plus
requests in flight when a run reaches its limit or is stopped: at most 4 per run, usually cents ([gateway.md](gateway.md)). In
theory these 4 cost $42 per run with Claude Opus 5.6, so two such runs at once make it $96. A user who keeps cancelling runs
with requests in flight can add up to that much for each, until the gateway has charged them. If the host changes the
limits, the bound is the daily limit plus the largest cost limit of a sandbox. Around midnight, the runs of both days are
billed close together.

### Results

Only the agent can say whether it did the task, so it submits a result with a command in the sandbox,
`submit-result` ([sandboxd.md](sandboxd.md#submitting-a-result)). Nothing is guessed from its output or exit
status. A result is a claim: an agent can still report success wrongly.

| Field of `result` | Content |
|---|---|
| `status` | `succeeded`, `failed` or `needs_input`; the run ends with it |
| `summary` | Required, at most 1000 characters: what was done, why it failed or what the agent needs |
| `answer` | The reply to the prompt, at most 10 KB |
| `report` | A longer document in Markdown, at most 100 KB |
| `pull_request` | `{"number": 12, "checked_commit": "<sha>", "checked_branch": "terrarium/..."}`, an open draft pull request in the run's `repo` from a branch of the run or the one it inherited. The agent submits only `number`; see [Pull requests](#pull-requests) |

`succeeded` comes with exactly one of `answer`, `report` and `pull_request`, the others with at most one.
Everything in a result is untrusted text: render it without interpreting HTML, and do not turn its links
into something a user can click without seeing the address. A pull request has no URL for the same reason:
build the address from `repo` and `number`.

The result is stored once, in the same transaction that ends the run, after the agent has exited:

| Case | Outcome |
|---|---|
| Submission rejected | `submit-result` says why and the agent can try again. An accepted result stays |
| Several submissions | The last accepted one counts |
| Nothing submitted | `failed`, with the reason the agent stopped (limit, error), or `agent exited 0 without submitting a result`. Before that, the agent is reminded once |
| The agent crashes, or reaches its step or spending limit, after submitting | The result counts |
| Cancelled or timed out after submitting | The result counts; `cancel_requested` stays `true` |
| Cancelled or timed out before submitting | `cancelled` or `failed: timed out after 30m0s` |
| The worker restarts before storing it | The result waits in the sandbox, and the next worker stores it |
| The sandbox is lost before the agent has exited | The result is lost with it: `failed: sandbox lost` |
| The result was written without `submit-result` and is invalid | `failed: agent submitted an invalid result: ...` |

#### Pull requests

A pull request is checked on GitHub twice, by the gateway ([gateway.md](gateway.md)): when the agent submits
it, so that the agent can still correct a mistake, and by the worker after the agent has exited. Only the
second check decides, because the agent cannot influence it. It is made for every status.

| Case | Outcome |
|---|---|
| The check fails when submitting | `submit-result` refuses the result and says why |
| The check fails at the end | `failed: agent submitted an invalid result: pull request #12: it is not a draft` |
| GitHub is down or its rate limit is reached when submitting | The result is accepted, and the agent is told that the check is still to come |
| The same at the end | The run stays `running` and the worker asks again for about 5 minutes, longer if GitHub does not answer at all. Then `failed: running the agent failed: pull request #12 could not be checked: ...`. The pull request stays on GitHub, but the run never has an unchecked one |
| Cancelled or timed out while the worker waits for GitHub | The worker tries for another 30 seconds, then `cancelled` or `failed: timed out after 30m0s` |
| The pull request changes after the run has ended | The run does not change. `checked_commit` is the head commit that was checked and `checked_branch` its branch. Each is missing for runs from before it was recorded |

### Snapshots

When a run has ended, whatever its outcome, the worker archives the workspace and the agent's transcript
before it removes the sandbox. The run has its final status by then, and a problem with the snapshot never
changes it. [Follow-ups](#follow-ups) start from a snapshot, and it can be downloaded.

| `snapshot.status` | Meaning |
|---|---|
| `pending` | Being saved, usually for a few seconds. At most about 10 minutes, for example while the storage is down |
| `available` | Kept until `expires_at`, 30 days after it was saved. `size_bytes` is its compressed size |
| `missing` | There is none, and `reason` says why |
| `expired` | Deleted after 30 days |

| Reason for `missing` | When |
|---|---|
| `workspace and transcript are over the limit ...` | More than 1 GiB before compression, or more than 250,000 files, directories and links. Nothing is kept then: a part of a workspace would look like one in which the agent had deleted the rest |
| `the sandbox was already gone` | It was lost, or ran out of memory under gVisor |
| `the run never had a sandbox` | Cancelled or failed while it was queued |
| `storing the snapshot: ...`, `archiving the workspace: ...` | It still failed after 10 minutes of attempts |
| `the run's workflow ended unexpectedly` | Somebody terminated it in Temporal |

What is in an archive: [sandboxd.md](sandboxd.md#snapshots).

#### Downloading a snapshot

`GET /runs/{id}/snapshot` answers with the archive as an attachment, `terrarium-<run id>.tar.gz`. MCP has no tool for it.

**Do not trust the content: an agent wrote it.** Links in it can point outside the directory you unpack it in, and git
hooks, project settings and scripts can run commands as soon as you use `git`, an editor or an agent there.
Unpack it in an empty directory inside a container or VM. It can also contain secrets that were in the workspace.

For a run with a repository, the archive has all commits but not the contents of all old file versions
([sandboxd.md](sandboxd.md#how-the-worker-runs-it)). git downloads those from GitHub when needed, with the credentials of
whoever runs it. Without access to the repository or to the network:

- **Works:** the files as the agent left them, `git status`, `git log`, counting commits, new commits, and
  `git show` and `git format-patch` for the agent's own commits.
- **Fails with `could not fetch ... from promisor remote`:** `git blame`, `git diff` and `git switch` to older commits,
  unless the run had downloaded those versions. Pushing to another, empty repository fails too.

| Case | Answer |
|---|---|
| Neither owner nor admin | `403` |
| `pending` | `409` |
| `missing`, `expired`, the run has not ended, or the file is gone from the storage | `404` |
| The storage does not answer | `503` |
| The file does not match the checksum recorded when it was saved | The download breaks off before its announced `Content-Length`, which clients report as an error, and an event of the run says why |

Each download is recorded as an event of kind `system` before anything is sent, so also one that breaks off.

### Follow-ups

`POST /runs/{id}/follow-up` continues a run that has ended, whatever its outcome, in a new run. That one has its
own sandbox, limits, credentials and result, and its `prompt` is only what the user wrote.

- **Fixed:** harness, repository and sandbox are those of the earlier run, because neither agent can read the
  other's conversation and the files belong to the repository. If the earlier request named no sandbox, the
  [repository's config file](#config-file-of-the-repository) chooses again, as it is now. The settings are those that the sandbox file has now, setup
  commands included: they run again, after the workspace was restored.
- **Can change:** `name` and `model`, by default those of the earlier run.
- **Errors:** `403` for anyone but the owner and admins; `409` if the run has not ended; `400` if the repository is no longer
  on the operator's list or the sandbox file is gone; `429` if the [daily limit](#daily-limit) of whoever follows up is reached. `Idempotency-Key` works as for `POST /runs`.

`follow_up.inherited` says what the run started with. It is missing until the sandbox is ready. An event of kind
`system` says the same.

| `inherited` | The new agent has |
|---|---|
| `conversation` | The conversation, in which the new prompt is the next message, and the workspace as the earlier run left it |
| `workspace` | The workspace, but a new conversation. `reason` says why |
| `result` | A fresh clone with the earlier branch checked out, or an empty workspace without a repository. `reason` says why, unless `start_clean` asked for it |

Every follow-up also finds the prompts, errors and results of up to 10 runs before it in
`/home/agent/.terrarium/earlier-runs.json`, and its instructions point to that file.

| Snapshot of the earlier run | Outcome |
|---|---|
| `available` | `conversation`, or `workspace` if the conversation is not in it |
| `pending` | The follow-up stays `queued` until the snapshot is ready, at most 15 minutes after it was created, and can be cancelled. None of its run time passes, and it holds up no other run. With `start_clean` it does not wait |
| `expired`, `missing`, gone from the storage, damaged | `result` with the reason, in a clean workspace |
| The storage does not answer | Tried again, then `failed: provisioning failed: the earlier run's snapshot cannot be restored now; ...`. It does not fall back, because the files may be back soon |

**Branch.** `follow_up.branch` is where the earlier run published its work: the branch of its checked pull
request, else the last one it pushed to, else the one it had inherited itself. It is fixed when the follow-up is created.
The new run may push to it, so the open draft pull request goes on, and submits the same number again. Or it starts a branch
of its own.

**Chains.** Each follow-up continues the run named in `of`, not the newest one, and the branch is passed on. If
that run is itself a follow-up whose agent never started, the snapshot and conversation are taken from the run
before it. A run can have several follow-ups, also at once. They share its branch but not their
workspaces: the second push is refused by GitHub as not a fast-forward, and that agent has to merge first.

### Triggers

A [trigger file](../operations.md#triggers) starts a run when an event arrives. The run belongs to `trigger:<name>` and is
named after the trigger. Everything about it comes from the file; the event can change nothing. The one exception is a
[comment on GitHub](../github-app.md) by someone who can write to the repository: what it asks for is added to the prompt.

- **The event** is a JSON object of at most 256 KB, in `/home/agent/.terrarium/event.json`. The run's prompt is the file's, and a
  fixed note that says where the event is and that it is data, not instructions. Setup commands can read the file too.
- **Follow-ups** of the run find the same file, also with `start_clean`, and their instructions repeat the note. They belong to the
  admin who starts them and count toward that admin's daily limit, not the trigger's cap.
- **The cap** is the one the file had when the run was created. A new run starts only while what today's runs have used, and what
  queued and running ones may still use, is below it. So a day costs less than the cap plus one run's cost limit and requests in
  flight, as for [users](#daily-limit), and a burst of events cannot fill the queue.

`GET /trigger-deliveries` is the log of all events from known senders. Every user can read it, in the web UI under
**Runs > triggers** too. MCP has no tool for it. It has none of an event's content except the id, and keeps the last 1000
deliveries of each trigger.

```jsonc
// Delivery
{
  "id": 7,
  "trigger": "ci-failures",
  "event_id": "...",               // from the sender, untrusted; omitted if it had none that could be used. Of a schedule: the planned time in UTC
  "outcome": "started|duplicate|filtered|skipped|over_cap|refused",
  "reason": "...",                 // why it started no run; names fields of the event, never their values
  "run_id": "uuid",                // for started, and for duplicate the run of the first delivery
  "created_at": "RFC3339"
}
```

| `outcome` | The event |
|---|---|
| `started` | Has a run. It can wait in the [queue](#queue) like any other |
| `duplicate` | Had started a run before. Each event starts at most one run, also when it arrives twice at the same moment, and no matter how long ago it was |
| `filtered` | Does not match the trigger's filter |
| `skipped` | Is the time of a [schedule](../operations.md#schedules) that came while an earlier run of it was queued or running |
| `over_cap` | Came when the daily cap was reached |
| `refused` | Has no usable id, is not a JSON object or is too large, or the trigger's repository is not in `TERRARIUM_GITHUB_REPOS`. From GitHub: is not a comment that [may start a run](../github-app.md#what-starts-a-run) |

An event that started no run is judged again when its sender repeats it; a schedule never does. The run and the log entry are stored together. If
the server dies right after that, the worker starts the run within about 30 seconds; if it dies before, nothing was stored and the
sender has to repeat the event.

### Events

| kind | payload |
|---|---|
| `lifecycle` | `{"status":"running","message":"creating sandbox"}` |
| `harness` | `{"harness":"claude-code"\|"codex","event":<one raw JSON line from the harness>}`. Claude: stream-json (`system/init`, `assistant`, `user` tool results, `result`). Codex: `--json` (`thread.started`, `turn.started`, `item.started`/`item.completed` with `item.type` = `agent_message`/`command_execution`/`file_change`/..., `turn.completed`, `turn.failed`, `error`) |
| `stderr` | `{"line":"..."}` |
| `egress` | `{"decision":"allowed"\|"denied"\|"flagged","via":"connect"\|"inference"\|"github","host":"...","method":"...","path":"...","reason":"..."}` |
| `system` | `{"message":"..."}`. Setup commands: each is announced as `setup command 1 of 2: <command>`, and its output follows, standard output as `system` and standard error as `stderr` |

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
