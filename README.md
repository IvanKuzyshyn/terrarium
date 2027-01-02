# Terrarium

Terrarium runs coding agents in disposable sandboxes on your own machine. You start a **run**: one prompt
for Claude Code or Codex (experimental) in a fresh Docker container. You follow it live, can cancel it, and get a result: an
answer, a report or a draft pull request. The sandbox is then removed.

- **Isolated:** sandboxes run under [gVisor](https://gvisor.dev) and reach only a few allowed hosts, such as package
  registries.
- **No real credentials inside:** a gateway holds your API keys and GitHub token and checks every request.
- **Limited:** each run stops at $2 or 30 minutes, and each user can spend $10 a day, by default.
- **Durable:** every run is a Temporal workflow that survives crashes and restarts.
- **Continuable:** a snapshot of the workspace and conversation is kept for 30 days, and a **follow-up** goes on
  from there in a new run.
- **Three ways in:** a web UI, an HTTP API, and MCP tools for other agents.

> **For learning and demos only, not for production.** Terrarium shows how to build a platform for remote
> coding agents. It makes trade-offs to stay understandable and simple to run on one machine.

## Quick start

You need a Mac with:

- an [Anthropic API key](https://platform.claude.com/settings/keys). **Every run is billed to it**, so also set a
  monthly spend limit in the vendor's console
- [Lima](https://lima-vm.io) 2.3 or newer, for the Linux VM that runs everything, and [mise](https://mise.jdx.dev), for
  the other tools and all commands: `brew install lima mise`
- the `docker` command with its Compose and Buildx plugins, for example from [Docker
  Desktop](https://www.docker.com/products/docker-desktop/)
- 8 GB of free memory and about 11 GB of free disk for the VM

For Docker Desktop without the VM, or Linux, see [Sandbox runtime](docs/operations.md#sandbox-runtime) first.

**1. Get the code and the pinned tools** (Go, Node and some smaller ones):

```bash
git clone https://github.com/IvanKuzyshyn/terrarium.git
cd terrarium
mise trust && mise install
```

**2. Store the API key** in the macOS keychain. The menu also preselects GitHub: switch that off with the space bar, it
is optional.

```bash
mise run credentials
```

**3. Create the VM.** This downloads about 1 GB the first time.

```bash
mise run vm-create
```

**4. List the GitHub repositories that runs may use.** None are allowed until you do. These two are public and enough for the
examples:

```bash
mise set --file mise.local.toml TERRARIUM_GITHUB_REPOS=octocat/Hello-World,expressjs/cors
```

**5. Start Terrarium and create your user.** The first start builds the images and takes a few minutes. The second command prints
your password, once.

```bash
mise run up
mise run users add --admin alice
```

**6. Start a run.** Log in at http://127.0.0.1:3000, choose **Start a run**, and enter a name, a prompt such as `What is in this
repository?` and the repository `octocat/Hello-World`. The page then shows what the agent does and, at the
end, its result.

`mise run down` stops everything and keeps the data, and `mise run up` starts it again. After restarting the Mac, run `mise run vm-create`
first: it starts the existing VM.

## Next steps

- **More examples:** the **Examples** page of the web UI has scripts for tests, blocked network access, prompt
  injection, pull requests and more.
- **Let agents open draft pull requests:** [GitHub](docs/operations.md#github).
- **Add users, or change limits:** [Users](docs/operations.md#users) and [Limits](docs/operations.md#limits).
- **Define your own sandboxes**, with setup commands, limits and allowed hosts: [Sandboxes and network
  policies](docs/operations.md#sandboxes-and-network-policies).
- **Let repositories choose** among your sandboxes and block hosts: [Config files of
  repositories](docs/operations.md#config-files-of-repositories).
- **Start runs from events**, such as a failed CI job: [Triggers](docs/operations.md#triggers) and
  [webhooks](docs/operations.md#webhooks).
- **Start runs by mentioning a bot on GitHub**, in a comment on an issue or pull request: [Starting runs from
  GitHub](docs/github-app.md).
- **Start runs on a schedule:** [Schedules](docs/operations.md#schedules).
- **Use it from Claude Code, Codex or another MCP client:** [Client setup](docs/contracts/mcp.md#client-setup).
- **API docs to try out in the browser:** http://127.0.0.1:8080/docs, or **API** in the web UI.

Or start a run with the API. Create a token in the web UI under **Account** (user menu, top right), and put it in the first
line:

```bash
TOKEN=trm_...
RUN=$(curl -s -XPOST localhost:8080/runs -H "Authorization: Bearer $TOKEN" -d '{
  "name": "first run", "harness": "claude-code", "repo": "octocat/Hello-World",
  "prompt": "What is in this repository?"}' | jq -r .id)
```

Show its events live until it ends, then its status and result:

```bash
curl -sN localhost:8080/runs/$RUN/events -H "Authorization: Bearer $TOKEN" -H 'Accept: text/event-stream'
curl -s localhost:8080/runs/$RUN -H "Authorization: Bearer $TOKEN" | jq
```

`POST /runs/$RUN/cancel` stops a run. `POST /runs/$RUN/follow-up` with a `prompt` continues an ended one, for example to
answer a run that ended as `needs_input`.

## Security and cost

- **Never publish the ports on a public interface.** There is no HTTPS, so passwords and tokens would be readable on
  the way. Temporal's UI and API have no login at all. All ports are on 127.0.0.1 only.
- **Everything an agent produces is untrusted**, downloaded snapshots above all: see
  [Snapshots](docs/operations.md#snapshots).
- **Every user can see every run**, and all users act through the same API keys and GitHub token or App.
- **A day can cost more than the daily limit**, by one run's cost limit and a few requests: see [Daily
  limit](docs/contracts/api.md#daily-limit).
- gVisor is not a hardware boundary. What is protected, how it was tested and which risks remain: [threat
  model](docs/threat-model.md).

## Architecture

```mermaid
flowchart LR
    E[Engineer: web UI, curl or MCP client] --> API[server: HTTP API and MCP]
    API --> PG[(Postgres)]
    API -->|start, cancel| T[Temporal] --> PG
    X[CI, GitHub and other senders] -->|signature or token| WH[webhook listener] --> PG
    WH -->|start| T
    API -->|snapshot downloads| S3
    WK[worker: run workflows] --> T
    WK -->|events, outcome| PG
    WK -->|workspace snapshots| S3[(storage: S3 or VersityGW)]
    WK -->|Docker API, sandboxd| SB[sandboxes on internal network]
    SB -->|placeholders| GW[gateway: real keys, CONNECT allowlist]
    GW --> V[Anthropic / OpenAI / GitHub / allowlisted hosts]
```

| Built | Reused |
|---|---|
| Go control plane: API, run workflow, Docker provider, harness adapters (`platform/internal/`) | Claude Code, Codex CLI, yq, jq in the sandbox image (pinned) |
| Credential-swapping gateway and CONNECT allowlist proxy (`platform/internal/gateway`) | Docker Engine, gVisor, Postgres, Temporal, VersityGW, Docker Compose |
| `sandboxd` in-sandbox exec daemon (`platform/cmd/sandboxd`) | Next.js, pgx, Go stdlib HTTP |
| Web UI (`web/`) | |

The research behind this project was influenced by
[OpenSandbox](https://github.com/opensandbox-group/OpenSandbox),
[Google AX](https://github.com/google/ax), and [Omnigent](https://github.com/omnigent-ai/omnigent).

## Documentation

| Document | Contents |
|---|---|
| [Operations](docs/operations.md) | Credentials, VM, GitHub, users, limits, snapshots, upgrades, all settings |
| [AWS](docs/aws.md) | Running it on one EC2 instance; not verified yet |
| [Development](docs/development.md) | Repository layout, tests |
| [API](docs/contracts/api.md), [MCP](docs/contracts/mcp.md) | What clients can do, and how runs, results and follow-ups behave |
| [Gateway](docs/contracts/gateway.md), [sandboxd](docs/contracts/sandboxd.md) | Internal contracts: credentials and network access, the sandbox |
| [Threat model](docs/threat-model.md), [drills](docs/drills.md) | Controls and remaining risks, and how they were tested |
| [Decision record](docs/decisions/0001-run-first-platform.md) | Why it is built this way, and what is planned |
| [Research](docs/research/) | Comparison with other sandbox platforms, October 2026 |
