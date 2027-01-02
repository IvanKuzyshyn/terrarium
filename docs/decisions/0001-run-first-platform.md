# 0001: Run-first platform on Temporal and gVisor

Date: 2027-01-01. Status: accepted, being implemented.

## Context

Terrarium started as a single-machine prototype: long-lived sessions, personal subscription logins
and plain Docker containers. The next version should be something people can self-host for real,
locally or on AWS, with the local setup able to verify most of what runs in the cloud. AWS spend is
capped at $50-60 a month, excluding model usage.

## Decisions

| Area | Decision |
|---|---|
| Unit of work | A **run**: fresh sandbox, one agent, one validated result (answer, report or draft PR). Follow-ups are new runs |
| Orchestration | Self-hosted Temporal replaces the Postgres supervisor |
| Sandboxes | Our Docker provider with gVisor by default. Plain containers need an explicit "unsafe" setting |
| Continuity | A follow-up inherits the result, branch, transcript and a file-level workspace snapshot, kept 30 days |
| Model access | API keys, one set per deployment, held only by the gateway |
| GitHub | Fine-grained token plus a repository allowlist. A GitHub App comes with triggers |
| Configuration | Strict YAML files for sandboxes, network policies and triggers; unknown keys are errors |
| Network access | Closed by default, allowed by host on port 443. Policies combine with `extends`, `allow` and `deny` |
| Triggers | Generic webhook and schedules first, then GitHub |
| Authentication | Pluggable interface. Login/password first, then OpenID Connect |
| Authorization | Separate interface. Everyone can view runs; only the owner or an admin can act on them |
| Default limits | 30 minutes and $2 per run, $10 per user per day, two runs at once |
| Agents | Claude Code. Codex stays, marked experimental until tested with a real API key |
| AWS | One on-demand `t4g.xlarge` in `eu-north-1`, reached through an SSM tunnel |

This is a clean break: the session API, supervisor and existing local data are dropped. The gateway,
`sandboxd` and the web UI shell stay.

## Configuration, network policies and triggers

The host describes the deployment in YAML files, one per sandbox, network policy or trigger. The
format borrows ideas from [Warp Factories](https://docs.warp.dev/factories/factory-as-code/), but
does not follow its Open Factory Spec, which is weeks old and much broader than we need.

- **Network policies.** No policy means no access. `deny` always wins over `allow`. Terrarium ships
  versioned policies for common package registries. Method and path rules would need TLS
  interception, so they are left out, but the format must leave room for them.
- **Repository config.** A repository can carry its own file, which only chooses among options the
  host allows and can narrow access, never widen it. The platform reads it from the default branch
  on GitHub, not from the workspace, so an agent or a pull request cannot change the rules of its own run. The
  worker does so when the run starts, through the gateway, which alone has the GitHub token.
- **Triggers.** A trigger names a source, a filter and the run to start. Sources sit behind a small
  Go interface: authenticate the sender, then turn the request into an event. Event content reaches
  the agent as an attached file and can never choose the sandbox, network policy or repository.
- **Ownership and cost.** A triggered run belongs to its trigger, which has its own daily cap of $10
  by default. Admins can cancel it or follow up.
- **On AWS**, one HTTPS port serves only webhooks, and only if webhooks are enabled. The API and web
  UI stay behind the SSM tunnel. Triggers work only while the instance is running, and a missed
  schedule runs once at the next start.

## Sandbox alternatives

Details on the first two are in `docs/research/`, dated October 2026; some findings there have since
changed.

| Option | Why not now |
|---|---|
| OpenSandbox | Creation is not safe to retry, and its Docker snapshots skip mounted volumes, where the workspace lives |
| Google AX | Needs a full cluster; its egress contract rejects the CONNECT requests our gateway relies on |
| kubernetes-sigs/agent-sandbox | We would have to run the cluster, storage and isolation ourselves |
| CubeSandbox | Heavy stack for one machine; no documented macOS path found |
| microsandbox | Micro-VMs on macOS and Linux, but beta and single-host. **The fallback if gVisor fails us** |
| Kata Containers, Firecracker | Need KVM, which is fragile inside a VM on a Mac. Firecracker also needs a new provider |

gVisor is a userspace kernel, not a hardware boundary. That is the main tradeoff we accept.

## Test results

Measured on an M4 Pro in a Lima VM (Ubuntu, Docker 29.10.2, `runsc` release-20261231.0), with the
sandbox image and the provider's hardening flags.

| Check | Result |
|---|---|
| Read-only root, no capabilities, no direct internet, `sandboxd` token hidden | Same as plain containers |
| Claude Code against a fake model server | 14 of 14 sandboxes finished 40 tool calls each |
| Claude Code against the real API, small coding task | 2 of 2 succeeded; the API key was not found in either workspace |
| Workspace and transcript restored into a new sandbox | Claude Code resumed the conversation |
| `npm ci`, 21,549 files (2 runs each) | 9.4 s, against 6.5 s for plain containers |
| Compiling the Go server (1 run each) | 18.7 s, against 12.3 s |

A headless browser was tested later and works, see `docs/drills.md`. Not tested: Codex with a real model, sustained
load, and anything on AWS.

The tests also showed what the implementation must handle:

- Docker's built-in DNS does not work under gVisor, so the gateway needs a fixed address.
- Reaching the container's process limit kills the whole sandbox. A lower per-user limit makes new
  processes fail instead.
- On a Linux host, a sandbox can reach the host's own ports through the bridge, with plain
  containers too. A firewall rule blocks it.

## Database on AWS: same instance or RDS

Postgres runs on the instance, on a separate disk, with a nightly backup to S3. The worst case is
losing a day of run history.

RDS for PostgreSQL in `eu-north-1`, single zone, 20 GB gp3, on-demand prices of December 2026:

| Option | Always-on cost per month | Instance hours left within $50 |
|---|---|---|
| Postgres on the instance | $0 extra | about 320 |
| `db.t4g.micro` (1 GB) | about $14 | about 220 |
| `db.t4g.small` (2 GB) | about $26 | about 130 |

Instance hours assume $0.1376/hour for the instance, $0.005/hour for a public address and about
$4.50 a month for its disk.

RDS would add point-in-time recovery and let the database outlive the instance. Stopping it together
with the instance cuts the cost, but AWS restarts a stopped database after seven days, so that needs
automation. 1 GB is likely tight for Terrarium and Temporal together; this is not measured.

**Revisit RDS when** the platform runs most of the day, more than one instance needs the database, or
losing a day of history is no longer acceptable. To keep that open, the database is configured only
through connection URLs.
