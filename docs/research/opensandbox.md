# OpenSandbox research for Terrarium

## 1. Recommendation and evidence scope

**Recommendation: evaluate OpenSandbox as an optional sandbox lifecycle provider, not as a replacement for Terrarium's session orchestration. Preserve `sandboxd` and the credentials gateway. Do not switch the default Docker provider until endpoint routing, allocation recovery, and the existing security contract pass fault-injection tests.** A Kubernetes deployment offers the larger eventual benefit; the local Docker integration has significant hardening and bootstrap gaps and is not a drop-in improvement.

Research performed **2026-10-12 UTC**, through read-only GitHub API/raw-source requests. No services installed, infrastructure deployed, application code modified, or runtime benchmarks performed.

- The requested official `https://github.com/alibaba/OpenSandbox` redirects to [opensandbox-group/OpenSandbox](https://github.com/opensandbox-group/OpenSandbox). The official documentation site is [open-sandbox.ai](https://open-sandbox.ai).
- Current main inspected: [`c806a49c62ee1fc3baa036165e9044e7b0efd97f`](https://github.com/opensandbox-group/OpenSandbox/commit/c806a49c62ee1fc3baa036165e9044e7b0efd97f), committed **2026-10-12 09:15:52Z**.
- Latest stable release returned by GitHub: [`release-1.1.1`](https://github.com/opensandbox-group/OpenSandbox/releases/tag/release-1.1.1), published **2026-10-09 15:09:23Z**; resolved commit [`531700ca18a7fa5fab6a2f25d6dc68a76eddab12`](https://github.com/opensandbox-group/OpenSandbox/commit/531700ca18a7fa5fab6a2f25d6dc68a76eddab12), committed **2026-10-09 14:50:12Z**.
- Stable-release execution spec, bootstrap, command implementation, router, Docker container/network helpers, and UUID generator were fetched separately and compared with main: those files are identical. Main's lifecycle spec adds Fast Sandbox idle-policy behavior; do not attribute that addition to 1.1.1.
- Terrarium inspected at local HEAD `14c4e1e43e89859d7d8ff34270f5b3d549b50a83`, including all requested files and the additional integration seams below. Findings are source/documentation verification, not a live security certification.

Use stable 1.1.1 as the initial PoC baseline, pin component images by digest, and pin a matching SDK/spec revision. Its [release notes and BOM](https://github.com/opensandbox-group/OpenSandbox/blob/531700ca18a7fa5fab6a2f25d6dc68a76eddab12/docs/releases/1.1.1.md) explicitly distinguish platform tags, packages, and component artifacts. Main-only observations below are labeled.

## 2. What it supplies—and what Terrarium must retain

OpenSandbox supplies a lifecycle server, runtime adapters, Kubernetes operators/pools, endpoint routing, in-sandbox `execd`, and optional egress enforcement. It supports coding-agent images and examples, but does not thereby implement Terrarium's durable user-facing session product. [Architecture and compatibility reference][S1]

Terrarium must continue owning:

- Postgres session/turn state, frozen specs, ownership/authentication, active-session caps, queued follow-ups, harness conversation IDs, and outcome/lifecycle rules.
- `platform/internal/supervisor/supervisor.go`: advisory-lock leadership, reconciliation, crash reattachment, TTL/idle enforcement, lost-sandbox classification, orphan cleanup.
- `platform/internal/ops/{ops.go,turn.go}`: repeatable provisioning, deterministic command IDs, line parsing, atomic event-plus-byte-offset commits, stop escalation, per-turn completion.
- `platform/internal/harness/harness.go` and `platform/internal/gateway/`: Claude/Codex configuration, placeholder capabilities, vendor route restrictions, Codex refresh ownership, GitHub repository/branch authorization, token budgets, usage and egress events.

An OpenSandbox sandbox ID, an execd bash/code context, an isolated execution session, and a Terrarium durable session are different identities. An SDK `connect` handle reconnects to infrastructure; it is not a durable workflow engine or an exactly-once turn ledger.

## 3. Verified lifecycle API and allocation semantics

The stable [lifecycle OpenAPI][S2] uses base `/v1`; management authentication is `OPEN-SANDBOX-API-KEY`, not Terrarium's user bearer token.

- `POST /sandboxes` creates from `image`, `snapshotId`, or supported pool/template mechanisms; the contract returns `202`. Image creation requires explicit `entrypoint` and standard-mode `resourceLimits`; `env`, `metadata`, timeout, volumes and network policy are available.
- `GET /sandboxes` supports state/metadata filtering and pagination; `GET /sandboxes/{id}` inspects; `DELETE /sandboxes/{id}` destroys; metadata can be patched.
- `POST /sandboxes/{id}/pause`, `/resume`, `/renew-expiration`, snapshot operations and `GET /sandboxes/{id}/endpoints/{port}` exist, with backend-dependent behavior.
- Endpoint resolution returns an address **and required headers**. Preserve the entire proxy path and routing/auth headers. It is workload-protocol agnostic: resolve port 7777 and then speak sandboxd HTTP, not execd HTTP. Arbitrary port resolution does not promise arbitrary TCP/UDP tunneling. [S1, S2]

**Create is not Terrarium-style idempotent.** The stable request has no caller-provided sandbox ID or documented idempotency-key field. [`SandboxService.generate_sandbox_id()`][S3] generates `uuid4()`; Docker `_prepare_creation_context` invokes it on every create. Kubernetes also generates a new ID. Metadata `name` is descriptive, not a uniqueness constraint. Repeating a create with identical session metadata can allocate another sandbox.

**Crash-after-create-before-persist is a central blocker.** Terrarium currently records a deterministic cleanup name before allocation, then Docker reuses that name on retry. OpenSandbox instead creates `sandbox-<random-id>`. A provider cannot safely solve this only by saving the returned ID: the response or DB write can be lost after successful allocation. Docker create also provisions on a background thread, so a timed-out request may complete later. [S3, S4]

Required adapter design:

1. Record a durable allocation intent with Terrarium session UUID, deployment instance, provider/profile and attempt identity **before** the upstream call.
2. Supply immutable ownership/session metadata at create; enumerate **all pages** by deployment metadata for `Get`, recovery and orphan cleanup, including resources whose returned ID was never saved.
3. Persist a provider-specific binding to the upstream ID; adopt an unambiguous recovered allocation after verifying its intended image/resources/ownership.
4. On unknown create outcome, reconcile rather than immediately issue another POST. Quarantine/delete duplicates and all late arrivals for ended sessions. Unknown upstream availability must not be translated into `ErrNotFound`.
5. Metadata plus a pre-create list is **not an exactly-once guarantee**: an in-flight request may become visible after the list. Either accept a documented at-least-once allocation model with bounded TTL and duplicate cleanup, or require an upstream/fronting allocation service with durable caller-key idempotency. Do not claim the current API provides it.

## 4. Docker and Kubernetes backends, images and resource policies

**Docker:** Python lifecycle server requires access to Docker Engine. Reference creation stages execd/bootstrap into the workload image, overrides the image entrypoint with bootstrap, and chains the supplied entrypoint. It does not simply run Terrarium's current image unchanged. Custom user-defined networks are supported; `networkPolicy` requires Docker's default `bridge` and is rejected on `host` or named user-defined networks. [S4, S5]

**Kubernetes:** configuration supports default `batchsandbox` and `kubernetes-sigs/agent-sandbox` workload providers; the relevant CRDs/controllers, namespace, RBAC and templates must already exist. Kubernetes is not an Alibaba Cloud-only service: ACK is one documented deployment. In-cluster endpoint reachability or an ingress gateway must be arranged separately. Pools are optional, not necessary for a first integration. [S5, S6]

**Custom images:** OCI image URIs and private registry authentication are supported. Explicitly set Terrarium's sandboxd entrypoint; retain pinned CLI versions and managed settings. Verify architecture, user, writable bootstrap locations, home permissions and child supervision with the actual image. Code-interpreter/Jupyter support requires appropriate kernels; an arbitrary shell image does not gain those merely through lifecycle support. [S1, S2, S4]

**Resources:** `resourceLimits` supports quantity strings such as `cpu: "500m"`, `memory: "512Mi"`; Docker implements CPU/memory/GPU conversion, not every arbitrary resource key. Kubernetes additionally has `resourceRequests` and namespace quota/LimitRange mechanisms. Resource reservations are not hard limits. Preserve Terrarium `MemoryMB` units using `Mi`, not decimal MB. [S2, S4, S5]

**Hardening is not equivalent by default.** Terrarium forcibly uses uid/gid 1000, read-only root, 512 MiB `/tmp` tmpfs, a disposable home volume, all capabilities dropped, no-new-privileges, per-spec PID cap and memory swap disabled. OpenSandbox's Docker helper preserves image user rather than forcing 1000; config drops a subset of capabilities and defaults the PID cap to 4096. Its inspected base host configuration does not set read-only root, bounded `/tmp`, or Terrarium's `MemorySwap=Memory`; PID configuration is server-wide, not Terrarium's per-request PID field. [S4, S5]

These are explicit PoC gaps, not harmless omissions. Kubernetes templates/admission may enforce required controls, but inspect the resulting Pod: field preservation through provider mappings must be tested. Avoid the optional nested isolation extension for this integration: Docker source adds `SYS_ADMIN` and unconfines AppArmor/seccomp/system paths for that mode. Terrarium already has an outer sandbox boundary and disables harness permission prompts.

Volumes support host/PVC/OSSFS mechanisms, but do not assume exactly Terrarium's disposable-home semantics. Host mounts must remain prohibited; establish ownership, fresh-per-session allocation, quota behavior and deletion of all managed storage. Public snapshot/OCI registry artifact deletion is a separate concern from sandbox deletion. [S2, S5, S8]

## 5. Networking, credentials and security boundaries

**Do not use defaults.** Inspected config defaults Docker `network_mode` to `host` and host publication to `0.0.0.0`. Some prose calls bridge the single-host default; the schema/source is authoritative. Network policy is opt-in, and missing/empty policy can mean allow-all. `secureAccess` is false by default and is rejected on Docker; it is supported for Kubernetes gateway mode. [S2, S5, S7]

OpenSandbox's egress sidecar offers DNS filtering and `dns+nft` packet enforcement, domain/wildcard and implemented IP/CIDR controls, operator `deny.always`/`allow.always` overlays, and optional transparent MITM/Credential Vault. DNS-only mode does **not** prevent direct-IP bypass. IPv6 coverage has documented gaps; default disablement is not proof of complete dual-stack enforcement. Sidecar enforcement needs `NET_ADMIN` in the trusted sidecar, never in the workload. [S5, S9]

For Terrarium, only permit sandbox-to-credentials-gateway connectivity; package registries remain reachable through Terrarium's authenticated CONNECT proxy, not directly through OpenSandbox FQDN allowances. Vendor requests must still pass its exact route allowlists. Merely carrying `HTTP_PROXY`/`HTTPS_PROXY` preserves convenience, not confinement.

Two viable network approaches require different validation:

- **Local preservation path:** attach OpenSandbox workloads to existing `terrarium-sandbox` internal named network, omit upstream sidecar policy, and preserve the trusted dual-homed gateway. This keeps external DNS/direct egress blocked by Docker. It cannot simultaneously use upstream per-request `networkPolicy` on that named network. It still has bootstrap/hardening/execd exposure gaps.
- **Cluster path:** dedicated sandbox namespace/labels, CNI-supported ingress/egress policy allowing only trusted control-plane access and gateway destinations; optionally add `dns+nft` defense in depth. Allow gateway DNS and the narrow needed IP/ports, not an entire cluster Service CIDR. Prevent access to metadata endpoints, other sandboxes, Postgres and both control planes.

Upstream's network-isolation guide argues native Kubernetes NetworkPolicy is insufficient; its broad claim is not a Kubernetes limitation established by this research. Operator-controlled labels and default-deny namespace policies are viable platform controls when the CNI enforces them. Treat its sidecar recommendation as that project's design choice, not proof that cluster-level isolation is impossible. [S9]

**New privileged API risk:** execd command/file/proxy endpoints are an additional control surface even if Terrarium never calls them. Its router permits access without a token when none is configured; release notes specifically warn about tokenless Docker execd ports. Block unauthenticated/cross-sandbox access, protect endpoint headers, and do not expose any OpenSandbox management key to agents. Kubernetes Secure Access does not by itself block direct Pod IP access. [S7, S10]

**New secret-leakage risk:** simply passing `SANDBOXD_TOKEN` in OpenSandbox `env` is not enough. Upstream bootstrap and execd inherit that environment before sandboxd unsets its own copy; bootstrap remains a parent in classic mode. Terrarium's current non-dumpable PID1/startup assumptions therefore need revalidation. The token may be reachable through parent `/proc` or alternate execd execution. Deliver it through a protected bootstrap/secret handoff that keeps it out of other daemons and children, or modify the lifecycle bootstrap integration; do not declare preservation without tests. [S10]

Keep **real vendor credentials exclusively in Terrarium's gateway**. OpenSandbox Credential Vault can inject outbound credentials but is not a replacement for subscription refresh ownership, GitHub authorization, budgets, usage accounting or frozen per-session policy. Do not enable it in the initial PoC. Main's experimental credential-bound interception has separate fault-containment and durability caveats; it is not a justification for moving secrets. [S9, S11]

Stronger runtime profiles are available via operator-installed gVisor/Kata/Firecracker facilities, not automatically supplied by installing OpenSandbox. gVisor is not hardware virtualization; its netstack is incompatible with the egress interception mechanism. Kata requires suitable Linux/KVM nodes; do not assume it works in the existing macOS Docker Desktop environment. One lifecycle-server profile chooses its runtime; per-request arbitrary runtime choice is not the documented model. [S12]

## 6. Exec/file APIs, reconnect, TTL and durability limitations

Official SDK families are **Python async/sync, Java/Kotlin, JavaScript/TypeScript, C#/.NET and Go**. Go has a native lifecycle client suitable for Terrarium; the documented module remains `github.com/alibaba/OpenSandbox/sdks/sandbox/go`, despite the repository move. Pin `v1.1.1` rather than adding a Python shim or unpinned dependency. [S13]

Execd supports native `argv` or shell command, cwd, env overrides, uid/gid, timeout, foreground SSE and background execution; status includes exit code and timestamps. File APIs include multipart upload, full/range/line download, permissions, move, search, replacement and directory operations. Identity-prefixed file APIs exist but are filesystem permission enforcement, not tenant isolation. [S14]

**These do not match sandboxd's retry contract:**

- Execd generates command IDs; the command request has no caller-selected `turn-<seq>` idempotency key. A lost start acknowledgment creates another unknown-outcome window.
- Background acknowledgment means **started**, not successful completion; Go intentionally leaves exit code unset until status is queried.
- Ordinary background logs combine stdout/stderr and use a **line cursor**, unlike sandboxd's separate byte-offset streams. Completed command metadata/output are retained at least 24 hours then cleaned hourly, not throughout arbitrary durable-session retention.
- Foreground SSE is not a resumable durable event log. Stable `runtime/ctrl.go` creates execution contexts from `context.Background()`, independently of HTTP request cancellation; do not assume disconnect stops a command or that reconnect replays its SSE. Explicit runtime cancellation/timeouts kill the process group. Detached commands have status/log recovery by saved ID while sandbox/execd state survives, not across arbitrary restart.
- The interrupt API performs its own Linux group TERM-to-KILL escalation (three-second grace), rather than exposing separately requested `TERM` and `KILL` with Terrarium's configurable grace. Retrying mutating command requests as generic HTTP requests must not be assumed safe. [S10, S14]

Thus use upstream **lifecycle only** initially. Keep sandboxd's deterministic IDs and logs; replacing it requires a durable execution adapter/spool and semantic changes, not merely implementing `ops.SandboxAPI` method names.

**TTL:** creation timeout is seconds, minimum 60 when specified, configurable create-time maximum; omitted/null enables manual cleanup only where supported. Renew sets an absolute future expiration and can shorten or extend; the creation cap does not cap renewal or total lifetime. Keep Terrarium `ExpiresAt` authoritative and use an upstream TTL as a bounded leak-prevention backstop, accounting for provisioning and cleanup grace. Disable renew-on-access so health/log polling cannot prolong sessions unexpectedly. [S2, S5]

**Pause/resume is not durable-turn continuation.** Docker pause freezes the container; Kubernetes BatchSandbox rootfs snapshots release/recreate Pods and ordinarily do not retain processes/memory. Mounted volumes have separate persistence. Completed snapshot pushes, not accepted pause requests, establish rootfs durability; OOM, eviction and node loss do not auto-save the latest layer. Fast Sandbox memory checkpoints are a different backend with additional requirements. Terrarium currently treats non-running sandboxes as lost, so do not enable pause or main-only Fast Sandbox idle auto-pause without a session-state redesign. [S8]

## 7. Exact integration seams and affected paths

**Central routing blocker:** `platform/internal/ops/ops.go: client` currently constructs `http://<Provider.Name(sessionID)>:7777` and ignores `Sandbox.Endpoint`. `Provision` also discards `Create`'s return value. A new provider alone therefore cannot work with random upstream names, resolved proxy paths or required headers.

Proposed lifecycle-only integration, without implementing it here:

- Add `platform/internal/sandbox/opensandbox.go` plus provider tests; implement `Provider` from `docker.go`, mapping Terrarium UUID to upstream random ID via durable metadata/binding. Keep `Name` a deterministic logical cleanup identity, **not** a guessed address. Map provider state/errors conservatively.
- Refactor `platform/internal/ops/ops.go` endpoint resolution to use provider `Get/Create` results with context/error handling. Re-resolve after reconnect; don't store only an initial endpoint that may change. Update call sites in `platform/internal/ops/turn.go` and tests.
- Extend `Sandbox`/client construction for endpoint headers and profile identity. `platform/internal/sandboxclient/client.go` must preserve proxy base paths and layer required routing/auth headers alongside sandboxd bearer auth. Existing string-only `NewClient(endpoint, token)` cannot convey the full endpoint contract without an adapter.
- Add allocation intent/binding persistence through `platform/internal/store/sessions.go`, `platform/internal/store/migrations/` and corresponding tests. Do not silently repurpose `ContainerID` as both pre-create intent and random runtime ID.
- Wire provider selection and private OpenSandbox connection configuration in `platform/cmd/terrarium/server.go` and `platform/internal/config/config.go`; keep API keys outside frozen session specs and sandbox environment.
- Amend `platform/images/agent/Dockerfile`/`platform/cmd/sandboxd/` only if necessary for protected bootstrap handoff and non-PID1 supervision. Preserve the public sandboxd contract; rerun `server_test.go` and Linux init/token tests.
- Change `deploy/compose.yaml` and add a provider-specific config/profile only after compatibility is proven. Move Docker socket ownership to OpenSandbox, rather than pretending the host's root-equivalent risk disappears. Ensure gateway reachability and server subnet denial still cover new sandbox source paths.
- Kubernetes deployment manifests would be **new work** under `deploy/`, including security policies, templates, storage/RBAC and runtime profile configuration; the existing Compose file supplies none of that.
- Review `platform/internal/harness/harness.go` gateway URLs/proxy DNS and `platform/internal/api/auth.go` subnet denial for new topology. Gateway business logic, REST/MCP/Web contracts and supervisor orchestration should otherwise remain stable; update `docs/contracts/sandboxd.md`, `docs/threat-model.md` and README to reflect verified controls only.

Alternative: an allocation/routing facade could preserve deterministic per-session DNS and sandboxd endpoints, reducing ops changes. It would need persistent bindings, caller-key allocation semantics and header-aware proxying and is additional infrastructure—not a feature already supplied by upstream.

## 8. Staged PoC and acceptance gates

1. **Contract-only:** fixture tests for pinned lifecycle requests/responses, all pagination, ownership metadata, state/error mapping, endpoint paths/headers, unknown-outcome reconciliation and duplicate handling. No agent credentials required.
2. **Disposable Docker laboratory:** custom Terrarium image, internal named network, no vendor secrets, explicit hardening inspection. Validate bootstrap, home deletion, sandboxd readiness and blocking of the unused execd surface. If required controls cannot be expressed, stop and document the gap; don't call the weaker profile equivalent.
3. **Durable-session integration:** switch only test sessions through the provider flag. Retain sandboxd/gateway and run existing ops/supervisor/gateway suites plus fault tests. Test both Claude and Codex later with placeholder-only fake upstreams before any live subscription exercise.
4. **Optional Kubernetes pilot:** fresh non-pooled Pods in a dedicated namespace, enforce/inspect template and CNI controls, then evaluate a separately installed Kata profile. Pools, snapshots, Vault and Fast Sandbox stay out of scope until baseline acceptance.

Mandatory pass/fail tests:

- Repeat `Create`; kill the Terrarium server before request, after upstream allocation/before response, after response/before DB commit, and while upstream creation is delayed. Recover one adopted allocation or explicitly clean duplicates; eventual resources must not escape cleanup obligations.
- Kill/restart OpenSandbox and Terrarium independently; induce network partitions and lost responses. Temporary 5xx/timeouts must not falsely fail sessions as missing; terminal sessions' late allocations must be deleted. Orphan scans must include >20 resources and isolate deployment instances.
- Start the same `turn-N` twice; restart supervisor mid-output; prove one harness process and atomically consistent event/byte-offset replay. Include stderr, blank lines, split UTF-8, CRLF, >1 MiB output and unterminated final fragments.
- Disconnect clients while commands run, reconnect, stop with TERM/KILL, spawn descendants, and verify no surviving processes or lost final output. Container/daemon restart must be reported as loss unless a separately tested recovery contract exists.
- Probe arbitrary DNS, direct IPv4/IPv6, UDP/QUIC, alternate DNS, metadata IPs, other sandboxes, Postgres, Terrarium API and OpenSandbox management/execd/policy endpoints. Only prescribed gateway paths may work; no unauthenticated alternate execution/file API.
- Search agent env/files and accessible `/proc` for real credentials, management keys and sandboxd token; try execd-mediated reads/commands and cross-sandbox tokens. Validate fake Codex refresh, GitHub restrictions, budget denial and ended-session revocation through the unchanged gateway.
- Inspect effective uid/gid, capabilities, no-new-privileges, root write denial, tmpfs size, CPU/memory/PID ceilings, swap and storage deletion. Test OOM/fork/disk exhaustion and resource-policy tampering. A failure is a documented blocker, not an inferred upstream capability.
- TTL/idle termination, upstream expiry during a turn, partial delete failure and cleanup retries must converge; read/health polling must never renew Terrarium TTL. Confirm workspace/home, sidecars and managed volumes are removed without touching unrelated stacks.

Collect actual readiness/allocation latency, failure rates, recovery times and resource use in the PoC with image-cache/hardware/runtime conditions. **No performance advantage is established here.** Upstream benchmark figures are not Terrarium results and are intentionally not used for sizing.

## 9. Operational costs, unsupported claims and decision

OpenSandbox adds another trusted lifecycle API and configuration/version surface; Docker still depends on a root-equivalent daemon socket, while Kubernetes adds CRDs/controllers, RBAC, CNI policy, endpoint ingress and storage operations. Host publication/firewall behavior differs on macOS and Linux. Snapshot modes require registry credentials, trusted node-level commit jobs and registry retention; Fast Sandbox adds KVM/XFS/template/object-store requirements. These are optional separate projects, not prerequisites for the first lifecycle-only experiment. [S5, S6, S8]

Unsupported conclusions: “drop-in Provider replacement”; “create/exec retries are exactly once”; “connect restores durable turns”; “FQDN policy equals Terrarium CONNECT restrictions”; “default sandboxes are default-deny/non-root/read-only”; “Kubernetes Secure Access prevents direct Pod access”; “all pause/resume preserves memory”; “any image supports Jupyter”; “all resource keys/PID/disk quotas are enforced”; “OpenSandbox removes credential/subscription terms risk”; or “official performance numbers predict this deployment.”

**Decision gate:** adopt only if lifecycle abstraction produces a useful Docker-to-Kubernetes path without weakening Terrarium's sandboxd idempotency and gateway confinement. The immediate work is endpoint/header plumbing and recoverable allocation identity, followed by bootstrap/token and hardening equivalence. OpenSandbox does not remove the need for Terrarium's durable supervisor.

## Primary-source references

[S1]: https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/api/implementation-compatibility.md
[S2]: https://github.com/opensandbox-group/OpenSandbox/blob/531700ca18a7fa5fab6a2f25d6dc68a76eddab12/specs/sandbox-lifecycle.yml
[S3]: https://github.com/opensandbox-group/OpenSandbox/blob/531700ca18a7fa5fab6a2f25d6dc68a76eddab12/server/opensandbox_server/services/sandbox_service.py
[S4]: https://github.com/opensandbox-group/OpenSandbox/tree/531700ca18a7fa5fab6a2f25d6dc68a76eddab12/server/opensandbox_server/services/docker
[S5]: https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/server/configuration.md
[S6]: https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/deployment/index.md
[S7]: https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/guides/secure-access.md
[S8]: https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/guides/pause-resume.md
[S9]: https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/architecture/network/egress.md
[S10]: https://github.com/opensandbox-group/OpenSandbox/tree/531700ca18a7fa5fab6a2f25d6dc68a76eddab12/components/execd
[S11]: https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/guides/credential-vault.md
[S12]: https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/guides/secure-container.md
[S13]: https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/sdks/sandbox/go/README.md
[S14]: https://github.com/opensandbox-group/OpenSandbox/blob/531700ca18a7fa5fab6a2f25d6dc68a76eddab12/specs/execd-api.yaml

Execution cancellation and interruption were also checked directly in stable [`runtime/ctrl.go`](https://github.com/opensandbox-group/OpenSandbox/blob/531700ca18a7fa5fab6a2f25d6dc68a76eddab12/components/execd/pkg/runtime/ctrl.go) and [`runtime/interrupt.go`](https://github.com/opensandbox-group/OpenSandbox/blob/531700ca18a7fa5fab6a2f25d6dc68a76eddab12/components/execd/pkg/runtime/interrupt.go), rather than inferring HTTP disconnect behavior from cancellation comments.

Additional verification: [network-isolation guide](https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/architecture/network/network-isolation.md), [Docker routing guide](https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/architecture/network/single-host-network.md), [multi-tenancy guide](https://github.com/opensandbox-group/OpenSandbox/blob/c806a49c62ee1fc3baa036165e9044e7b0efd97f/docs/guides/multi-tenancy.md). Shared-namespace tenant labels and namespace quotas are documented, but are not substitutes for workload network isolation; Docker multi-tenancy is unsupported.
