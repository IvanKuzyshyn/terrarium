# Terrarium

## About

Terrarium is a learning example for understanding how to build a remote coding-agent platform.
Its purpose is to make the essential building blocks and their trade-offs concrete:

- **Isolated sandboxes:** run agents in disposable Docker environments with controlled network access.
- **Agentic gateway:** keep real credentials outside sandboxes while managing access to model providers
  and allowed external services.
- **Sandbox lifecycle management:** provision and monitor runs, recover from failures, enforce
  timeouts, and clean up resources.
- **Multi-harness support:** run Claude Code and Codex (experimental) through a shared platform with
  harness-specific adapters.
- **Run orchestration:** execute each agent run as a durable Temporal workflow, started and followed
  through an HTTP API.

> **For learning and demos only—not for production deployment.** This project deliberately makes
> trade-offs to stay understandable and simple to run on a local machine. Use it to explore the
> design, not as a production-ready platform.

The research behind this project was influenced by
[OpenSandbox](https://github.com/opensandbox-group/OpenSandbox),
[Google AX](https://github.com/google/ax), and [Omnigent](https://github.com/omnigent-ai/omnigent).

## Architecture

A single-machine prototype of an internal platform for remote coding agents. An engineer starts a
**run**: one prompt for Claude Code or Codex (experimental) in a fresh, disposable Docker sandbox. They
follow its live stream and can cancel it. The sandbox is removed when the run ends, and
a snapshot of its workspace and conversation is kept for 30 days. A **follow-up** continues from there in a new run. Runs are billed to
your own API key, and the real credentials never enter a sandbox.

- Design: `docs/decisions/0001-run-first-platform.md` (the earlier plan is in `docs/plan/`)
- Threat model (demonstrated vs design-only controls): `docs/threat-model.md`
- Contracts: `docs/contracts/` (API, MCP, sandboxd, gateway)
- Running it on AWS: [docs/aws.md](docs/aws.md)

```mermaid
flowchart LR
    E[Engineer: web UI or curl] --> API[server: HTTP API]
    API --> PG[(Postgres)]
    API -->|start, cancel| T[Temporal] --> PG
    WK[worker: run workflows] --> T
    WK -->|events, outcome| PG
    WK -->|workspace snapshots| S3[(storage: S3 or VersityGW)]
    WK -->|Docker API, sandboxd| SB[sandboxes on internal network]
    SB -->|placeholders| GW[gateway: real keys, CONNECT allowlist]
    GW --> V[Anthropic / OpenAI / allowlisted hosts]
```

## Prerequisites

**Install yourself** (everything else comes from mise):

- macOS (credentials are kept in the macOS keychain)
- [Lima](https://lima-vm.io) 2.3 or newer (`brew install lima`), for the Linux VM that runs the stack
- The `docker` command with its Compose and Buildx plugins. [Docker
  Desktop](https://www.docker.com/products/docker-desktop/) includes them
- [mise](https://mise.jdx.dev) (`brew install mise`)

Then, in the repository, let mise install the pinned tools (Go, Node, jq and yq):

```bash
mise trust && mise install
```

**Credentials.** An Anthropic API key is enough; the rest is optional.

| Credential | Enables | Without it |
|---|---|---|
| [Anthropic API key](https://platform.claude.com/settings/keys) | Runs with `"harness": "claude-code"` | Those runs fail with an error naming the missing key |
| [OpenAI API key](https://platform.openai.com/api-keys), optional | Runs with `"harness": "codex"` | Same, for Codex runs |
| [GitHub fine-grained token](https://github.com/settings/personal-access-tokens/new), optional; see [GitHub](#github) | Agents pushing branches and opening draft PRs; private repositories | Public repositories still clone; pushes and PRs are refused |

Every request is billed to these keys. A run stops at $2 or 30 minutes by default, and each user can
spend $10 a day (see [Limits](#limits)). Also set a monthly spend limit in the vendor's console.

**Codex is experimental.** It is covered by tests against a fake OpenAI API, but has not been run with
a real key.

## Setup (once)

```bash
mise run credentials
```

Pick what you have and paste each key. They go to the macOS keychain, and from there only to the
gateway. After changing one, run `mise run up` again.

**Sandbox runtime.** Sandboxes run under [gVisor](https://gvisor.dev), which keeps agents away from the
host's kernel. The worker refuses to start without it. Docker Desktop has no gVisor, so on macOS create a
Linux VM that has it:

```bash
mise run vm-create
```

This downloads about 1 GB the first time and then takes under a minute. It writes `DOCKER_HOST` to
`mise.local.toml`, so only this checkout uses the VM; your Docker context does not change. The stack's
ports open on the Mac's 127.0.0.1 only, and the VM sees no files of the Mac.

- **After restarting the Mac**, run `mise run vm-create` again to start the existing VM, then
  `mise run up`. `limactl stop terrarium` stops the VM and keeps the data.
- **Memory:** the VM has 4 CPUs and 8 GB, and holds on to all 8 GB until it stops. The idle stack needs
  about 1.3 GB and each run may use up to 4 GB, so for two heavy runs at once, the default limit, give it more: stop it,
  then `limactl edit --memory 12 terrarium`.
- **Disk:** about 10 GB after the first `mise run up`, growing to at most 40 GB, plus 1 GB for the download.
- **Removing it:** `mise run vm-delete` asks first, because it also deletes the database: all users, runs
  and their history.
- **If you used Docker Desktop before**, run `mise run down` before `vm-create`, or the ports clash, and
  delete `TERRARIUM_SANDBOX_RUNTIME` from `mise.local.toml`. Existing users and runs are not moved.

To use plain containers on Docker Desktop instead, accept the weaker isolation once:

```bash
mise set --file mise.local.toml TERRARIUM_SANDBOX_RUNTIME=unsafe-runc
```

On Docker Desktop an escape from a plain container ends in Docker's VM, next to all your other
containers; on Linux it ends on the host. The web UI marks every run that used a plain container.

On Linux no VM is needed: [install gVisor](https://gvisor.dev/docs/user_guide/install/), run
`sudo runsc install` and restart Docker.

### GitHub

Runs can use only the repositories you list, public ones included. The list is empty at first, so set it
before you try the examples below and in the web UI:

```bash
mise set --file mise.local.toml TERRARIUM_GITHUB_REPOS=octocat/Hello-World,expressjs/cors
```

Separate them with commas, and run `mise run up` after a change. Without a GitHub token this is all you need
to clone public repositories.

To let agents push and open draft pull requests, create a fine-grained token and store it with
`mise run credentials`:

- **Repository access:** only the repositories on your list that agents should change.
- **Permissions:** *Contents* and *Pull requests*, both read and write. GitHub adds *Metadata*, read-only.
  Nothing else, above all not *Workflows*: with it, an agent could push a workflow that runs with the
  repository's secrets.
- **All users act through this one token.** Every user of this deployment can have agents read and change
  these repositories, whatever access they have themselves, and GitHub shows the token's owner as the
  author of every pull request. A separate GitHub account for it makes this visible.

A run can push only to new branches of its own, `terrarium/<run-id>/...`, and open only draft pull requests
from them. It cannot merge, approve or change a pull request. Still protect important branches on GitHub:
this keeps them safe if the gateway has a bug or the token leaks. Workflows that start on a push or a pull
request also run for the agent's code, so check what they can access. Private repositories need a GitHub
plan that has draft pull requests.

If you stored your `gh` login's token with an earlier version, replace it: it reaches all your repositories.

## Run

```bash
mise run up
```

This builds the images, applies migrations and starts Postgres, Temporal, the snapshot storage, the
server, the gateway, the worker and the web UI. `mise run down` stops everything and keeps the data; `mise tasks` lists
the other commands.

The first time, create an admin. This prints the password once:

```bash
mise run users add --admin alice
```

- Web UI: http://127.0.0.1:3000. Start, watch and cancel runs. **Account**, in the user menu (top right), has
  your password and your API tokens.
- API: http://127.0.0.1:8080 (`Authorization: Bearer <token>`), see `docs/contracts/api.md`.
  Interactive docs: http://127.0.0.1:8080/docs (also **API** in the web UI's top bar); spec at
  `/openapi.yaml`. MCP clients: `docs/contracts/mcp.md`.
- Temporal UI: http://127.0.0.1:8233; its API is on `127.0.0.1:7233`. Neither has a login. A
  run's workflow has the run's id.
- Never publish the ports on a public interface: there is no HTTPS, so passwords and tokens would be
  readable on the way.

### Users

There is no sign-up and no default password. Whoever can use Docker on the machine manages the users:

```bash
mise run users add bob              # prints the password once
mise run users reset-password bob   # the same, and ends bob's web sessions
mise run users disable bob          # ends bob's web sessions and deletes bob's API tokens
mise run users enable bob
mise run users list
```

If an account may be compromised, disable it, enable it and reset the password: a reset alone leaves API
tokens working.

Every user can see every run. Only the user who started a run and admins can cancel it, follow up on it or download its
snapshot. A follow-up belongs to whoever starts it: an admin who continues someone else's run pays for it from their own
daily limit. An admin cannot manage users in the web UI or the API.

### Limits

| Setting | Default | Limits |
|---|---|---|
| `TERRARIUM_MAX_RUNS` | 2 | Runs at work at once, of all users. Others wait in a queue and start in order. Each may use 4 GB of memory |
| `TERRARIUM_USER_DAILY_LIMIT_USD` | 10 | What the runs that a user starts on one day (UTC) may cost. Then the user cannot start more until midnight UTC, and the user's queued runs fail |
| `limits` in `platform/config/presets.yaml` | $2, 30 minutes | Each run |

Set the first two in `mise.local.toml`, as `TERRARIUM_GITHUB_REPOS` above, and run `mise run up` after a change. Admins have
the same daily limit. It can be exceeded by one run's cost limit and a few requests; the
[contract](docs/contracts/api.md#daily-limit) has the worst case.

**Upgrading from a version without passwords:** `mise run up` ends every login and API token from before. Nobody
can log in until you run `mise run users add <name>` for them, with `--admin` for yourself; `up` lists the
names. They keep their runs. Then create new API tokens for your MCP clients and scripts.

**Another host name.** Login works only on `localhost` and the loopback addresses. To reach the web UI by another
name, for example over a private network, add it to the comma-separated `TERRARIUM_LOGIN_ALLOWED_HOSTS`. The
list keeps a malicious website that points its own name at 127.0.0.1 (DNS rebinding) from trying
passwords through your browser.

Temporal keeps its state in two databases, `temporal` and `temporal_visibility`, on the same
Postgres server. `mise run up` creates and upgrades them, also on an existing volume. To put them on
another server, set `TERRARIUM_TEMPORAL_DB_HOST`, `_PORT`, `_USER` and `_PASSWORD`; the user must be
allowed to create databases.

The owner of a run and admins can download its snapshot in the web UI, under **Details**, or from
`GET /runs/<id>/snapshot`. **Do not trust what is in it:** an agent wrote it, links in it can point outside the directory
you unpack it in, and git hooks, project settings and scripts can run commands. Unpack it in an empty directory
inside a container or VM.

Snapshots of ended runs go to `storage`, a local S3-compatible service
([VersityGW](https://github.com/versity/versitygw)) without a published port. Each can take up to 1 GiB for 30
days. If it is down, runs work as usual and only their snapshots are missing. The server reads them for downloads through `storage-read`, a second, read-only
service on the same files with its own key. To use Amazon S3 instead, set
`TERRARIUM_SNAPSHOT_ENDPOINT` to an empty value, and `TERRARIUM_SNAPSHOT_BUCKET` and
`TERRARIUM_SNAPSHOT_REGION`; the credentials then come from the instance's role. The server only needs
`s3:GetObject`; the worker also writes, lists and deletes. Never share a bucket between two
deployments: each deletes the snapshots it does not know.

## Try it

```bash
TOKEN=trm_...   # create one in the web UI, under Account
RUN=$(curl -s -XPOST localhost:8080/runs -H "Authorization: Bearer $TOKEN" -d '{
  "name": "first run", "harness": "claude-code", "repo": "octocat/Hello-World",
  "prompt": "What is in this repository?"}' | jq -r .id)
# Live events until the run ends, then its status and result.
curl -sN localhost:8080/runs/$RUN/events -H "Authorization: Bearer $TOKEN" -H 'Accept: text/event-stream'
curl -s localhost:8080/runs/$RUN -H "Authorization: Bearer $TOKEN" | jq
```

The agent submits a result: `succeeded`, `failed` or `needs_input`, a summary, and an answer, a report or a
draft pull request, which is checked on GitHub. A run without one is `failed`. `POST /runs/$RUN/cancel` stops a run. To answer a
run that needs input, or to ask for more, follow up on it with `POST /runs/$RUN/follow-up` and a `prompt`: the agent goes on
in the same conversation, workspace and branch, or with `"start_clean": true` in a clean workspace. Presets (`platform/config/presets.yaml`) set the limits and the hosts
a sandbox may reach; run `mise run up` after changing them.

With `"preset": "browser"` the agent can test web pages in a headless Chromium, for example with Playwright. It
downloads the browser first, which takes up to a minute; see
[A headless browser](docs/contracts/sandboxd.md#a-headless-browser).

## Tests

```bash
mise run test
```

This starts Postgres, runs `go vet` and `go test` in `platform/`, and lints and typechecks the web
UI. The Go suite covers the run workflow (crash and reattach, cancel, timeout, spending limits, results, lost sandbox,
orphan cleanup, lost start or cancel), snapshots (hostile archives, limits, secrets, expiry), follow-ups (fallbacks, branches, chains), the gateway (key swap, route allowlist, budget, usage
accounting, CONNECT allowlist, GitHub repository, branch and pull request checks), sandboxd and the API (auth,
authorization, snapshot downloads, idempotency, daily limit, SSE), and the queue with concurrent workers. It needs Postgres but no Temporal server.

```bash
mise run test-isolation
```

This attacks real sandboxes of the running stack, under gVisor and in plain containers: container
hardening, connections to the host, the cloud metadata address, the stack's services and the internet, the
egress proxy, the `sandboxd` token, the process limit, a clone with its history, a test in a headless browser, and saving and restoring a snapshot. Nothing is skipped, so it fails where gVisor is
missing (Docker Desktop) or `octocat/Hello-World` is not in `TERRARIUM_GITHUB_REPOS`. It takes about two minutes. Meanwhile the worker is stopped, so runs wait, and the host
listens on ports 18080 and 18081. Its own runs stay in the list as `isolation test`. CI runs it on every pull
request.

## What was built vs reused

| Built | Reused |
|---|---|
| Go control plane: API, run workflow, Docker provider, harness adapters (`platform/internal/`) | Claude Code, Codex CLI, yq, jq in the sandbox image (pinned) |
| Credential-swapping gateway + CONNECT allowlist proxy (`platform/internal/gateway`) | Docker Engine, Postgres, Temporal, VersityGW, Docker Compose |
| `sandboxd` in-sandbox exec daemon (`platform/cmd/sandboxd`) | Next.js, pgx, Go stdlib HTTP |
| Web UI (`web/`) | |

## Layout

| Path | Contents |
|---|---|
| `mise.toml` | Required tools (pinned) and every developer command: `mise tasks` |
| `platform/` | Go module: API server, gateway, worker, sandboxd, credentials CLI (`cmd/`, `internal/`), runtime config (`config/`: presets, prices), sandbox image (`images/agent`) and a Go-only `Makefile` |
| `web/` | Next.js web UI |
| `deploy/` | `compose.yaml`, the control-plane `Dockerfile` and the macOS VM (`lima.yaml`) |
| `docs/` | Contracts, plan, threat model, drills |
