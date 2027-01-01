# Sandbox orchestration integration research

Research date: 2026-10-12 UTC. Terrarium baseline: `14c4e1e43e89859d7d8ff34270f5b3d549b50a83`.

## Executive decision

**Keep Docker as the default. Evaluate OpenSandbox first as an optional lifecycle provider; treat Google AX as a separate cluster-scale experiment. Keep Terrarium's supervisor, sandboxd and credential gateway in both cases.** Neither candidate is a drop-in replacement, and this research does not establish security parity or performance gains.

Google AX means [`google/ax`](https://github.com/google/ax), Google's Agent Executor built on Agent Substrate. It is not Google ADK or Kubernetes `agent-sandbox`.

Two independent interactive `pi` researchers ran on `openai-codex/gpt-6.1-sol` in Herdr tabs. The coordinator verified the AX identity, directed integration questions, waited for both completion markers, read both reports, and closed only the two created tabs. No deployment, application-code change or runtime benchmark was performed.

Full version-pinned reports:
- [OpenSandbox](opensandbox.md): lifecycle, execution, network/security differences, Go integration, recovery and acceptance gates.
- [Google AX](google-ax.md): Task API, Substrate, custom runner, routing, secrets, resource propagation and suspend semantics.

## Why these are different choices

### OpenSandbox: broader sandbox lifecycle API

Baseline for a first PoC: release **1.1.1**, commit `531700ca18a7fa5fab6a2f25d6dc68a76eddab12`. The report separately identifies main-only observations at `c806a49c62ee1fc3baa036165e9044e7b0efd97f`.

It offers Docker/Kubernetes allocation, lifecycle/endpoint APIs, execd and native Go SDK support. This aligns more directly with `sandbox.Provider`, but allocations receive upstream-generated UUIDs and create lacks Terrarium's caller-key idempotency. Crash recovery must discover late allocations and duplicates through ownership metadata and durable allocation intents.

Use lifecycle APIs only initially. Do not replace sandboxd with execd: upstream command identities, output cursors and cancellation differ from Terrarium's deterministic command IDs, separate byte-offset logs and configurable TERM/KILL handling.

Main blockers: bootstrap/execd creates extra privileged surfaces and secret copies; Docker hardening defaults are not equivalent; named internal Docker networks cannot be combined with upstream Docker networkPolicy. A Docker-only migration is not an obvious improvement. The stronger strategic justification is a validated Kubernetes deployment path.

### AX: additional agent-task control plane

Inspected main: `ac2332829f22360ff97b0ba34d94dd0dd782f17e`; latest release observed: **v0.3.1**. Do not assume main findings apply unchanged to that release. AX pins Substrate at `944abe3278b895ccbf5d45555a49dd0f2f6ceae7`.

AX adds a gRPC Task/Workspace/Model API, Redis state and Substrate actors, worker pools, routing and snapshots. Task names can be deterministic, but create-existing is an error requiring validated adoption. Tasks are not Kubernetes CRDs in this architecture.

Terrarium needs a custom `/usr/local/bin/ax-task-runner`, port-80 readiness service, `/workspace`-backed home, authenticated sandboxd forwarding and trusted `ate-target-actor` routing headers. Disable goal bootstrap and automatic Gemini secret injection in the initial integration.

The inspected AX path appears to omit propagation of declared Task CPU/memory resources into its ActorTemplate. Custom-template failure can fall back to a default template. Reject both behaviors before accepting untrusted workloads. AX's data-only suspend recreates processes: it cannot transparently preserve an active sandboxd command registry. Keep suspension off initially.

If AX's workspace/model ecosystem is not needed, a direct Substrate provider merits a later comparison. That avoids another task authority but is a third integration, not the same as using AX.

## Shared target architecture

Engineer → Terrarium REST/MCP/Web → Postgres + supervisor → provider adapter → sandboxd → Claude/Codex.

Sandbox outbound traffic → Terrarium credential gateway → permitted vendors/registries/GitHub.

The runtime owns allocation and isolation. Terrarium owns user authorization, frozen permissions, session/turn state, follow-ups, command identity, output replay, deadlines, budgets, credential refresh and terminal outcomes. Provider Running/Ready is not task success.

## Implement in this order

1. **Fix the existing provider seam, retaining Docker behavior.** `platform/internal/ops/ops.go:client` hardcodes `http://Provider.Name(sessionID):7777`; `Provision` discards Create's return. Resolve endpoint from provider results with context/error handling. Keep logical cleanup identity separate from routable address.
2. **Carry transport metadata.** Extend endpoint/client plumbing in `platform/internal/sandbox/docker.go`, `platform/internal/sandboxclient/client.go`, `Ops.NewClient` and `platform/internal/ops/turn.go` call sites. Preserve proxy URL base paths, trusted routing headers and sandboxd Authorization; ensure untrusted input cannot select another sandbox or forward control-plane credentials.
3. **Record allocation intent and binding.** Add store migrations and methods rather than overloading `ContainerID` for every identity. Track provider/profile, deployment scope, desired resource identity, upstream binding and cleanup obligation. Recover unknown outcomes before another create; paginated enumeration must include unbound late arrivals.
4. **Add one optional provider behind configuration.** Start with new `platform/internal/sandbox/opensandbox.go`; wire it through `platform/internal/config/config.go` and `platform/cmd/terrarium/server.go`. Pin versions and keep management credentials out of sandbox env and frozen specs.
5. **Prove the image and network contract without real credentials.** Validate hardening, bootstrap/token isolation, fresh storage, deletion, control-plane denial and gateway-only egress. Stop if required controls cannot be expressed; do not relabel a weaker profile as equivalent.
6. **Run fault-injection and existing semantics tests.** Only then enable disposable canary sessions. Treat AX runner/deployment and suspension as separate subsequent work, not extra modes silently added to the first provider change.

Suggested reviewable slices: endpoint/transport refactor → allocation persistence and recovery → provider fixtures/config → isolated runtime PoC → gateway/session canary → optional Kubernetes rollout. Do not combine both provider integrations in one initial change.

## Mandatory acceptance gates

- Lost create response, crash before DB binding, delayed allocation, retries and duplicates: all resources become adopted or deleted; ended sessions cannot leave late allocations.
- Paginated orphan discovery and deployment ownership: cleanup never deletes another stack's resources. Missing, starting, stopped and unreachable are distinct states.
- Supervisor restart during output: one harness process per command identity, correct separate stream offsets, final output flushed and correct turn outcome.
- Stop: TERM/KILL escalation terminates descendants. Runtime/daemon loss is reported honestly rather than inferred as resumable execution.
- Agent env, metadata, workspace, logs and accessible parent `/proc`: no real vendor tokens, management keys or sandboxd token. AX launch YAML and OpenSandbox bootstrap/execd are specifically included.
- Direct IPv4/IPv6, DNS/alternate DNS, UDP, metadata services, other sandboxes, database and control APIs: denied. Allowed operations pass only through the existing authenticated gateway.
- Effective uid, capabilities, rootfs writes, tmpfs, CPU/memory/PID/swap and storage bounds: verified on actual workloads, not just accepted manifest fields.
- TTL, idle timeout, partial deletion, upstream outages and ended-session gateway revocation: converge under retries without polling extending lifetime.

Collect allocation/readiness latency, recovery time, failure rate, occupied worker capacity and storage/network costs under documented runtime/image-cache conditions. No measured sizing or savings are available from this research.

## Scope and unresolved decisions

This is a source-backed implementation plan, not a production approval. Both candidates introduce trusted control-plane APIs; AX/Substrate also introduce substantially more cluster operations and pre-stable API risk. Preserve subscription/terms cautions from `docs/threat-model.md`; a new runtime does not solve those.

Before implementation, decide the target (local Docker versus Kubernetes), acceptable isolation profile, whether runtime/upstream patches are acceptable for parity, and whether AX-specific workspace/task functionality is actually required. The full reports cite the primary implementation sources behind every candidate-specific blocker.
