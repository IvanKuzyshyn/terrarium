# sandboxd and agent image contract (v0)

`sandboxd` is the only process the container starts. The worker drives everything through it.

## Process

- Listens on `:7777`, plain HTTP on the internal `terrarium-sandbox` network.
- Reads `SANDBOXD_TOKEN` from its environment at startup, then **unsets it**. Child commands never
  inherit it. Every endpoint except `/healthz` requires `Authorization: Bearer <SANDBOXD_TOKEN>`
  (constant-time compare) → otherwise `401`. Other sandboxes share the network, so the token is
  what stops them from driving this one.
- Runs as the image's non-root user `agent` (uid 1000), `HOME=/home/agent`.
- Creates 32 threads at startup and keeps them, in both its init and its server process. Commands that
  use up the sandbox's process limit would otherwise crash it. They count towards that limit.
- Command state lives in memory plus log files under `/home/agent/.sandboxd/`. It does not need to
  survive a sandboxd restart (a container restart kills the commands too).

## Endpoints

| Method | Path | Behaviour |
|---|---|---|
| `GET` | `/healthz` | `200 {"ok":true}`, no auth |
| `PUT` | `/files?path=<abs>&mode=0644` | Write body to `path` (create parent dirs, atomic rename). `204` |
| `GET` | `/files?path=<abs>` | File bytes, `404` if missing, `400` if it is not a regular file |
| `GET` | `/snapshot` | The workspace and the transcripts as an uncompressed tar archive, see [Snapshots](#snapshots). If it cannot be completed, the connection breaks off |
| `PUT` | `/snapshot` | Replaces them with those of such an archive. `204`; `400` if the archive is not acceptable, and the content is incomplete then |
| `POST` | `/commands` | Body `{"id":"...", "argv":["..."], "env":{"K":"V"}, "cwd":"/home/agent/work"}`. Starts the command in its own process group, stdin `/dev/null`, stdout → `.sandboxd/<id>.out`, stderr → `.sandboxd/<id>.err`. **Idempotent by `id`:** if `id` exists, return its current status and start nothing. `200 Command` |
| `GET` | `/commands/{id}` | `200 Command`, `404` if unknown |
| `GET` | `/commands/{id}/logs?stream=stdout\|stderr&offset=N` | Body: bytes from `offset`, at most 1 MiB. Headers `X-Next-Offset: <n>`, `X-Command-State: running\|exited`. `404` if unknown |
| `POST` | `/commands/{id}/signal` | Body `{"signal":"TERM"\|"KILL"}`, sent to the process group. `204`; `409` if exited |

`Command`: `{"id":"...","state":"running"|"exited","exit_code":0|null,"started_at":"RFC3339","ended_at":"RFC3339"|null}`

Child env = sandboxd's env (minus `SANDBOXD_TOKEN`) + `env` from the request. `id` matches
`^[A-Za-z0-9._-]{1,128}$`. Paths must be absolute and clean.

A reader that sees `X-Command-State: exited` and gets an empty body at `X-Next-Offset` has read
all output (the state is captured after the process's pipes are closed and logs flushed).

## Agent image (`platform/images/agent/Dockerfile`, built from `platform/`; Claude Code and Codex versions from `mise.toml`)

- Base `node:24-bookworm-slim`; `git curl ca-certificates jq ripgrep python3 procps`.
- Pinned `@anthropic-ai/claude-code@2.1.296` and `@openai/codex@0.162.1`.
- `sandboxd` built from `platform/cmd/sandboxd` in a Go build stage (static).
- User `agent` uid/gid 1000, `HOME=/home/agent`, workdir `/home/agent/work`, `ENTRYPOINT ["/usr/local/bin/sandboxd"]`.
- `submit-result` built from `platform/cmd/submit-result` in the same stage.
- `/etc/claude-code/managed-settings.json`: denies `WebFetch` and `WebSearch` (defence in depth; the
  sandbox has no direct internet anyway) and sets the stop hook below. `/etc/codex/requirements.toml` sets
  the same hook for Codex.
- `install-browser` (`install-browser.sh`), see below.

## A headless browser

The image has no browser. `install-browser` unpacks Debian's `chromium-headless-shell`, its libraries and a font in
`/home/agent/.browser`, without root. It needs `deb.debian.org`, which only the sandbox `browser` allows, and
downloads about 155 MB, 530 MB unpacked. Snapshots leave it out, so a follow-up installs it again. The sandbox file's
instructions tell Claude Code about it; Codex does not get them, so mention `install-browser` in the prompt.

- **Playwright:** set `launchOptions.executablePath` to `/home/agent/.browser/chromium`. `npx playwright install`
  fails: its host redirects to `storage.googleapis.com`. Do not allow that one, because it serves the buckets of
  all Google Cloud customers, so an agent could upload data to a stranger's. Chromium is Debian's current version,
  not the one that the project's Playwright was made for. Tested with Playwright 1.66 and Chromium 156.
- **Limits:** use at most two workers. One needs about 105 processes and threads, four about 320, and with the 75 of
  the idle sandbox that is the sandbox file's `pids: 400`: with four workers, tests failed in plain containers. A small
  test uses about 0.7 GB under gVisor, four workers with large pages 1.7 GB.
- **`--no-sandbox`:** the `chromium` wrapper sets it, because Chromium's own sandbox needs user namespaces or a
  setuid helper, and sandboxes have neither. A page that exploits Chromium then controls everything in the
  sandbox, as any code that the agent runs does already, and it can read the gateway's placeholder credential. The
  boundary around that is gVisor and the gateway, not Chromium. In plain containers it is only the host's kernel.

Why not in the image: Debian's package adds 552 MB to the 1.54 GB for everyone.

## Submitting a result

`submit-result` reads one JSON object from stdin; [api.md](api.md#results) lists its fields. It checks the
object with `run.ParseResult` and then replaces `/home/agent/.terrarium/result.json` in one step. If
something is wrong, it exits with status 1, names every problem it found and leaves an earlier result as it is.
Unknown or repeated fields, invalid UTF-8 and control characters other than line breaks and tabs are refused.
A pull request is also checked on GitHub through the gateway ([api.md](api.md#pull-requests)).

After the agent has exited, the worker reads the file with `GET /files`, at most 256 KB of it, and applies
the same checks. The command is only a convenience for the agent, which can write the file itself.

The agent learns about the command in three ways, none of which changes the user's prompt:
- the format, in `~/.claude/CLAUDE.md` or `~/.codex/AGENTS.md`;
- a reminder in the system prompt (`--append-system-prompt`, `developer_instructions`);
- a stop hook, `submit-result stop-hook`: if the agent wants to finish without a result, it is sent back
  once with the format. Claude Code prints this message, so the timeline shows it; Codex does not.

## Snapshots

Code: `platform/internal/snapshot`. An archive holds `work`, `.claude/projects` and `.codex/sessions` from
`/home/agent`, and nothing else. So the submitted result, `sandboxd`'s logs, shell profiles and the agents'
settings stay behind.

- **Kept:** files, directories and symbolic links with permissions and modification times (whole seconds).
  Links are never followed, and hard links become separate files.
- **Left out:** sockets, pipes, devices, setuid bits, and files that the user `agent` itself cannot read.
- **Changes meanwhile:** processes that outlive the agent can still write. A file that shrinks is filled up
  with zeros, one that grows is cut, and files can be from slightly different moments.

The worker trusts none of it. It reads the stream, refuses every path, type or size that `sandboxd` would not
send, overwrites the run's secrets with `x`, compresses the rest into a temporary file and uploads that to
`runs/<run id>/<sha256>.tar.gz` in one request. The secrets are the gateway secret, also as Basic
authentication, and the `sandboxd` token. It saves at most two snapshots at once, so it needs up to 2 GiB of
temporary disk space.

For a restore the worker checks the checksum of the whole archive before it sends any of it to the new
sandbox, whose `sandboxd` unpacks it. All checks are repeated there, and each of the three directories is
opened with Go's `os.Root`, so that neither a path nor a link leads out of it. An empty archive empties the three
directories, which a follow-up uses when a restore has failed halfway.

Every hour the worker deletes the objects that are older than 30 days or that no run refers to, for example
from a worker that died between the upload and recording it.

## How the worker runs it

- `docker create` with: `--runtime` `runsc` or, with the unsafe setting, `runc`; `--read-only`, tmpfs `/tmp`, a per-run volume at `/home/agent`,
  `--cap-drop ALL`, `--security-opt no-new-privileges`, `--pids-limit` (under gVisor 8 times
  the configured `pids`, with `--ulimit nproc` at `pids`), CPU/memory limits, network
  `terrarium-sandbox` only, `--add-host` for the gateway's fixed address, name `terrarium-sbx-<run-id>`, labels `terrarium.managed` and
  `terrarium.instance`, env `SANDBOXD_TOKEN` + harness env.
- Because `/home/agent` is a fresh volume, sandboxd must create `/home/agent/.sandboxd` and
  `/home/agent/work` at startup.
- The command ids are `clone`, `setup-1`, `setup-2` and so on for the
  [setup commands](../operations.md#setup-commands), and `agent`. Follow-ups also use `transcript`, which looks for the earlier
  conversation, and `branch`, which checks out the earlier branch. Every attempt starts them by these ids, so a worker
  that takes over attaches to the running process instead of starting a second one. The log offsets are
  stored in Postgres together with the events read up to them.
- `clone` runs `git clone --filter=blob:none`: all commits, branches and tags, but of the files only the versions
  that are checked out. git downloads others when a command needs them, and the agent's instructions have a command
  that gets all versions of a file at once. Snapshots keep such a clone as it is, so git in a follow-up downloads
  what is missing with the new run's credentials. Workspaces from before this have only the latest commit; the
  instructions of their follow-ups say how to get the others.
- The container is never restarted once the agent has started. If it is gone, the run fails.
