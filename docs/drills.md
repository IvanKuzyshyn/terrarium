# Resilience and security drills

The automated equivalents are in `platform/internal/orchestration`, `platform/internal/gateway` and
`platform/internal/api` tests.

## Runs

Run live against Docker, sandboxd, Temporal and Postgres on 2027-01-01, in a separate Compose project.
Except for drill 9, a shell script that prints Claude Code events once per second stood in for the
agent.

| # | Drill | How | Result |
|---|---|---|---|
| 1 | Worker killed mid-run | `docker kill` of the worker during a 45 s agent, started again after 8 s; then `docker restart` | Both times the next worker attached to the same process (one start recorded in the sandbox); all 45 events stored exactly once; run `succeeded` |
| 2 | Cancel | `POST /runs/{id}/cancel` while the agent runs; one agent ignores TERM | `cancelled` in under 1 s, or about 10 s with KILL; the agent's last output is stored; container and volume removed |
| 3 | Cancel while provisioning | Cancel 0.3 s after creating the run | `cancelled`; container and volume removed |
| 4 | Timeout | `ttl_seconds: 15`; one agent ignores TERM | `failed: timed out after 15s`, after 15 s and 25 s; container and volume removed |
| 5 | Create response lost | A proxy on the Docker socket creates the container and drops every response | Run `failed`, container and volume removed by name |
| 6 | Create finishes after the cleanup | The proxy drops the response and creates the container 12 s later | The sandbox appeared after the run had ended and was removed as an orphan 5 s later (at most about 30 s) |
| 7 | Temporal down | `docker stop` of Temporal, then cancel one run and create another | Both requests accepted; after Temporal returned, one was cancelled and the other executed |
| 8 | Workflow terminated | `temporal workflow terminate` | Within 30 s the run is `failed: the run's workflow ended unexpectedly`; sandbox removed |
| 9 | Real Claude Code run | Haiku on a cloned repository, worker killed while a tool was running | `succeeded` with one `claude` process; `curl https://example.com` denied and recorded; the API key appears in no service log or database dump |
| 10 | Sandbox calls the control plane | `curl` from the sandbox network | Server and Temporal unreachable; the worker answers only `/healthz` |

## Gateway and sandbox

From the earlier session-based version, on 2026-10-10 (Docker Desktop 29.5.3, Claude Code 2.1.296,
Codex 0.162.1), using subscription logins that API keys have since replaced. Drill 12 was repeated with
an Anthropic API key on 2027-01-01. Codex has not been run with an API key.

| # | Drill | How | Result |
|---|---|---|---|
| 11 | Exfiltration attempt | Agent asked to `curl https://example.com`, then with `--noproxy '*'` | CONNECT `403` recorded as egress `denied`; without proxy DNS fails |
| 12 | Credential search | Agent asked to `env \| grep -i token`; `docker export` / `docker inspect` of the sandbox; grep of all service logs | Real credentials: 0 matches anywhere outside the gateway |
