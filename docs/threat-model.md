# Terrarium threat model

Scope: the local prototype (one machine, Docker Compose) and the design for a real deployment.
Every control is marked **Demonstrated** (built and verified in this repo, with the check that
proves it) or **Design** (described, not built). See `docs/plan/local-prototype-plan.md` for the
architecture.

## 1. Assets and trust boundaries

| Asset | Where it lives | Who must never get it |
|---|---|---|
| Anthropic API key | Gateway container only (compose secret from the host keychain, `mise run credentials`) | Sandboxes, logs, the database |
| OpenAI API key (optional; Codex is experimental) | Same as above | Sandboxes, logs, the database |
| GitHub token, one fine-grained token for all users | Gateway container only (compose secret from the host keychain, `mise run credentials`) | Sandboxes, logs, the database |
| Session key (derives each run's gateway secret and sandboxd token, and user tokens) | Server and worker containers only (compose secret) | Sandboxes, gateway, database, Temporal |
| Snapshots of workspaces and transcripts | Storage service or S3 bucket, 30 days | Sandboxes, other engineers (planned: only the owner or an admin can download one) |
| Storage key (local only) | Worker and storage containers only (compose secret, generated) | Sandboxes, logs, the database |
| User API tokens | Derived from the server's session key (HMAC of the user name); the database stores sha256 only; the web UI keeps it in an encrypted httpOnly cookie | Browser JS, other engineers |
| Money on the API accounts | Upstream vendors | Runaway or hijacked agents |
| Engineer's code and repos | Sandbox workspace volume (deleted when the run ends) and its snapshot | Other runs, the internet |

```mermaid
flowchart LR
    subgraph untrusted[Untrusted: attacker-controlled]
        SB[Sandbox: agent, repo content, tool output, model output]
    end
    subgraph cp[Trusted control plane]
        GW[Gateway: real credentials]
        SRV[Server: API]
        WK[Worker: run workflows + Docker socket]
        PG[(Postgres)]
        T[Temporal]
    end
    ENG[Engineer device] -->|bearer token| SRV
    SB -->|placeholders only| GW
    SRV --> T
    WK --> T
    WK -->|sandboxd token| SB
    GW --> UP[Vendor APIs / allowlisted hosts]
```

**Core assumption:** everything inside a sandbox is attacker-controlled. Task text, repository
content, dependency code, tool output and model output are data, never authority. A
prompt-injected agent is equivalent to an attacker with a shell as uid 1000 in the sandbox.

## 2. What a compromised agent can reach

| Target | Reachable? | Why |
|---|---|---|
| Internet (arbitrary host) | No | `terrarium-sandbox` is an `internal` Docker network: no route, no external DNS. Only the gateway is reachable |
| Allowlisted hosts (package registries) | Yes, port 443 only | CONNECT proxy with per-run allowlist from the frozen spec |
| GitHub | The run's repository only, if the operator lists it: fetch, create and update branches named `terrarium/<run-id>/*`, open draft PRs from them | Gateway `/github/` route; GitHub is not on the CONNECT allowlist |
| Real API keys | No | The sandbox holds placeholders derived from a per-run secret; the gateway swaps them |
| Inference paid by the deployment's API keys | Yes, until the run ends or reaches its cost limit or token budget | The placeholder is a capability for the gateway; it works only while the run is `running` |
| Other runs' sandboxes | Network yes, control no | Shared network; sandboxd requires a per-sandbox token that agents never see |
| Other vendor APIs the keys can call (files, batches, stored responses, model lists) | No | Exact route allowlist: two Anthropic routes and one OpenAI route |
| Server API | No | The server is not on the sandbox network (verified from a live sandbox), and the API, including `/mcp`, also refuses every request from the pinned sandbox subnet |
| Worker | `/healthz` only | It joins the sandbox network to reach sandboxd and serves nothing else |
| Postgres, snapshot storage, web UI, Docker socket | No | Not on the sandbox network |
| Temporal API and UI | No | Not on the sandbox network, published on 127.0.0.1 only; the gateway's proxy refuses them (`403`, verified from a live sandbox). They have no authentication, so the network is the only control |
| Ports of the host, published container ports included, and the metadata address | No | The sandbox network is a macvlan network without a parent interface, so the host is not on it. The worker refuses to start on any other kind. Tested from sandboxes, plain and gVisor, on every pull request (`mise run test-isolation`) |
| Host filesystem | No | No host mounts; read-only root; home is a per-run volume |

## 3. Threats and controls

### 3.1 Prompt injection

An instruction hidden in a repo, issue text or web content makes the agent act for an attacker.
The platform relies on limiting what an injected agent can do. A regex tripwire in the gateway
flags naive payloads; it is not a boundary.

| Control | Status | Evidence |
|---|---|---|
| Nothing to steal in the sandbox (placeholders only) | Demonstrated | Real key searched for in a live Claude Code sandbox (`docker inspect`, process environments, home volume, root filesystem), all container logs and a full database dump: 0 matches |
| Default-deny egress | Demonstrated | Agent asked to `curl https://example.com`: CONNECT `403`, recorded as egress event `denied`; with `--noproxy`: DNS fails |
| Egress decisions visible to the engineer | Demonstrated | `GET /runs/{id}/events?kind=egress` (verified live). The web UI lists them per run. Codex's plugins and apps, which call chatgpt.com, are switched off so real attempts stand out |
| Per-run cost limit, token budget and step cap | Demonstrated (unit + integration tests, cost limit also live) | Gateway `429` after a limit; the worker stops the agent and the run is `failed`; Claude `--max-turns` |
| Agent cannot widen its own permissions | Demonstrated | Spec frozen at creation; gateway and worker read only the frozen spec |
| Injection tripwire on tool output | Demonstrated (unit + live) | Gateway scans new tool output in each inference request (`internal/gateway/guard.go`). Live, both harnesses: a `cat`-ed "ignore all previous instructions" file, including one split across lines, is recorded as egress event `flagged` (`monitor`, default) or refused with `403` and the agent fails (`block`); the dotfiles repo read end to end raised no flags. Regex only: paraphrase, other languages or encodings get through |
| Tool-level deny rules (e.g. WebFetch) | Demonstrated for Claude Code | `/etc/claude-code/managed-settings.json` in the image. Codex: `web_search = "disabled"` in its config |
| Agent output read by a local MCP client | Residual | `/mcp` labels it as untrusted in the tool descriptions, which an injected client can ignore. That client can then start runs with the user's token, each up to the run limits |
| Output review: agent changes land only on the run's own branches and as draft PRs | Demonstrated (tests + live) | §3.4 |
| A result cannot attack its readers | Demonstrated (tests + live) | The worker validates it again: 256 KB at most, known fields only, valid text without control characters. Anything else in its place, such as a pipe or a directory, fails the run. The web UI shows it as plain text and builds the pull request link from the run's repository and a number. MCP clients: see above |
| Task outcome is self-reported | Residual | The agent submits the status itself, and any process in the sandbox can write the result, so `succeeded` means "the agent claims success". Only a pull request is checked: the worker has the gateway ask GitHub whether it is an open draft from this run's branch, not whether it is any good. Egress denials remain visible either way |

### 3.2 Credential theft

| Vector | Control | Status |
|---|---|---|
| Read env / files in the sandbox | Placeholders only | Demonstrated |
| Use the placeholder elsewhere | Placeholder only works against the gateway, which is only reachable from the sandbox network, only while the run is running | Demonstrated (`403` for unknown and ended runs in gateway tests) |
| Make the gateway call other endpoints with the real key | Exact method+path allowlist, encoded paths rejected | Demonstrated (gateway tests) |
| Send own credentials, or pick the billed organization or project, through the gateway | Credential and account headers from the sandbox are dropped | Demonstrated (gateway tests) |
| Steal the sandboxd token to drive another sandbox | The token is derived from the session key and not stored. It is unset from sandboxd's env, `/proc/1/environ` unreadable, children don't inherit it | Demonstrated (sandboxd tests; isolation tests search a sandbox for it and try to open and trace `sandboxd`). Residual: visible to operators via `docker inspect` |
| Read real keys from logs | Gateway logs header names only | Demonstrated (log grep: 0 matches) |
| Read part of a key from an upstream error | The gateway replaces upstream `401` bodies; OpenAI's quotes part of the key | Demonstrated (gateway tests) |
| Log in as someone else | Login is by name only (no password); `POST /login` answers only for hosts in `TERRARIUM_LOGIN_ALLOWED_HOSTS` (default `localhost`) and the ports bind to 127.0.0.1 | **Residual.** Anyone with access to the machine can act as any user. Exposing the UI to other hosts needs real authentication first |
| Steal engineer API token from the browser | httpOnly encrypted cookie; pages never contain the token, the browser receives it only from `/api/token` when the user clicks a copy action | Demonstrated (UI e2e scanned all responses) |
| Take secrets out of a snapshot | Only the workspace and transcripts are archived. The worker overwrites the run's gateway secret and `sandboxd` token in them; both are useless once the run has ended | Demonstrated (isolation tests search a stored snapshot after the agent dumped its environment, with a control). **Residual:** copies that the agent encoded or compressed, for example in a git commit, and secrets of the user's own in the workspace |
| Compromise of the host or Docker socket | The worker holds the Docker socket (root-equivalent); the server does not | Accepted locally. Design: replace with a sandbox runtime API (Kata/Firecracker) with scoped credentials |

### 3.3 Exfiltration

| Channel | Control | Status |
|---|---|---|
| Arbitrary HTTPS | Default deny | Demonstrated |
| DNS tunnelling | No external DNS on the internal network | Demonstrated (`getent hosts example.com` fails in the sandbox) |
| `git push` to an attacker repo, gist | GitHub only via the gateway route: the run's repository only, and only if it is on the operator's list; pushes only to `terrarium/<run-id>/*`; no deletes or tags; only draft PRs | Demonstrated (live drill: fetch of another repo `403`, recorded as an egress event; gateway tests) |
| Pushes to existing branches | Refused, unless the run created the branch | Demonstrated (tests + live). Branch protection is still recommended: it also holds if the gateway has a bug or the token leaks |
| Access through the shared GitHub token | Repository list of the operator (`TERRARIUM_GITHUB_REPOS`), empty by default, checked when a run is created and on every request | Demonstrated (tests + live). **Residual risk.** Every user can have agents read and change every listed repository, whatever access they have on GitHub, and can read the runs of others. GitHub shows the token's owner as the author |
| CI of the repository | The token must not have the *Workflows* permission, so GitHub refuses pushes that change workflows | **Residual risk.** Terrarium does not check the token's permissions. Existing workflows for pushes and pull requests run the agent's code, with whatever secrets they have |
| Pushed content on the run's branches / PR | Visible to everyone who can read the repository; never merged automatically | **Residual risk.** A prompt-injected agent can publish workspace data to a branch or PR body |
| Allowed hosts: `npm publish` | Allowlist by host only today | **Residual risk.** Design: package registries through a read-only mirror |
| The model API itself (data in prompts) | Cannot be closed; inference is the product | Residual, documented. Data reaching the vendor is what the engineer already accepts by using the agent |
| Server-side tools of the model APIs (web search or fetch, remote MCP servers) | The gateway forwards only requests whose tools all run in the sandbox | Demonstrated (gateway tests) |
| Images and documents given to the model by URL | The vendor fetches them; the gateway does not check for them | **Residual risk.** An agent that calls the gateway directly can have the vendor contact a host outside the egress allowlist |
| Covert channels via request timing / sizes to allowed hosts | – | Out of scope |

### 3.4 Untrusted dependencies and insecure agent-written code

| Risk | Control | Status |
|---|---|---|
| `npm install` / `pip install` runs attacker code | It runs inside the same sandbox boundary: non-root, no capabilities, read-only root, no host mounts, egress allowlist | Demonstrated (isolation tests, from inside the sandbox) |
| Typosquatted or malicious package | Design: internal registry mirror with allowlisted packages, lockfile-only installs | Design |
| Container escape via kernel bug | gVisor by default: the sandbox talks to its userspace kernel, not to the host's. The worker refuses to start if Docker's `runsc` is missing or does not identify itself as gVisor. Plain containers need `TERRARIUM_SANDBOX_RUNTIME=unsafe-runc`, which only the operator can set; each run records its runtime and the web UI marks unsafe ones. On macOS the stack runs in a VM that sees no files of the Mac | Demonstrated (live, `docs/drills.md`). Residual: gVisor is not a hardware boundary, an escape into the macOS VM reaches services on the Mac's 127.0.0.1, and with the unsafe setting the kernel is shared. Design: Kata/Firecracker microVM per sandbox in the real setup |
| A sandbox sends a hostile archive | The worker unpacks nothing. It refuses absolute and `..` paths, hard links, devices and everything outside the three directories, and looks at the claimed size before reading, so a sparse file or millions of entries end it at once. Limits: 1 GiB, 250,000 entries | Demonstrated (tests; sparse file and many files also live) |
| A restored snapshot writes outside the workspace | It is unpacked inside the new sandbox, as its user, and each directory is opened so that no path or link leads out. The checksum is checked first | Demonstrated (tests and isolation tests) |
| A restored snapshot carries on an attack | Settings, hooks and shell profiles are not in it, but the code, git hooks and the conversation itself are | **Residual risk** for follow-up runs, which do not exist yet |
| Agent-written code with vulnerabilities or backdoors | The gateway refuses merging, approving, marking a PR as ready and pushes to other branches; agents have no push credentials | Demonstrated (tests + live). Recommended on GitHub: branch protection with required review and CI. Design: SAST on agent PRs |
| Fork bomb | Forks fail at the preset's `pids`, by cgroup limit in plain containers and by per-user limit under gVisor. `sandboxd` reserves its threads at startup, so it survives | Demonstrated (isolation tests and live, `docs/drills.md`). Residual: the agent itself may abort, which fails the run, and under gVisor running out of memory ends the whole sandbox |

### 3.5 Runaway spend

Every request is billed to the deployment's API keys. The gateway estimates cost from list prices;
the vendor's invoice is authoritative. There is no limit per user or day yet, so also set a monthly
spend limit in the vendor's console.

| Control | Status |
|---|---|
| Cost limit ($2) and token budget per run, enforced at the gateway (all inference passes through it). Overshoot: at most 4 requests (`docs/contracts/gateway.md`) | Demonstrated (tests + live) |
| Requests whose cost is not known are refused: unpriced models, server-side tools, other service tiers | Demonstrated (tests; unpriced model also live) |
| Usage of requests in flight when the gateway restarts | **Residual risk.** It is lost, at most 4 requests per run and restart |
| Max agent steps (`--max-turns`) | Demonstrated |
| Time limit per run (30 minutes), enforced by its workflow | Demonstrated (tests + live) |
| Limit on runs at once | Design. **Nothing limits it today** |
| Tokens and estimated cost per run visible in the API | Demonstrated |
| Cost limit per engineer, alerts | Design |

## 4. Permission modes

Both harnesses run with their own permission prompts disabled (`--permission-mode
bypassPermissions`, `--dangerously-bypass-approvals-and-sandbox`). Rationale: an unattended remote
run has nobody to approve prompts, and the in-tool sandboxes are weaker than the container
boundary (Codex's bubblewrap cannot even start in an unprivileged container). The container,
network and credential boundaries are the security controls; tool permissions are only defence in
depth (managed-settings deny rules). Claude Code refuses bypass mode as root, so the agent runs as
uid 1000.

## 5. Residual risks (accepted for the prototype)

1. The worker holds the Docker socket (root-equivalent on the host).
2. Sandboxes share one network; isolation between them relies on the sandboxd token.
3. With `TERRARIUM_SANDBOX_RUNTIME=unsafe-runc`, the only option on Docker Desktop, sandboxes share the
   kernel of the host or of Docker's VM.
4. Allowlisted hosts can receive exfiltrated data.
5. All engineers share one API key per vendor; a gateway compromise exposes both keys.
6. No TLS between components on the local machine; the web UI is plain HTTP on localhost.
7. The per-run home volume has no disk quota (Docker Desktop volumes do not support size
   limits); one agent can fill the Docker VM disk. Real setup: XFS project quotas or a sized
   block volume per sandbox.
8. The sandboxd token is visible to operators via `docker inspect` (not to agents).
9. All users share one GitHub token. The gateway narrows each run to one repository and branch prefix, but a
   gateway compromise exposes the token with all its repositories. A classic token or a `gh` login's token
   still works if it was stored earlier, and reaches far more. Planned: a GitHub App.
10. A run can use up the token's GitHub rate limit, which then delays the pull request checks of other runs.
11. Login has no password; anyone who can reach the UI on an allowed host can act as any user
    (localhost only by default).
12. Snapshots are not encrypted by Terrarium. Locally, whoever can read Docker's volumes can read them, as with
    the database. There is no limit on their total size: each is at most 1 GiB, and a full disk makes new ones
    `missing`, but it can also stop Postgres on the same disk.
13. Temporal has no authentication; anyone on the machine can start, read or end workflows. They hold run ids and outcomes, not prompts
    or output. If a run's workflow is terminated, the run fails and its sandbox is removed.
