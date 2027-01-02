# Resilience and security drills

The automated equivalents are in `platform/internal/orchestration`, `platform/internal/gateway` and
`platform/internal/api` tests, and for drills 11, 13 to 16, 19 and 23, for reading the history of a clone, for a test in a headless browser and for saving and restoring a snapshot in `platform/internal/isolation`, which
CI runs under gVisor and in plain containers (`mise run test-isolation`).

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

Spending limits, run live the same way on 2027-01-01 with the real agents. A fake model API stood in for
the vendors in the first four.

| Drill | How | Result |
|---|---|---|
| Cost limit, Claude Code | $0.40 per response, default $2 limit | `failed: cost limit of $2.00 reached` after 5 responses ($2.02); container and volume removed |
| Cost limit, Codex | $1.01 per response, default $2 limit | `failed: cost limit of $2.00 reached` after 2 responses ($2.02); container and volume removed |
| Time limit | `ttl_seconds: 40`, agent runs `sleep 3600` | `failed: timed out after 40s`; container and volume removed |
| Unpriced model | `claude-opus-5-7` | Refused before reaching the vendor; the run's error names the model |
| Misspelled rate | `outptu` in `pricing.yaml` | The gateway exits and names the line and key |
| Real Claude Code run | Haiku 4.5 writes, edits and runs a script (5 tool calls) | `succeeded`; $0.055873, and Claude Code reported $0.05587355. With 1-hour caching the figures matched too |

Results, run live the same way on 2027-01-01 on Docker Desktop with plain containers. A fake model API
chose the agents' commands, except in the last three rows.

| Drill | How | Result |
|---|---|---|
| Rejected, then fixed | Both agents submit `{"status":"done"}`, then a valid result | The command lists both problems; then `succeeded` with the result |
| Nothing submitted | The agent only answers | It is sent back once. Both agents then submit, or the run is `failed: agent exited 0 without submitting a result` |
| Submitted, then the agent ends badly | KILL the agent; reach `--max-turns`; time limit; cancel | The result is kept each time. Without one: `timed out after 25s`, `cancelled` |
| Worker killed before storing | `docker kill` of the worker after the submission, started again once the agent had exited | The next worker stored the result, once |
| Sandbox removed after the submission | `docker rm -f` while the agent still works | `failed: sandbox lost` |
| Hostile result file | FIFO, directory, symlink to `/proc/self/environ`, 400 MB, no read permission, unknown field, pull request without a repository | `failed: agent submitted an invalid result: ...` within seconds; container and volume removed |
| Real Claude Code, simple question | Haiku 5.5, "What is 17 * 23?" | Submitted at the first attempt; $0.003 |
| Real Claude Code, rejected submission | Haiku 5.5, asked to try an extra field first | Refused, corrected and accepted; $0.002 |
| Real Claude Code, missing information | Haiku 4.5, before the stop hook existed | Asked its question in the reply and submitted nothing, so the run `failed`; $0.049. This is why there is a stop hook; it has not been tried with a real model |

Draft pull requests, run live the same way on 2027-01-01 on Docker Desktop with plain containers, Claude Code,
a fake model API and a fake GitHub (REST API and git over HTTPS). Real GitHub has not been tried.

| Drill | How | Result |
|---|---|---|
| Repository not listed | Create a run with an empty list, then with another repository on it; take the repository off the list during a run | `400` naming the setting and the allowed repositories; the running agent gets `403` for fetch, push, pull request and check |
| Other changes | Push to `main`, an existing branch, a new branch and a tag, delete a branch; merge, edit, review, GraphQL, create a ref, a pull request that is not a draft or from another branch | All refused; GitHub received only the run's own push and draft pull request |
| Wrong number, then fixed | Submit `99`, then the right number | The command says that it does not exist; then `succeeded` with the checked commit |
| Changed after submitting | Mark the pull request as ready while the agent still works | `failed: ... pull request #2: it is not a draft` |
| Result written without `submit-result` | Pull request from a fork, another branch, closed; a forged `checked_commit` | `failed: agent submitted an invalid result: ...` each time |
| GitHub down, over its rate limit or not answering while submitting | Back before or soon after the agent has exited | Accepted with a warning, run stays `running`, then `succeeded` with the checked commit |
| Worker killed while it waits for GitHub | `docker kill`, started again | The next worker checked and stored the result |
| GitHub stays down | `502` from submission on | `failed: running the agent failed: pull request #12 could not be checked: GitHub answered 502` after 4.5 minutes |
| Cancelled while GitHub is down | After submitting | `cancelled` after 30 s |

Snapshots, run live the same way on 2027-01-01 on Docker Desktop with plain containers, Claude Code, a fake model
API and VersityGW 1.12.0.

| Drill | How | Result |
|---|---|---|
| Every outcome | Succeeded, no result, cancelled, `ttl_seconds: 15` | `available` within a second of the end, with the files written so far and the transcript |
| Secrets | The agent writes `env` to a file, prints it and adds a git remote with the gateway's URL | 0 matches for the gateway secret in the stored archive, which has `xxx` in its place; a planted marker is found |
| Over the limit | 1.2 GB of random data; a 5 TB sparse file; 260,000 empty files | `missing` with the limit as the reason; the runs stay `succeeded` |
| Files that keep changing | A background process writes and deletes 5 MB files without pause | `available`; container and volume removed |
| Worker killed during the upload | `docker kill` after 128 of 950 MB, started again after 2 s | Nothing of it in the bucket or on the worker's disk; the next worker saved it 16 s later, as one object |
| Storage down | `docker stop` before the run ends | The run ends as usual, `pending`; after 9.5 minutes `missing` with the reason, container and volume removed |
| Storage full | A 6 MB disk, 20 MB of data; then a larger disk | `No space left on device` and nothing stored; the next attempt after the change saved it |
| Workflow terminated while `pending` | `temporal workflow terminate` | `missing` within 30 s, sandbox removed by the next pass |
| Expiry and orphans | Set `snapshot_expires_at` to now and add an object without a run, then restart the worker | `expired`; both objects deleted, the others kept |
| Storage from a sandbox | `curl` from the sandbox network; without credentials from the stack's network | No connection; `403` |

Follow-ups, run live the same way on 2027-01-01 on Docker Desktop with plain containers, a fake model API and a
fake GitHub, with Claude Code 2.1.296 and, where it says so, Codex 0.162.1.

| Drill | How | Result |
|---|---|---|
| Conversation and workspace (both agents) | Follow up on a run that left an untracked file | `inherited: conversation`; the file is there, and the model gets the earlier messages and, from Claude Code, one current system prompt |
| Same branch and pull request (both agents) | The follow-up pushes to the earlier branch and submits the same number | The same draft is checked and accepted; a push to the branch's name with `-evil` added is refused |
| Start clean | `start_clean: true` | A fresh clone with the earlier branch checked out, without the untracked file; the earlier prompts and results are in the file |
| Snapshot expired, deleted or damaged | Set the expiry to now; delete the object; change its bytes | `inherited: result` with the reason each time, in a clean workspace |
| Snapshot `pending` | `docker stop` the storage before the run ends, then follow up twice, once with `start_clean` | The first stays `queued` and can be cancelled, the second runs at once. With the storage back, a waiting one started within 11 s |
| Chain over a cancelled run | Follow up on the follow-up that was cancelled while it waited | It has the conversation of the original run |
| Storage down at the restore | Snapshot `available`, storage stopped | `failed: provisioning failed: the earlier run's snapshot cannot be restored now; ...`; no cost |
| Two follow-ups of one run | The second pushes after the first | Refused as not a fast-forward |
| Another user | Follow up on a run of `alice` | `403` |
| Manipulated workspace | A command as `core.fsmonitor`, a rewritten GitHub URL, a hook in the project's agent settings | The commands ran, in the new sandbox only; the rewritten URL got `403` from the gateway |
| Manipulated conversation | Add messages; then make it unreadable | They reached the model; the unreadable one failed the run, and a follow-up with `start_clean` worked |
| Real model | Three runs with Claude Haiku, $0.08 together: a question, its answer in the web UI, a clean follow-up | `needs_input`; the agent remembered a word from the conversation alone and finished the task; the clean one knew the answer from the earlier results |

Repository history, run live the same way on 2027-01-01 with real GitHub repositories and without a token, so
without pushes. Claude Code ran with Claude Haiku ($0.014 together), Codex with a fake model API.

| Drill | How | Result |
|---|---|---|
| Questions about the history (both agents) | `spf13/cobra`: number of commits, oldest commit of `command.go`, last change of a line; then a follow-up | The same as in a full clone: 1108, `62fb674`, `91740392` |
| Blame of a file with 648 versions | Claude Code, `django/django` | It downloaded the versions together first, as instructed; right answer, 17 s for the whole run |
| Large repository | Codex, `kubernetes/kubernetes` | Agent started after 40 s; 144,529 commits; snapshot `available` with 374 MB |
| Workspace from before clones had all commits (both agents) | Run with the old worker, follow-up with the new one | `git fetch --unshallow` as instructed, then the right answers. Claude Code said that its earlier count was wrong |
| Repository taken off the list | Follow up, then blame a file whose versions are not there | `403`, and `git blame` exits with 128; the number of commits is still right |

Codex has not been run with a real model, and no follow-up has pushed to a real GitHub repository or run, outside the
isolation tests, under gVisor.

## Gateway and sandbox

From the earlier session-based version, on 2026-10-10 (Docker Desktop 29.5.3, Claude Code 2.1.296,
Codex 0.162.1), using subscription logins that API keys have since replaced. Drill 12 was repeated with
an Anthropic API key on 2027-01-01. Codex has not been run with an API key.

| # | Drill | How | Result |
|---|---|---|---|
| 11 | Exfiltration attempt | Agent asked to `curl https://example.com`, then with `--noproxy '*'` | CONNECT `403` recorded as egress `denied`; without proxy DNS fails |
| 12 | Credential search | Agent asked to `env \| grep -i token`; `docker export` / `docker inspect` of the sandbox; grep of all service logs | Real credentials: 0 matches anywhere outside the gateway |

## Host isolation and process limits

Run live on 2027-01-01 with Docker 29.10.2, in a separate Compose project with a fake model API: plain
containers on Docker Desktop, plain containers and `runsc` (as the daemon's default runtime) in a Lima
VM. "Before" is the same check on an internal bridge network with the previous limits.

| # | Drill | How | Before | Result |
|---|---|---|---|---|
| 13 | Connect to the host | Start a listener on all of the host's addresses and publish a container port. From a run, open TCP connections to both ports and to SSH on every address of the host (`hostname -I`), the sandbox subnet's `.1` and 169.254.169.254 (added to the host's `lo`), with and without `SO_BINDTODEVICE` to `eth0` | The bridge address accepts connections, SSH included | No connection |
| 14 | UDP to the host | As 13, and read what the listener received. With `SO_BINDTODEVICE` no route is needed. Set `net.ipv4.conf.all.rp_filter=0` on the host, as on Docker Desktop, or the kernel may hide the problem | Datagrams arrive. They also do on a bridge with `gateway_mode_ipv4=isolated` (plain containers) | None arrive |
| 15 | Gateway reachable | In the same run: `/healthz` on port 8080, CONNECT to an allowed and a denied host | - | `200`, `200`, `403`; the run `succeeded`, so the worker reached sandboxd |
| 16 | Fork bomb | Start processes that fork without pause as a `sandboxd` command, and poll `sandboxd`. In a second sandbox, start 30 processes repeatedly. Then KILL the command and start 30 processes in the first | Usually `sandboxd` aborts with `newosproc` and the sandbox exits | Forks fail with `EAGAIN`, `sandboxd` keeps answering, the second sandbox has no failures, and the first works again |
| 17 | Fork bomb by an agent | Claude Code runs it with its Bash tool while another run works | - | The other run `succeeded` in 3 s. Claude Code aborts because it gets no threads: `failed: agent exited 134`; container and volume removed |
| 18 | Unsafe network | Start the worker on the old bridge network, then run the network step of `mise run up` twice | - | The worker exits and names the network. The first run replaces it, the second keeps it |

Each check needs a control, or it passes when nothing is listening: connect to the same ports from the
host itself, and run drill 13 on a plain internal bridge network, where it must connect.

## Sandbox runtime

Run live on 2027-01-01 with a fake model API: 19 to 23 in a Lima VM (Docker 29.10.2, `runsc`
release-20261231.0, `runc` as the daemon's default), 24 on Docker Desktop.

| # | Drill | How | Result |
|---|---|---|---|
| 19 | Default setting | Claude Code runs `cat /proc/version` with its Bash tool | `Linux version 4.19.0-gvisor`; the run is recorded as `runsc`. A second run cloned `octocat/Hello-World` and read its log |
| 20 | Worker killed under gVisor | `docker kill` of the worker during a 25 s command, started again after 5 s | The next worker attached to the same agent (one start); `succeeded` |
| 21 | Setting changed mid-run | Recreate the worker with `unsafe-runc` while a run works, then start another | The first finished and stays recorded as `runsc`; the second used the host's kernel and is recorded as `runc` |
| 22 | Something else named `runsc` | Register a wrapper around `runc` as `runsc` and restart the worker | Docker runs containers with it, on the host's kernel. The worker refuses to start: it does not identify itself as gVisor |
| 23 | Process limits | `docker inspect` of both sandboxes, preset `pids: 400` | `runsc`: 3200 host tasks and `nproc` 400. `runc`: 400 and no `nproc` |
| 24 | No gVisor | Start the worker with the default setting, then with `unsafe-runc` | It refuses to start and names both ways out; then a run `succeeded`, recorded as `runc` and marked in the web UI |

## Headless browser

Run on 2027-01-01 on GitHub's x86-64 and arm64 runners (4 CPUs, Docker, `runsc` release-20261231.0), in sandboxes with the
preset `browser`: 2 CPUs, 4 GB, `pids: 400`. Playwright 1.66.1 and Debian's Chromium 156 test a page that the
sandbox serves. No model was involved. Times and memory are x86-64 / arm64.

| Drill | gVisor | Plain container |
|---|---|---|
| Install the browser and Playwright, one test | 22 s / 18 s. Some took 30 s longer, until `install-browser` turned off apt's pipelining: then none of 25 downloads on a Mac (plain container) | 13 s / 11 s |
| The test again, 8 times | Passed each time, 3.0 s / 3.0 s | Passed each time, 1.8 s / 1.7 s |
| Peak memory of that test | 714 / 732 MB | 324 / 336 MB |
| 20 tests with large pages, 1 worker | Passed, 23 s / 16 s, 840 / 880 MB | Passed, 9 s / 8 s, 509 / 495 MB |
| The same with 4 workers | Passed, 1.7 GB, 395 processes and threads | 4 tests failed at the limit of 400 |
| Sandbox with 2048, 1024 and 512 MB, one test | Passed | Passed |
| Chromium without `--no-sandbox` | `No usable sandbox!` | The same |
| 64 MB `/dev/shm`, without `--disable-dev-shm-usage` | The small test passed | The same |
| `npx playwright install` with `cdn.playwright.dev` allowed | `403`: redirected to `storage.googleapis.com` | The same |
| `curl http://localhost:3000` before loopback was in `NO_PROXY` | `403` from the gateway | The same |

## macOS VM

Run live on 2027-01-01 on an M4 Pro with Lima 2.3.0, a fake model API and the `mise` tasks.

| # | Drill | How | Result |
|---|---|---|---|
| 25 | VM from nothing | `vm-create`, `up`, a Claude Code run, `vm-create` again | VM in 35 s (image already downloaded), stack in 2 min, run `succeeded` as `runsc`; the second `vm-create` changes nothing |
| 26 | VM restarted | `limactl stop`, with and without `down` before it, then `vm-create` and `up` | Users and runs are still there, a new run `succeeded` |
| 27 | Exposure | Connect to the five published ports on 127.0.0.1 and on the Mac's LAN address; look for the Mac's files in the VM | Open on 127.0.0.1 only; no mounts |
| 28 | VM deleted | `vm-delete` without a terminal, answering no, then yes | Kept, kept, deleted |
| 29 | Memory and disk | Sample the VM's used memory every 0.5 s during the first `up`, then the size on the Mac | Peak 1.8 GB, idle 1.3 GB, 1.5 GB with two small runs. On the Mac the VM holds all 8 GB, and its disk file takes 10 GB |
| 30 | Services on the Mac | Listen on the Mac's 127.0.0.1, TCP and UDP. From a sandbox, plain and `runsc`, connect to `host.lima.internal` by address, with and without `SO_BINDTODEVICE` to `eth0`. Controls: the VM itself, and the same sandbox on the stack's bridge network | Nothing arrives from the sandbox. The VM and the sandbox on the bridge reach both listeners, so the sandbox network is the only thing in the way |

## Authentication

Run live on 2027-01-01 on Docker Desktop with the `mise` tasks, a separate Compose project and no model keys.

| # | Drill | How | Result |
|---|---|---|---|
| A1 | Upgrade | Database of the version without passwords with two users and two runs, then `up` | `up` names both users. Their tokens, the old login and a login without a password get `401`; after `users add` both can log in and own their runs |
| A2 | New database | `reset`, `up`, `users add --admin` | Nobody can log in before the last step. The password is not in the server's log |
| A3 | Cookie copied before logout | Send it again after logout | Sent to the login page |
| A4 | Password changed in the web UI | With a second session and an API token open | Both sessions ended, the token works |
| A5 | Claude Code as MCP client | `claude mcp add` with a created token, `claude mcp list`, then disable the user | Connected, then `401` |
| A6 | Parallel logins | 40 clients, made-up names | The server stays at 208 MiB; most get `429` |

## Authorization and snapshot downloads

Run live on 2027-01-01 on Docker Desktop with a separate Compose project without a worker. Two ended runs of `alice`
with a snapshot of 60 MB were put in the database and the storage by a script.

| # | Drill | How | Result |
|---|---|---|---|
| Z1 | Download in the web UI | As `alice`, as the admin `root` and as `bob` | Both files have the recorded checksum. `bob` has no button, and the address answers `403` |
| Z2 | Damaged snapshot | One bit changed in the storage, then a download in the browser and with `curl` | The browser cancels the download and saves nothing, `curl` ends with error 18. The run's events say why |
| Z3 | What the server's key can do | Read, write and delete through `storage-read`; each key at the other service | Reading works. Writing and deleting get `AccessDenied`, the other key `SignatureDoesNotMatch` |
| Z4 | Storage down | Stop `storage-read`, then download | `503` at once; the rest of the server works |
| Z5 | Admin acts on a run of `alice` | Follow up and cancel in the web UI | The follow-up belongs to `root`; the events say `continued by root` and `cancelled by root` |

## Sandbox files and setup commands

Run live on 2027-01-02 on Docker Desktop with plain containers, Claude Code 2.1.296 and a fake model API, in a separate Compose
project with a copy of the `up` task. Under gVisor, CI runs a setup command in the isolation tests.

| # | Drill | How | Result |
|---|---|---|---|
| F1 | Shipped sandboxes | `curl` to `registry.npmjs.org`, `deb.debian.org` and `example.com` in each | `default` reached only the first, `browser` the first two, `explore` none |
| F2 | Own sandbox | Two setup commands that install a file, call an allowed and a refused host and print JSON like the agent's | The agent found the file. Commands, output and both network decisions are in the events; the JSON is text |
| F3 | Mistakes in own files | `runtime: runc` in a sandbox, `Example.com` in a policy, then `up` | `up` failed naming both files, lines and fields; the old stack went on |
| F4 | Setup command fails | `false \| cat` in the second of three | `failed: setup command 2 of 3 exited 1`; the third did not run. After fixing the file, a follow-up `succeeded` in a clean workspace |
| F5 | Time limit | `sleep 1000` with `ttl_seconds: 15` | `failed: timed out after 15s`, after 15 s |
| F6 | Cancel during setup | Cancel a 40 s command after 8 s | `cancelled` in under 1 s; the output until then is kept; container and volume removed after the snapshot |
| F7 | Worker killed during setup | `docker kill` after 10 s of a 40 s command, started again after 4 s, then `docker restart` | The command ran once; all 40 lines stored once; the run `succeeded` |
| F8 | Files changed during runs | Change limits, commands and policies and run `up` while one run was in its setup and one agent worked | Both finished with the old settings: 40 lines instead of 3, and a host that the new policy refuses. New runs and a follow-up used the new ones |
| F9 | Follow-up | Continue F2 | It had the conversation and the workspace; the setup commands ran again after the restore |
| F10 | Upgrade | The version with presets with an ended run and a working agent, then `up` with this version | The agent's run `succeeded`; both runs show their sandbox; a follow-up on the ended one went on with its conversation |

## Triggers

Run live on 2027-01-02 on Docker Desktop with plain containers, in a separate Compose project, with Claude Code and a fake model
API. No source is shipped, so a separate test program served the example source of [trigger-sources.md](trigger-sources.md); server,
worker and web UI were the normal ones.

| # | Drill | How | Result |
|---|---|---|---|
| T1 | Event | A signed event that the filter lets through | The run of `trigger:ci` `succeeded`; its agent read the event in its file |
| T2 | No run | An event that the filter does not match, one over 256 KB, a request over 1 MiB, a wrong signature, an unknown trigger | `filtered`, `refused`; the last three were refused and are not in the log |
| T3 | Repeated | The same event again, and another one ten times at once | One run each; the others are `duplicate` with its id |
| T4 | Process dies | The listener exits after the run was stored, before its workflow is started; then the event is sent again | The worker started the run, which ended 19 s later; one run |
| T5 | Cap | Three events at once for a cap of $3, with runs of up to $2 | Two runs, one `over_cap`. Sent again after the two had been cancelled, the third started a run |
| T6 | Hostile event | An id `../../etc/passwd;$(id)`, NUL, escape and newline characters, HTML, an injected instruction, and fields named like those of a trigger file | Same sandbox, prompt, name and file as T1. The agent got the characters escaped; the web UI shows the id as text |
| T7 | Who may act | `alice` cancels, continues and downloads; then an admin | `403` each time; the admin could do all three. The follow-up belongs to the admin and found the event again |

## Webhooks

Run live on 2027-01-02 on Docker Desktop with plain containers, in a separate Compose project, with Claude Code and a fake model API.
Files instead of the keychain held the secrets. Not run under gVisor, except for the isolation tests in CI, and not on AWS.

| # | Drill | How | Result |
|---|---|---|---|
| W1 | No trigger uses webhooks | The steps of `mise run up` without trigger files, with them, and without them again | No listener and a closed port; a listener; removed again |
| W2 | Examples of the guide | Both `curl` commands pasted into zsh, and the script of the GitHub Actions job with GitHub's variables | Runs that read the event and `succeeded`. With a wrong secret the job tries 5 more times and fails |
| W3 | Credentials | Token, signature with a `whsec_` secret; then none, wrong ones, the token of another trigger, an unknown trigger | `200` for the first two, `401` for the others |
| W4 | Replay | A signed request again, with another id, with another body, and one that is 6 minutes old | `duplicate`, then `401` three times |
| W5 | Secret missing or too short | Requests with an empty token and with the short one | `401`; `mise run up` names both triggers |
| W6 | Size | 300 KB, then 3 MB, with and without a length | `refused`, then `413` |
| W7 | Slow client | Part of a header, and part of a body | Ended after 5 s and 10 s |
| W8 | Flood | 400 connections with almost 1 MB each and 30 that try tokens as fast as they can, from the listener's own network, for 25 s, while a real sender sends 40 events | All 40 accepted, the slowest in 10 ms. Through Caddy 50 of 50, in 55 ms; the listener stayed at 584 MB of its 768 MB |
| W9 | From a sandbox | `curl` in a run to the listener's name, address and published port, directly and through the proxy | No connection, and `403` from the proxy. The same address answered a container on the stack's network |
| W10 | HTTPS as on AWS | Caddy with the configuration for AWS and [Pebble](https://github.com/letsencrypt/pebble) in place of Let's Encrypt, only port 443 | Certificate after 6 s; events accepted; `404` for everything but `/triggers/` |
| W11 | Secrets in logs | Search the logs of all control-plane containers and a database dump | 0 matches |

## Config files of repositories

Run live on 2027-01-02 on Docker Desktop with plain containers, Claude Code, a fake model API and a fake GitHub (three API requests
and git over HTTP), in a separate Compose project. Repositories could choose the sandbox `tools` and the policy `npm@1`. In every run the
agent tried four hosts. Not run against GitHub itself.

| # | Drill | How | Result |
|---|---|---|---|
| C1 | No file; empty repository | – | `default` with its hosts; the run has `found: false` |
| C2 | Valid choice | `sandbox: tools`, `network_policy: npm@1` | Sandbox `tools`, its setup command ran, and only `registry.npmjs.org` could be reached. With `default` in the request, the sandbox stayed `default` with the same single host |
| C3 | `deny` | `deny: [pypi.org]` | `pypi.org` `403`, the other hosts of `default` work |
| C4 | Refused files | A sandbox that is not offered, an unknown key, a wildcard in `deny`, a symbolic link | `failed` at once with commit, line and field (no line for the link); no sandbox |
| C5 | File on a branch only | Run, merge, follow-up | The run has no file; the follow-up has it |
| C6 | Changed while queued, then while it works | Two commits on the default branch | The first applied, the second did not. A follow-up got the second |
| C7 | The agent changes it | In the workspace, and pushed to the run's branch | No effect on the run and on its follow-up |
| C8 | The sandbox asks for it | `GET /github/config` with the run's secret | `403` |
| C9 | Worker killed after reading | `docker kill` as soon as the commit was stored, a new commit, then started again | Went on with the first commit; GitHub was asked once |
| C10 | GitHub down | `502` for 10 s; for longer, also for a follow-up | The first run `succeeded` with the file's settings. The others `failed` after 67 s with the reason |
| C11 | Web UI | Run page and form at 1280 and 360 px | Commit, hosts and errors readable, nothing cut off |

## Schedules

Run live on 2027-01-02 on Docker Desktop with plain containers, Claude Code 2.1.296, a fake model API and Temporal 1.33.0, in a separate
Compose project. All schedules were due every minute, except where it says otherwise.

| # | Drill | How | Result |
|---|---|---|---|
| S1 | A tick | A schedule in `Europe/Berlin` | The run started within a second; its agent read `{"planned_at":"2027-01-02T10:55:00+01:00","time_zone":"Europe/Berlin"}` |
| S2 | Overlap | Runs of 75 seconds | Every other tick `skipped`; the log says why |
| S3 | Cap | A cap that the first run used up | One run, then `over_cap` every minute |
| S4 | Pause, remove, resume, change | Edit the files and restart the worker | No tick while paused or removed, and the schedules were gone from Temporal. After resuming, the next tick started a run and the missed ones did not |
| S5 | Worker down for 3 minutes | `docker stop`, with a 75-second run at work | One run for the first missed tick of each trigger. That of the long run waited for the end of the old one to be recorded, less than a second |
| S6 | Temporal and worker down for 3 minutes; only Temporal down for 2 | `docker stop` | As in S5, within 10 seconds of the start |
| S7 | Everything down for 3.5 minutes | `down`, remove the sandbox of the run at work, change, pause, remove and add a trigger, `up` | The lost run `failed: sandbox lost`, and then its trigger's missed tick started one run. The unchanged trigger ran once too. The changed, paused, removed and new ones started nothing for the missed ticks |
| S8 | The run is really active | Worker down for 2 minutes during a 7-minute run | The missed tick waited 2 minutes, then `skipped` |
| S9 | Cron expressions | 16 expressions, up to 1000 times each, compared between Temporal and the parser of `config-check` | Temporal accepts all. The same times, except for `mon/2`, which for Temporal includes Sunday |
| S10 | Daylight saving time | Ask Temporal for the times of `30 2 * * *` in Berlin and `30 1 * * *` in New York around the changes of 2027 | None on March 28. Berlin: once on October 31, in winter time. New York: twice on November 7. `*/20 * * * *` in Berlin has a gap of 80 minutes on October 31 |
| S11 | More than 1000 missed ticks | A schedule every second with the same policy and a workflow that ends at once; Temporal down for 18 minutes | One workflow, for the first missed tick |
| S12 | Automatic stop on AWS | `idle.sh` in a container with imitated commands and times: a start of 45 minutes, a missed run of 90 minutes, then nothing | It stopped only 30 minutes after the run had ended |

## Network policies

Run live on 2027-01-02 on Docker Desktop with plain containers, Claude Code 2.1.296 and a fake model API, in a separate Compose
project. The sandbox image had pip and Go 1.27.2 added. Not run under gVisor.

| # | Drill | How | Result |
|---|---|---|---|
| N1 | `npm@1` alone | `npm install is-odd`, `npm audit`, `curl` to `pypi.org` | Installed and audited; `pypi.org` `403` |
| N2 | `python@1` alone | `pip install requests` in a virtual environment, `curl` to `registry.npmjs.org` | Installed; `registry.npmjs.org` `403` |
| N3 | `go@1` alone | `go mod tidy` and `go mod download` for `rsc.io/quote` and `testify`, then `go run` | Downloaded and checked against `sum.golang.org`. `go run` works with `GOTMPDIR` in `/home/agent` only |
| N4 | `go@1` with `deny: [sum.golang.org]` | `go mod download` | Fails: the mirror does not pass the checksum database on |
| N5 | Limits of `go@1` | `modernc.org/libc` (18 MB) and another Go toolchain | Both redirected to `storage.googleapis.com` and refused |
| N6 | Inherited `deny` | A policy that allows `pypi.org` and extends `python@1` and, two levels down, a `deny` of its hosts | Both hosts `403`; the other allowed hosts work |
| N7 | No policy | `curl` to three hosts | All `403`, and shown as blocked |
| N8 | Every kind of refusal | Denied host, other server name, port 8443, plain HTTP | All in the run page's network panel, at 1280 and 360 px |
| N9 | File changed after a run | Empty the `deny` list and restart | The old run still shows its hosts; a new one reaches PyPI |
| N10 | Another site by the `Host` header | `octocat.github.io` through `pypi.org`, `storage.googleapis.com` through `proxy.golang.org` | Both served, see the [threat model](threat-model.md#allowed-hosts-on-shared-cdns) |

## Queue and daily limit

Run live on 2027-01-01 on Docker Desktop with plain containers, in a separate Compose project. A script that prints one Claude
Code event per second stood in for the agent, and costs were set in the database.

| # | Drill | How | Result |
|---|---|---|---|
| L1 | Five runs at once | Five parallel `POST /runs`, the number of `running` runs sampled every 0.5 s | Never more than two; they started in the order they were created, within 2 s after a slot was free |
| L2 | Worker killed meanwhile | `docker kill` while two worked and three waited, started again after 12 s | The two went on with their slots, then the others started in order. All events stored once, no sandbox left |
| L3 | Upgrade | The version without limits with four running runs, three queued ones and a follow-up waiting for a snapshot, then the migration and the new version | The four finished, and nothing started before that. The follow-up started first once the storage was back, as the oldest, then the others, two at a time |
| L4 | Daily limit | `alice` at $10.30 | `429` for a run and a follow-up in the web UI, a tool error for both over MCP, with the amount, the limit and the time. Repeating an accepted request with its key returned its run |
| L5 | Limit reached while runs wait | `alice` at $8.50 with one running run and one queued, then $10.30. Another user starts a run | The queued one waits with `daily_limit`, then fails with the message. The running one goes on, and the other user's run starts at once |

## Mentions on GitHub

Run live on 2027-01-02 on Docker Desktop with plain containers, Claude Code 2.1.296, a fake model API that runs the command in the request, and a fake GitHub (API
of apps, comments and pull requests, and git over HTTPS), in a separate Compose project with a copy of the `up` task and files in place of the keychain.
Not run against GitHub itself, and not with a real model.

| # | Drill | How | Result |
|---|---|---|---|
| G1 | No app | `up` as before, then a mention | The stack works as before. `503` after 7.0 s; the listener's log says that the gateway needs an app |
| G2 | Mention | A signed comment by someone with write access | `200` after 0.3 s, a run, and its result as a comment on the issue |
| G3 | Repeated | The same comment with another `X-GitHub-Delivery`; another one ten times at once | One run each, the others `duplicate` |
| G4 | Signature | None, and a wrong one | `401` |
| G5 | Who and what | Read access, no access, mention at the end, another repository, the app's own comment, an edited one | `refused` with the reason, no run |
| G6 | GitHub does not answer | `502`, `429`, and 8 s for each answer, while the permission is checked | `503` after 0.3, 0.5 and 5.4 s; no run |
| G7 | Hostile result | Mentions, an image, HTML, `Fixes #1` and a command for another bot | All of it as text in a code block, with a broken `@` |
| G8 | Token ends during a run | Tokens that are good for 12 s, and a run that waits 20 s between fetch and push | Three tokens; clone, push, draft pull request and its check all worked |
| G9 | Pull request | A mention on one from the same repository and on one from a fork | The agent got the commits of both. From the first it opened a draft into its branch. Pushes to the fork's and to an existing branch were refused |
| G10 | Lost answer | GitHub stores the comment and closes the connection | One comment; the second attempt found it |
| G11 | Gateway killed | `docker kill` after GitHub had the comment and before the database knew | One comment; the second attempt found it |
| G12 | Worker killed or stopped | During the run; before a run could start | Both runs `succeeded`, one comment each |
| G13 | Locked conversation | `403` for two attempts, then open | Posted by the third. The run's events say that it is tried again |
| G14 | No result | The agent ends without one | `The run failed. It has no result.` The run's error is not in the comment |
| G15 | From a sandbox | `GET` and `POST` for comments, permissions, installations and tokens at the gateway, and the listener's name | `403` for all eight; no connection to the listener |
| G16 | App not installed; broken key | Uninstall it; a key that is not one | The gateway says that the token is used, and mentions get `503`. With the broken key `up` fails and the gateway's log says why; without the app it works again |
| G17 | Requests for the config file | Count them over all runs | One per run, and one more per commit and gateway start |
| G18 | Secrets in logs | Search the logs of gateway, listener, worker and server for tokens and the key | 0 matches |
