# Google AX research for Terrarium

## 1. Identity, inspection baseline, and conclusion

**The user's “Google ax” is Google AX / Agent Executor, `google/ax`, not Google's ADK and not Kubernetes SIG Apps `agent-sandbox`.**
- On 2026-10-12, `GET https://api.github.com/repos/google/ax` returned `full_name: google/ax`, description “Google's open agentic orchestration runtime,” and https://github.com/google/ax. The official Google Cloud announcement calls it **Agent Executor**, links its repository, and identifies **Agent Substrate** as its execution layer [G1].
- `GET https://api.github.com/repos/GoogleCloudPlatform/ax` returned HTTP 404. This rules out that public repository path, not every private or historical project.
- Google public-search requests were attempted for official AX/sandbox references; the returned pages were JavaScript challenge pages, not usable search evidence. Identity instead rests on the positive official repository and Google Cloud announcement. An initially explored agent-sandbox hypothesis was discarded once AX was positively identified.
- ADK is an agent-development framework; the announcement lists ADK agents as compatible workloads, not an alternative name for AX. `kubernetes-sigs/agent-sandbox` is a separate orchestrator with Sandbox CRDs and warm-pool claims, not the dependency AX uses [K1].

**Versions inspected:** research date 2026-10-12 UTC; Terrarium checkout `14c4e1e43e89859d7d8ff34270f5b3d549b50a83`; AX main commit **`ac2332829f22360ff97b0ba34d94dd0dd782f17e`**, committed 2026-09-27. Latest AX release returned by GitHub was **v0.3.1**, published 2026-09-25; that release predates the inspected main refactor. Findings below concern the pinned main commit, not an assumption that v0.3.1 behaves identically [A1,A2].

AX pins Agent Substrate **`944abe3278b895ccbf5d45555a49dd0f2f6ceae7`** (2026-09-18) and guest environment **`4468a200b170`** through Go pseudo-versions [A3,S1]. Substrate main was also briefly consulted for orientation; all concrete dependency findings below use AX's pinned Substrate source. The Google announcement is dated 2026-05-21 and is not itself a versioned API guarantee [G1]. No services were installed, code changed, infrastructure deployed, or performance tests run.

**Recommendation:** evaluate AX only as an optional allocation layer under Terrarium's existing supervisor, sandboxd, and credential gateway. It is not a drop-in Docker replacement: runner entrypoint, routing, resource propagation, secret exposure, and filesystem-only suspend semantics require explicit adaptation. A direct Substrate provider is a credible alternative if AX's workspace/model abstractions add little value.

## 2. Actual architecture and overlap with Terrarium

AX is a Go declarative task orchestrator, with `ax` CLI, `ax-server`, and `ax-task-runner`. It exposes the **`ax.v1alpha1.AX` gRPC service** and Kubernetes-shaped YAML resources **Task, Workspace, Model** [A4,A5].
- These AX resources are **not Kubernetes CRDs** in the inspected architecture. AX stores resources, locks, and notifications in Redis specifically to avoid large task populations in etcd.
- The inspected main commit removed the separate queued `ax-controller` in favor of **synchronous reconciliation in ax-server under per-resource distributed locks**. A package named `internal/controller` remains; it is not evidence of a deployed Kubernetes controller for Tasks [A1,A4,A6].
- Substrate owns the sandbox runtime, actors, worker assignment, snapshots, and routing. Its **WorkerPool** and **SandboxConfig** are Kubernetes infrastructure resources; **ActorTemplate** and **Actor** are Substrate API resources, not agent-sandbox CRDs [S2].
- AX custom image/environment becomes an ActorTemplate; actor name equals Task name inside an **atespace**. Atespace is API scope, not sufficient proof of a tenant security boundary.
- Substrate WorkerPools provide warm physical worker pods; ActorTemplates define golden snapshots. AX does **not** expose `SandboxTemplate`, `SandboxClaim`, or `SandboxWarmPool`. Those names belong to the separate agent-sandbox project [K1].
- AX supplies Workspace Git/MCP/skills materialization and optional goal-based bootstrap using Antigravity. Terrarium already performs clone/configuration and drives Claude Code/Codex; duplicating those paths introduces two authorities.

Retain ownership of business semantics in Terrarium: authentication/owner checks, frozen session specs, queued turns/follow-ups, harness conversation IDs, per-session inference credentials and budgets, turn completion, API/MCP/SSE, session TTL, idle timeout, and orphan cleanup. AX Task Running/Ready does not mean a Terrarium turn succeeded.

## 3. Lifecycle, execution, readiness, reconnect, and stop

**Allocation RPCs:** `CreateTask`, `GetTask`, paginated `ListTasks`, `SuspendTask`, `ResumeTask`, `DeleteTask`; Workspaces/Models have update/get/list/delete operations [A5].
- `CreateTask` saves the Task as **Suspended**, then reconciles actor creation. The provider must explicitly Resume, rather than assume create launches ready execution.
- Tasks are immutable. A second Create for the same name returns **FailedPrecondition**, not idempotent success; the adapter must Get, validate equivalence, and resume only an appropriate existing Task.
- Create persists the Task before Substrate operations. A crash or failed RPC can leave an existing Failed Task; retry cannot simply repeat Create. Cleanup/recovery must inspect both AX and Substrate state.
- Delete marks Terminating, deletes the actor and its per-task templates, and then deletes the Redis record. Substrate deletion uses `AnyState: true` and waits for absence. AX deleting an already missing Task returns NotFound; Terrarium Delete must translate that into success [A6,A7].
- AX's reconciler may log a custom-template creation error and **fall back to the default template**. For Terrarium, wrong-image/wrong-secret fallback is unsafe: verify the actual ActorTemplate or patch/reject this path in the experimental AX deployment [A7].

**Custom runner is mandatory for the Terrarium image.** AX always launches `/usr/local/bin/ax-task-runner`, irrespective of the OCI entrypoint or `Task.spec.command` [A8,A9].
- The runner receives `AX_TASK_YAML`, multi-document `AX_WORKSPACES_YAML`, and `spec.env`; it serves HTTP `/healthz` and `/readyz` on **port 80**.
- AX mounts one durable directory at **`/workspace`**. Terrarium's home, repository, harness state, and logs currently live under **`/home/agent`**. Adapt the AX image so `/home/agent` is backed by `/workspace`, or change the template mount; otherwise snapshots do not preserve the expected session files.
- Run sandboxd as the long-lived child/service, not a one-shot Claude/Codex command. Keep AX Workspaces/goals unset in the first PoC; Terrarium's idempotent provisioning remains the sole clone/config writer.
- Serve `/readyz` only once sandboxd is reachable and its directories exist. Distinguish infrastructure readiness from Terrarium's later clone/setup completion.
- The default runner keeps running after its command exits. **AX currently does not read that command's exit status back into Task status**; sandboxd remains the authority for harness exit code and completed output [A8].
- Default runner shutdown forwards TERM to its command process group, waits ten seconds, then kills. A Terrarium runner must preserve sandboxd's termination of all tracked process groups and PID-1 descendant reaping, rather than assume signaling only a wrapper is enough [A8,T6].

**Task status streams are not command output streams.** `WatchTask` sends INITIAL current state and MODIFIED notifications; Redis implementation uses Pub/Sub, and the request contains no last-sequence cursor. There is no durable Task-watch backfill contract in the inspected source [A5,A6,A10].
- AX guest debug mode exposes gRPC process/file services, including start/get/output-follow/kill; `ax ssh` uses them. The inspected guest client starts a new process and follows output by returned process ID, without Terrarium's caller-supplied idempotent command ID or byte-offset log contract [A11].
- The May announcement promises sequence-based reconnect/backfill and durable execution, but those broad claims do **not** establish equivalent semantics in this pinned Task API. Do not replace Terrarium command/log replay with `ax ssh` or `WatchTask` on that basis [G1].
- Preserve sandboxd command IDs and offset logs, the database's turn progress, and Terrarium's existing reconnect behavior. An ordinary supervisor/network reconnect works while the same sandboxd instance lives.

**Suspend is not transparent reconnect for this AX configuration.** AX's generated template explicitly uses **DATA-only** snapshot scopes and restore from golden runtime + durable data [A9].
- AX runner documentation confirms a fresh process tree on resume. This is not a full RAM checkpoint of an active Claude/Codex process, regardless of Substrate's general FULL-snapshot capability.
- sandboxd's command registry is in memory and does not survive a daemon restart. Persisted log files alone do not recreate command identity/status. Never suspend during an active turn in the first PoC.
- Even idle suspend requires a separately designed reboot/reprovision boundary and harness resume checks; the current supervisor treats `Running == false` as sandbox loss. Router traffic also auto-resumes suspended actors, so health polling can defeat idle suspension [A12,T3,T4].

## 4. Isolation, credentials, egress, resources, TTL

**Isolation:** AX's template builder hard-codes **gVisor**, `configName: gvisor-default`. Its Task schema exposes no sandbox-class selector. The pinned Substrate supports `gvisor` and `microvm`; its microVM path uses Cloud Hypervisor and Kata-derived assets/agent and needs KVM-capable infrastructure. That is not evidence of an AX Task option for arbitrary Kata RuntimeClasses [A9,S2,S3].
- AX Task does not expose Terrarium's read-only root, explicit uid/gid, capability drop-all, no-new-privileges, PIDs, tmpfs, swap, or disk quotas. The AX builder shown does not configure these. gVisor alone does not prove parity with those controls.
- Build the image for uid 1000, but verify the actual Substrate OCI user handling and enforce it through the runtime/template; do not assume Docker's explicit `User: 1000:1000` automatically transfers.
- Port 80 for a non-root runner needs a deliberate tested bind mechanism. Prefer a trusted forwarding layer or narrow runtime port-bind accommodation; do not casually reintroduce broad capabilities.

**Credentials:** retain Terrarium's credential gateway and placeholders, never AX Model secrets for the user subscriptions.
- AX automatically looks up `GEMINI_API_KEY` in the task atespace's `gemini-api-secret`, falling back to server environment, and injects it into the actor template. Disable/avoid both sources for Terrarium's dedicated AX deployment; goal-based bootstrap must remain off [A7].
- The example AX server has cluster-wide `get/list/watch` access to Secrets. Replace this broad example permission with least-privilege access or no model-secret access [A13].
- **Important sandboxd-token leak:** placing SANDBOXD_TOKEN in Task.env causes it to appear in **AX_TASK_YAML**. Default metadata serves that YAML, and default runner child environment includes both launch YAML and spec.env. sandboxd unsetting only SANDBOXD_TOKEN would not erase the second copy [A7,A11,A14,T6].
- Custom runner must sanitize/disable launch metadata, remove token-bearing launch YAML and other copies from child environments, protect all trusted-parent `/proc/*/environ` as sandboxd does, and never persist these launch secrets into agent-readable workspace files. Prefer separate trusted bootstrap delivery if available. Test this before real credentials are connected.
- A routing header is addressing, not authorization. Restrict AX control API/router access; pin trusted target selection and retain sandboxd bearer authorization. AX's inspected server uses a bare `grpc.NewServer()` and plain HTTP handler without an evident inbound auth interceptor; upstream Substrate TLS/auth does not secure the AX endpoint for you [A6,A13].

**Egress:** Substrate's pinned API has actor-nested EgressPolicy with hostname/CIDR/all rules and deny on no matching rule; this is distinct from AX Task.spec, which has no network-policy field [S4].
- AX's inspected actor/template builder does not install the policy that recreates Terrarium's network boundary. Install/validate a narrowly scoped actor egress policy plus worker/CNI/firewall enforcement, before making the actor runnable; whether the no-policy case is safe must be proven, not inferred from a “secure by default” slogan.
- Permit only the Terrarium gateway inference and CONNECT services; prevent direct vendor access, arbitrary internet/DNS, cloud metadata, control-plane APIs, other actors, and databases. Gateway remains responsible for method/path allowlists, GitHub repository/branch restrictions, usage accounting, and budgets.
- Verify Substrate's actual HTTP/CONNECT/TCP routing support to the gateway, including port 3128; a broad CIDR allow rule alone is not a demonstrated port-specific restriction. NetworkPolicy is per worker pod, not necessarily per multiplexed actor; actor policy and worker isolation must be tested together.
- Reimplement the current Docker subnet-based API refusal: Kubernetes source IP/NAT/ingress behavior makes `172.31.250.0/24` meaningless here. NetworkPolicy plus authenticated ingress and explicit sandbox-to-API denial must replace it [T1,T5].

**Resources and expiry:** AX schema includes CPU/memory requests/limits, but the inspected reconciler never forwards Task.resources to its generated ActorTemplate. The builder also sets no resources. Consequently declared AX Task limits are **not proven enforced and appear dropped on this path** [A5,A7,A9].
- Pinned Substrate supports ActorTemplate resource limits and WorkerPool capacity matching; gVisor absent limits default to unlimited according to its guide. Enforce via a reviewed AX change or direct Substrate template configuration before accepting workloads [S2].
- AX Task has no TTL or idle deadline fields. Redis store offers optional record TTL, but deleting a Redis key is not sandbox teardown. Keep supervisor session TTL/idle enforcement and orphan cleanup; optional infrastructure janitor should be a backup with clear ownership [A5,A10,T3].

## 5. Concrete integration options and exact provider seams

**Option A — AX provider (evaluate when AX Workspace/Task ecosystem is desired):** map one Terrarium session to one immutable AX Task in a deployment-scoped atespace; use deterministic `terrarium-sbx-<UUID>` names. Do not create one Task per turn.
- New `platform/internal/sandbox/ax.go`: implement Provider Name/Create/Get/Delete/List over generated Go gRPC client. Handle create-existing equivalence, Suspended→Resume, readiness, Failed/Terminating recovery, deadlines, paginated list, and NotFound normalization. No stable worker IP assumptions.
- **Required seam fix:** `platform/internal/ops/ops.go: client()` currently builds `http://Provider.Name(sessionID):7777` and **ignores `Sandbox.Endpoint`**. It returns no error and Provision discards Create's return. Introduce endpoint resolution that can fail/retry and use provider-returned endpoint; keep Name only as deterministic allocation/cleanup identity [T2].
- Add connection metadata/transport injection to `platform/internal/sandboxclient/client.go` and `Ops.NewClient` wiring: target router URL, inject trusted **`ate-target-actor: <atespace>/<task>`** on every request, retain sandboxd Authorization, and bound request deadlines. A per-session client transport or trusted routing proxy is preferable to interpreting caller-controlled headers.
- Expose sandboxd through authenticated paths on the custom runner's port-80 service, forwarding locally to port 7777. Alternatively the pinned Substrate documents HTTP CONNECT routing to non-default actor ports; that needs a tested tunnel transport. `Sandbox.Endpoint` alone cannot encode required routing headers [A12,S2].
- New `platform/cmd/ax-terrarium-runner/` and `platform/images/agent/Dockerfile.ax`: satisfy fixed runner path/health/readiness, supervise existing sandboxd, persistent-home mapping, non-root launch, token scrubbing, metadata restrictions, shutdown/reaping. Do not simply extend the default AX image with real model credentials.
- `platform/internal/config/config.go`, `platform/cmd/terrarium/server.go`: select Docker versus AX, gRPC/router addresses, atespace/instance, CA/auth configuration; construct provider and sandboxclient transport. Pin compatible dependencies in `platform/go.mod`/`go.sum`; AX currently requires **Go 1.27.1**, so account for toolchain/build changes, or isolate AX client bindings behind a separately built adapter [A3].
- `platform/internal/ops/turn.go`, `platform/internal/supervisor/supervisor.go`: first retain loss semantics by disabling suspend; later introduce runtime-state distinction instead of treating every suspended/scheduling actor as lost. Do not equate cached AX Running status with live actor health.
- Add separate `deploy/kubernetes/` manifests for server/gateway connectivity, Secrets, RBAC, router restrictions, actor policies, and runtime prerequisites. Keep `deploy/compose.yaml` as the local Docker path; only add documented optional configuration, not an implied “AX in Compose” deployment.
- Update `docs/contracts/sandboxd.md`, `docs/threat-model.md`, README provider instructions, plus `platform/internal/ops/ops_test.go`, `sandboxclient/client_test.go`, `supervisor/lifecycle_test.go` and new AX provider/runner tests. `platform/internal/harness/harness.go` should normally remain protocol-compatible; adjust only home/gateway addresses if necessary.

**Option B — direct Substrate provider:** retain the same Terrarium adapter/runner/security work, but create hardened ActorTemplates/Actors directly, using reusable nonsession golden templates where safe. Avoid Redis, AX Task/Workspace/Model duplication, auto Gemini injection, and AX's current resource/fallback gaps. This is a different integration choice, not “using AX”; direct Substrate's alpha APIs still need pinning and recovery tests.

**Option C — replace Terrarium supervisor with AX:** not recommended in this scope. Current AX does not supply proven equivalents of multi-turn business sessions, frozen permission authority, credential gateway budgets, durable Terrarium log cursors, ownership, or TTL policy. This would be a product/control-plane redesign, not provider substitution.

## 6. Staged PoC, acceptance tests, costs, and limits

1. **Offline adapter/runner contract tests:** use mocked AX RPCs and sandboxd; prove deterministic allocation, equality on retry, recover after save-before-provision crash, complete pagination, deployment-scoped cleanup, fallback rejection, and genuine deletion before terminal Terrarium state. Test secret removal from task metadata, process environment, logs, files, and `/proc`.
2. **Disposable noncredential cluster PoC (after separate approval):** operator installs a version-matched Substrate, PostgreSQL/object storage, worker pool/config, AX and durable Redis. Run an inert command via sandboxd through the router; verify readiness, uid/capabilities/rootfs/resources, home persistence, cancellation, and denied egress. Do not deploy from this research task.
3. **Terrarium semantics:** crash/restart only supervisor while a long command runs; reconnect at stored stdout/stderr offsets with no duplicate command, no lost/duplicated event, final flush and correct exit code. Test TERM→KILL for descendants, lost worker, stale AX status, router disconnect, blocked Substrate API, Redis loss, failed deletion, and orphan template/snapshot cleanup.
4. **Credential gateway canary:** only after boundary tests, run one Claude and one Codex session with placeholders. Verify real-token absence, refresh through gateway only, CONNECT bypass denial, GitHub scope, token budget, follow-ups, active-session cap, TTL/idle termination, and gateway revocation before cleanup retries.
5. **Optional idle suspension:** separate experiment after the above. Explicitly test cold daemon restart versus harness conversation resume, logs/registry reset, credentials after restart, filesystem retention, suspension health-poll auto-wakeup, and no active-turn suspend. No transparent-resume claim until demonstrated.

Operational prerequisites exceed Terrarium's single-machine Compose stack: Kubernetes, Linux/gVisor workers (KVM for microVM experiment), privileged/trusted node runtime components, Substrate TLS/JWT/CA integration, WorkerPool/SandboxConfig, Substrate PostgreSQL and snapshot object storage, registry/build tooling, AX server and Redis, and restricted gateway reachability. Example AX manifests include a developer GCS bucket and nonpersistent Redis Deployment; replace both, and verify necessary projected ClusterTrustBundle APIs on the selected cluster [A13,S1,S2].

Costs include minimum warm worker capacity, control-plane services/databases, Redis durability, snapshot bytes and object operations, image pulls, storage/network movement, cluster operations/monitoring, and engineering/upgrade burden. Per-task ActorTemplates include session-specific specs/environment, reducing cross-session golden-template sharing and potentially increasing snapshot/object churn. Suspend can reduce occupied worker capacity but does not remove node costs or justify savings without workload measurements. Both AX and Substrate are pre-stable; commit pinning is mandatory. No Terrarium latency, density, dollars, throughput, or savings were measured; upstream billion-task and low-latency claims are not sizing evidence for this deployment.

## 7. Primary source index (all inspected 2026-10-12)

- **G1:** Google Cloud announcement, 2026-05-21: https://cloud.google.com/blog/products/ai-machine-learning/agent-executor-googles-distributed-agent-runtime
- **A1:** AX inspected commit/refactor: https://github.com/google/ax/commit/ac2332829f22360ff97b0ba34d94dd0dd782f17e
- **A2:** Release metadata: https://github.com/google/ax/releases/tag/v0.3.1 ; https://api.github.com/repos/google/ax/releases/latest
- **A3:** Pinned Go/toolchain/dependencies: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/go.mod
- **A4:** Architecture: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/DESIGN.md
- **A5:** Task/API schema: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/pkg/apis/v1alpha1/ax.proto
- **A6:** RPC lifecycle/watch/server: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/internal/server/server.go
- **A7:** Actor reconciliation, credential injection, fallback: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/internal/controller/reconciler.go
- **A8:** Runner contract: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/docs/runner.md
- **A9:** Actual template/runtime/snapshot builder: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/internal/substrate/client.go
- **A10:** Redis TTL and Pub/Sub: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/internal/store/redis/store.go
- **A11:** Guest process stream client: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/internal/guest/client.go ; runner child environment: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/runner/runner.go
- **A12:** Header routing/auto-resume: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/docs/networking.md
- **A13:** Operational manifests: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/deploy/ax-server.yaml ; https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/deploy/redis.yaml
- **A14:** Unredacted metadata implementation: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/internal/metadata/server.go
- **A15:** Explicitly planned, not shipped governance/suspend features: https://github.com/google/ax/blob/ac2332829f22360ff97b0ba34d94dd0dd782f17e/docs/roadmap.md
- **S1:** AX-pinned Substrate/prerequisites: https://github.com/agent-substrate/substrate/tree/944abe3278b895ccbf5d45555a49dd0f2f6ceae7
- **S2:** Pools/templates/resources/security/routing: https://github.com/agent-substrate/substrate/blob/944abe3278b895ccbf5d45555a49dd0f2f6ceae7/docs/api-guide.md
- **S3:** KVM/microVM prerequisites: https://github.com/agent-substrate/substrate/blob/944abe3278b895ccbf5d45555a49dd0f2f6ceae7/docs/dev/microvm-local.md
- **S4:** Actor egress-policy API: https://github.com/agent-substrate/substrate/blob/944abe3278b895ccbf5d45555a49dd0f2f6ceae7/pkg/proto/ateapipb/ateapi.proto
- **K1:** Separate agent-sandbox comparison only, v1.0.6 inspected: https://github.com/kubernetes-sigs/agent-sandbox/blob/v1.0.6/README.md
- **T1–T6:** Local files inspected at Terrarium baseline: README.md and docs/threat-model.md (T1); platform/internal/sandbox/docker.go and platform/internal/ops/ops.go (T2); platform/internal/supervisor/supervisor.go (T3); platform/internal/ops/turn.go and platform/internal/sandboxclient/client.go (T4); deploy/compose.yaml, platform/internal/config/config.go and platform/cmd/terrarium/server.go (T5); docs/contracts/sandboxd.md and platform/cmd/sandboxd/{main,init_linux}.go (T6).
