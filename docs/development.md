# Developing Terrarium

## Layout

| Path | Contents |
|---|---|
| `mise.toml` | Required tools (pinned) and every developer command: `mise tasks` |
| `platform/` | Go module: API server, gateway, worker, webhook listener, sandboxd, credentials CLI (`cmd/`, `internal/`), runtime config (`config/`: sandboxes, network policies, prices; operators can add triggers), sandbox image (`images/agent`) and a Go-only `Makefile` |
| `web/` | Next.js web UI; `web/README.md` has its checks and a mock API |
| `deploy/` | `compose.yaml`, the control-plane `Dockerfile`, the macOS VM (`lima.yaml`) and Terraform for AWS (`aws/`) |
| `docs/` | Operations, contracts, how to add a [trigger source](trigger-sources.md), JSON Schemas of the configuration files, decisions, threat model, drills, research |

## Tests

```bash
mise run test
```

This starts Postgres, runs `go vet` and `go test` in `platform/`, and lints and typechecks the web
UI. The Go suite covers the run workflow (crash and reattach, cancel, timeout, spending limits, results, lost sandbox,
orphan cleanup, lost start or cancel), snapshots (hostile archives, limits, secrets, expiry), follow-ups (fallbacks, branches, chains), the gateway (key swap, route allowlist, budget, usage
accounting, CONNECT allowlist, GitHub repository, branch and pull request checks, GitHub App, permission checks and results as comments), sandboxd and the API (auth,
authorization, snapshot downloads, idempotency, daily limit, SSE), the queue with concurrent workers, and triggers (filters, hostile,
repeated and concurrent events, daily cap, schedules), config files of repositories (no combination of choices widens access), with the example source of the guide, and the webhook listener (signatures, limits, floods). It needs Postgres but no Temporal server.

The JSON Schemas in `docs/schemas` are generated from the Go types. After a change, run
`go test ./internal/catalog -update` in `platform/`; a test fails if they are out of date or judge a value differently from the Go code.

The API tests also compare all their traffic with the OpenAPI spec, in both directions: an answer or query parameter that the spec
does not mention fails them, and so does a part of the spec that no test uses. The tables of routes and MCP tools in `docs/contracts/`
are compared with the server too.

```bash
mise run test-isolation
```

This attacks real sandboxes of the running stack, under gVisor and in plain containers: container
hardening, connections to the host, the cloud metadata address, the stack's services and the internet, the
egress proxy, the `sandboxd` token, the process limit, setup commands, a clone with its history, a test in a headless browser, and saving and restoring a snapshot. Nothing is skipped, so it fails where gVisor is
missing (Docker Desktop) or `octocat/Hello-World` is not in `TERRARIUM_GITHUB_REPOS`. It takes about two minutes. Meanwhile the worker is stopped, so runs wait, and the host
listens on ports 18080 and 18081. Its own runs stay in the list as `isolation test`. CI runs it on every pull
request.

```bash
mise run test-aws
```

This checks the Terraform configuration and the scripts in `deploy/aws`. It needs no AWS account.
