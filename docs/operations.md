# Operating Terrarium

Reference for whoever runs a deployment. Start with the [quick start](../README.md#quick-start).

`mise tasks` lists all commands. Settings go to `mise.local.toml`, which git ignores, and apply after the next `mise run up`:

```bash
mise set --file mise.local.toml TERRARIUM_MAX_RUNS=1
```

## Addresses

| Address | What |
|---|---|
| http://127.0.0.1:3000 | Web UI |
| http://127.0.0.1:8080 | [HTTP API](contracts/api.md), with interactive docs at `/docs` and the spec at `/openapi.yaml`; [MCP](contracts/mcp.md) at `/mcp` |
| http://127.0.0.1:8233 | Temporal UI, without a login. A run's workflow has the run's id |
| http://127.0.0.1:8090 | Listener for [webhooks](#webhooks), only if a trigger uses them |
| `127.0.0.1:7233` | Temporal API, without a login |
| `127.0.0.1:55432` | Postgres, with a fixed password |

Never publish these ports on a public interface: there is no HTTPS, so passwords and tokens would be
readable on the way.

## Credentials

```bash
mise run credentials
```

Pick what you have and paste each key. They go to the macOS keychain, and from there only to the
gateway. After changing one, run `mise run up` again.

| Credential | Enables | Without it |
|---|---|---|
| [Anthropic API key](https://platform.claude.com/settings/keys) | Runs with `"harness": "claude-code"` | Those runs fail with an error naming the missing key |
| [OpenAI API key](https://platform.openai.com/api-keys) | Runs with `"harness": "codex"` | Same, for Codex runs |
| [GitHub fine-grained token](https://github.com/settings/personal-access-tokens/new), see [GitHub](#github) | Agents pushing branches and opening draft PRs; private repositories | Public repositories still clone; pushes and PRs are refused |
| GitHub App, see [Starting runs from GitHub](github-app.md) | The same as the token where it is installed, and runs that are started by comments | No such runs |
| Secret of a trigger, see [Webhooks](#webhooks). Not for the gateway, but for the listener | Senders that start runs | The triggers that use it refuse all requests |

Every model request is billed to these keys. Also set a monthly spend limit in the vendor's console.

**Codex is experimental.** It is covered by tests against a fake OpenAI API, but has not been run with
a real key.

## Sandbox runtime

Sandboxes run under [gVisor](https://gvisor.dev), which keeps agents away from the
host's kernel. The worker refuses to start without it.

### macOS

Docker Desktop has no gVisor, so `mise run vm-create` creates a Linux VM that has it. It downloads about 1 GB the first
time and then takes under a minute. It writes `DOCKER_HOST` to
`mise.local.toml`, so only this checkout uses the VM; your Docker context does not change. The stack's
ports open on the Mac's 127.0.0.1 only, and the VM sees no files of the Mac.

- **After restarting the Mac**, run `mise run vm-create` again to start the existing VM, then
  `mise run up`. `limactl stop terrarium` stops the VM and keeps the data.
- **Memory:** the VM has 4 CPUs and 8 GB, and holds on to all 8 GB until it stops. The idle stack needs
  about 1.3 GB and each run may use up to 4 GB, so for two heavy runs at once, the default limit, give it more: stop it,
  then `limactl edit --memory 12 terrarium`.
- **Disk:** about 10 GB after the first `mise run up`, growing to at most 40 GB, plus 1 GB for the download.
- **Removing it:** `mise run vm-delete` asks first, because it also deletes the database: all users, runs
  and their history.
- **If you used Docker Desktop before**, run `mise run down` before `vm-create`, or the ports clash, and
  delete `TERRARIUM_SANDBOX_RUNTIME` from `mise.local.toml`. Existing users and runs are not moved.

### Plain containers

To use plain containers on Docker Desktop instead of the VM, accept the weaker isolation once:

```bash
mise set --file mise.local.toml TERRARIUM_SANDBOX_RUNTIME=unsafe-runc
```

On Docker Desktop an escape from a plain container ends in Docker's VM, next to all your other
containers; on Linux it ends on the host. The web UI marks every run that used a plain container.

### Linux

No VM is needed: [install gVisor](https://gvisor.dev/docs/user_guide/install/), run
`sudo runsc install` and restart Docker. `mise run credentials` works only on macOS. On Linux, set `TERRARIUM_ANTHROPIC_API_KEY`,
`TERRARIUM_OPENAI_API_KEY` and `TERRARIUM_GITHUB_TOKEN` in the environment of `mise run up`; without them the stack starts, but
runs fail.

## GitHub

Runs can use only the repositories you list, public ones included. The list is empty at first:

```bash
mise set --file mise.local.toml TERRARIUM_GITHUB_REPOS=octocat/Hello-World,expressjs/cors
```

Separate them with commas, and run `mise run up` after a change. Without a GitHub token this is all you need
to clone public repositories.

The token is used for public repositories too, so an expired or revoked one makes every clone fail with
`Authentication failed`.

To let agents push and open draft pull requests, create a [fine-grained
token](https://github.com/settings/personal-access-tokens/new) and store it with `mise run credentials`:

- **Repository access:** only the repositories on your list that agents should change.
- **Permissions:** *Contents* and *Pull requests*, both read and write. GitHub adds *Metadata*, read-only.
  Nothing else, above all not *Workflows*: with it, an agent could push a workflow that runs with the
  repository's secrets.
- **All users act through this one token.** Every user of this deployment can have agents read and change
  these repositories, whatever access they have themselves, and GitHub shows the token's owner as the
  author of every pull request. A separate GitHub account for it makes this visible.

A run can push only to new branches of its own, `terrarium/<run-id>/...`, and a follow-up also to the branch of the run it
continues. It can open only draft pull requests from them. It cannot merge, approve or change a pull request. Still protect important branches on GitHub:
this keeps them safe if the gateway has a bug or the token leaks. Workflows that start on a push or a pull
request also run for the agent's code, so check what they can access. Private repositories need a GitHub
plan that has draft pull requests.

**A GitHub App instead of the token.** It acts under its own name, and lets people start runs by comments. Where it is installed it is used
instead of the token: [Starting runs from GitHub](github-app.md).

If you stored your `gh` login's token with an earlier version, replace it: it reaches all your repositories.

## Users

There is no sign-up and no default password. Whoever can use Docker on the machine manages the users:

| Command | Effect |
|---|---|
| `mise run users add bob` | Prints the password once. `add --admin` makes an admin |
| `mise run users reset-password bob` | Prints a new password once and ends bob's web sessions |
| `mise run users disable bob` | Ends bob's web sessions and deletes bob's API tokens |
| `mise run users enable bob` | Lets bob log in again |
| `mise run users list` | Lists all users |

If an account may be compromised, disable it, enable it and reset the password: a reset alone leaves API
tokens working.

Every user can see every run. Only the user who started a run and admins can cancel it, follow up on it or download its
snapshot; if a [trigger](#triggers) started it, only admins can. A follow-up belongs to whoever starts it: an admin who continues someone else's run pays for it from their own
daily limit. An admin cannot manage users in the web UI or the API.

Users change their password and manage their API tokens in the web UI under **Account**.

**Another host name.** Login works only on `localhost` and the loopback addresses. To reach the web UI by another
name, for example over a private network, add it to the comma-separated `TERRARIUM_LOGIN_ALLOWED_HOSTS`. The
list keeps a malicious website that points its own name at 127.0.0.1 (DNS rebinding) from trying
passwords through your browser.

## Limits

| Setting | Default | Limits |
|---|---|---|
| `TERRARIUM_MAX_RUNS` | 2 | Runs at work at once, of all users. Others wait in a queue and start in order. Each may use 4 GB of memory |
| `TERRARIUM_USER_DAILY_LIMIT_USD` | 10 | What the runs that a user starts on one day (UTC) may cost. Then the user cannot start more until midnight UTC, and the user's queued runs fail |
| `daily_cap_usd` in a [trigger file](#triggers) | 10 | What the runs of that trigger may cost per day, apart from the users' limits. Events over it start no run |
| `limits` in a [sandbox file](#sandboxes-and-network-policies) | $2, 30 minutes | Each run |

Admins have the same daily limit. It can be exceeded by one run's cost limit and a few requests; the
[contract](contracts/api.md#daily-limit) has the worst case.

## Sandboxes and network policies

A run names the sandbox it works in. There is one YAML file per sandbox and per network policy, and its name without
`.yaml` is the name to use. These are shipped, in `platform/config`:

| Sandbox | For | Hosts |
|---|---|---|
| `default` | Most tasks | The npm and PyPI registries (policy `package-registries`) |
| `explore` | Reading a public repository; lower limits | None |
| `browser` | Tests in a headless browser | The registries and `deb.debian.org` (policy `browser`) |

### Your own

Put your files in `~/.terrarium/config`, not in the checkout, so that upgrades leave them alone. For example,
`~/.terrarium/config/sandboxes/tools.yaml`:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/IvanKuzyshyn/terrarium/main/docs/schemas/sandbox.json
image: terrarium-agent:local
resources: { cpus: 2, memory_mb: 4096, pids: 400 }
network_policy: npm-and-docs
guard: monitor
limits: { max_agent_steps: 50, token_budget: 2000000, cost_usd: 2, ttl_seconds: 1800 }
setup:
  - npm install --prefix ~/tools prettier
  - test ! -f package-lock.json || npm ci
```

and `~/.terrarium/config/network-policies/npm-and-docs.yaml`:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/IvanKuzyshyn/terrarium/main/docs/schemas/network-policy.json
extends: [npm@1]
allow: [docs.npmjs.com]
```

Then check them, and restart to use them:

```bash
mise run config-check
mise run up
```

`up` copies the files into the image that the server, worker and gateway share. If one is wrong, it stops before it touches the
running stack.

- **Same name as a shipped file:** yours replaces it as a whole. Later changes to the shipped one do not reach you, and a
  replaced policy also applies to the shipped sandboxes that use it and to policies that extend it. `config-check` lists which
  files are in force. [Versioned policies](#network-policies) cannot be replaced.
- **Runs keep the settings they were created with**, queued ones too. Only the [repository's file](#config-files-of-repositories) is
  applied when a run starts, with your files as they are then. A follow-up is a new run: it uses the files as they are then, and is
  refused if the sandbox is gone.
- **Another directory**, such as a git repository of yours: set `TERRARIUM_CUSTOM_CONFIG_DIR` to its absolute path.
- **No secrets.** The files end up in the image, and setup commands in the events of every run.
- **In CI**, with Go and without Docker, from `platform/` of a checkout:
  `go run ./cmd/terrarium config check config /path/to/your/files`.

### Fields

All fields are required, except where it says optional. Unknown keys are errors.

| Sandbox | |
|---|---|
| `image` | Docker image. It needs all that `terrarium-agent:local` has, so build yours from that one |
| `resources` | `cpus`, `memory_mb` and `pids`. `pids` counts threads too. Under gVisor each process costs about 4 MB of memory, and running out of it ends the sandbox |
| `limits` | `max_agent_steps` (Claude Code only), `token_budget`, `cost_usd`, `ttl_seconds` |
| `guard` | What happens when tool output looks like a prompt injection: `off`, `monitor` (only recorded) or `block` (the model request is refused) |
| `network_policy` | Optional. Without one, the sandbox reaches only the model API and the run's repository, through the gateway |
| `setup` | Optional. Commands that prepare the sandbox, see below |
| `instructions` | Optional. Added to the system prompt, for Claude Code only |

The runtime is not among them: `TERRARIUM_SANDBOX_RUNTIME` sets it for the whole deployment, so that no single file can weaken the
isolation.

### Network policies

A sandbox without a network policy reaches no host. With one, it reaches the hosts that the policy allows, on port 443. All three
fields are optional:

| Network policy | |
|---|---|
| `extends` | Names of other policies. All their rules apply too, and those of the policies that they extend |
| `allow` | Hosts that can be reached |
| `deny` | Hosts that cannot be reached. `deny` always wins, wherever it is: in this policy, in one that it extends or in one that extends it |

Write host names in full and in lower case, without port, scheme, wildcard or IP address. A name does not include its
subdomains, in `deny` too. An unknown name in `extends` and a policy that ends up extending itself are errors.

This policy, for example, allows npm and PyPI, and no policy that extends it can allow `example.com`:

```yaml
extends: [npm@1, python@1]
deny: [example.com]
```

**Shipped policies.** Those with a version in their name never change their hosts. If a registry needs other hosts one day, there
will be a new version, and you choose when to use it. Names with `@` are kept for them: a file of yours with such a name is an error.
`package-registries` and `browser` have no version and can change with an upgrade.

| Policy | Hosts | For | Also allows |
|---|---|---|---|
| `npm@1` | `registry.npmjs.org` | `npm install`, `npm audit` | Publishing packages, with any npm token that gets into the sandbox |
| `python@1` | `pypi.org`, `files.pythonhosted.org` | `pip install` | Some other sites on the same CDN, GitHub Pages among them. Not publishing, which needs `upload.pypi.org` |
| `go@1` | `proxy.golang.org`, `sum.golang.org` | `go mod download`, with the checksum database | **Other Google services, Cloud Storage among them, where anyone can store data.** And the mirror contacts the server of any module path it is asked for |

The last column is about programs that set out to do this, such as an agent that follows injected instructions. The gateway sees only
the host's name, not the request. See [Allowed hosts on shared CDNs](threat-model.md#allowed-hosts-on-shared-cdns). That is why no shipped
sandbox uses `go@1`.

**Limits of `go@1`.** The mirror redirects to `storage.googleapis.com` for modules of more than about 10 MB and for Go toolchains. The
policy does not allow that host, and no setting avoids it with this mirror, so these downloads fail with `Forbidden`. Commit large
modules with `go mod vendor` or put them into your image, which needs Go anyway. The image's Go must be at least as new as
`go.mod` asks; with `GOTOOLCHAIN=local` the error says so. `/tmp` allows no programs, so `go run` and `go test` need `GOTMPDIR` set to
a directory in `/home/agent`.

**GitHub.** `github.com` and its subdomains in `allow` are an error. git and pull requests work without them, through the gateway, which
allows only the run's repository. With the host allowed, an agent could use any repository that it has credentials for, also those
of an attacker in an injected instruction, and send data there. `raw.githubusercontent.com` and the other hosts of `githubusercontent.com` can be allowed: they
only serve files, but those of any repository.

**Can a sandbox reach a host?** This answers it, with the file and line that decide and what else the host allows:

```bash
mise run config-check --sandbox browser --host pypi.org
```

Without `--sandbox` it is about `default`. Each run shows its policy and hosts and all blocked attempts in the web UI, under
**Network**.

### Setup commands

They run in the sandbox before the agent, one after the other, each with `bash` in the working directory `/home/agent/work`, where
the repository is.

- **They can do what the agent can:** the same user, network policy and placeholder credentials. Only `/home/agent` and `/tmp` are
  writable. Variables and `cd` do not carry over to the next command or the agent.
- **Their output is in the run's events.** If a command fails, the run fails with its number, its exit code and its last error
  line. A command with several lines or a pipe fails as soon as one part does (`bash -e -o pipefail`).
- **They count toward the run's time limit.** The agent's spending limits are not affected.
- **They run again in every follow-up**, because only the workspace is restored and not what was installed elsewhere. They then find
  the workspace as the earlier run left it, so write them so that they can be repeated.
- **If a run is cancelled or times out meanwhile**, it ends at once, and the command ends with the sandbox. A worker that restarts
  goes on with the running command and does not start it again.

### A headless browser

With `"sandbox": "browser"` the agent can test web pages in a headless Chromium, for example with Playwright. It
downloads the browser first, which takes up to a minute; see
[A headless browser](contracts/sandboxd.md#a-headless-browser).

## Config files of repositories

A repository can carry a file `.terrarium.yaml` in its root directory. It chooses a sandbox and a network policy among those that you
allow, and blocks more hosts. It can take network access away from a run, but never add any to what you allow.

### What repositories may choose

Nothing, until you list it in `~/.terrarium/config/repositories.yaml`:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/IvanKuzyshyn/terrarium/main/docs/schemas/repositories.json
sandboxes: [explore, tools]
network_policies: [npm@1]
```

Both fields are optional. Check the file and put it to use as [your other files](#your-own). It applies to all repositories in
`TERRARIUM_GITHUB_REPOS`.

- **Offering a sandbox offers all of it:** its hosts, image, setup commands, resources and time limit. A repository that
  chooses it gets those also where `default` allows less. Only `cost_usd` and `token_budget` stay those of `default` if they are lower.
- **Offering a network policy is harmless.** A run reaches only hosts that both the policy and its sandbox allow.
- **Who decides:** everyone who can merge to the repository's default branch.

### The repository's file

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/IvanKuzyshyn/terrarium/main/docs/schemas/repository.json
sandbox: tools
network_policy: npm@1
deny: [docs.npmjs.com]
```

| Field | All are optional |
|---|---|
| `sandbox` | The sandbox for runs that name none |
| `network_policy` | The run reaches only hosts that this policy and the sandbox's own both allow |
| `deny` | Hosts that the run cannot reach. Needs no permission. Exact names, as in a [network policy](#network-policies) |

- **A sandbox named in the request wins** over the file's, and so does the one in a [trigger file](#triggers). `network_policy` and
  `deny` apply to these runs too.
- **Only the default branch counts.** Terrarium reads the file from GitHub when the run starts, before there is a sandbox. A
  change in a pull request, on another branch or by the agent has no effect until it is merged, and never on a run that has started.
- **A queued run** gets the file as it is when the run starts, not when it was created. So does a follow-up, which is a new run.
- **The run page** shows the commit under **Details** and **Network**, and links to the file.
- **It cannot block** the model API and the run's own repository, which go through the gateway.

**If something is wrong, the run fails** and says why; it never goes on without the file. Without a file, your settings apply.

| Error | Cause |
|---|---|
| `.terrarium.yaml at commit <sha>: line 2: image: unknown key, ...` | The file is invalid. An empty file is too; `{}` is valid |
| `... line 1: sandbox: "x" is not a sandbox that repositories may choose here, only: ...` | It is not in `repositories.yaml`, or not anymore. It fails also where the request names a sandbox |
| `... is not a regular file, ...`, `... is larger than 16 KB`, `... must be renamed` | A symbolic link, directory or submodule; a large file; the name `.terrarium.yml` |
| `repository owner/name does not exist, or this deployment cannot read it` | A wrong name, or a private repository that the GitHub token does not include |
| `the repository's config file could not be read: ...` | GitHub did not answer or refused. Terrarium tries for about a minute first, up to five if GitHub does not answer at all |

**Without a GitHub token**, GitHub allows 60 API requests per hour from your IP address. A run needs one, and up to two more
after each new commit, so at least 20 runs with a repository can start per hour. With a token it is 5,000 requests.

**Check a file before you merge it**, for example in CI, with Go and without Docker, from `platform/` of a checkout of Terrarium:

```bash
go run ./cmd/terrarium config check --repository /path/to/.terrarium.yaml
```

This checks the format. To check also whether the choices are allowed, add the directories with the deployment's files:
`config /path/to/your/files`.

## Triggers

A trigger starts a run when something happens outside Terrarium. There is one YAML file per trigger, in the directory `triggers`
next to [your other files](#your-own), and it is checked and put to use in the same way. None is shipped.

Events come from a source. There are [`webhook`](#webhooks), [`github`](github-app.md) and [`schedule`](#schedules); developers can
[add others](trigger-sources.md). A file looks like this:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/IvanKuzyshyn/terrarium/main/docs/schemas/trigger.json
source: webhook
secret: ci
filter:
  conclusion: failure
  branch: [main, release]
  actor: { not_in: [dependabot] }
run:
  sandbox: default
  repo: octocat/Hello-World
  harness: claude-code
  prompt: Find out why the build failed.
daily_cap_usd: 5
```

| Field | |
|---|---|
| `source` | Where events come from: `webhook`, `github` or `schedule` |
| `github` | Which comments start runs. Only for the source `github`, which requires it, and `run.repo` too |
| `schedule` | When to start runs. Only for the source `schedule`, which requires it |
| `secret` | Name of the secret with which senders prove who they are. Required if the source has senders. Never put the secret itself in the file |
| `filter` | Optional. Without one, every event starts a run |
| `run` | `sandbox`, `harness` and `prompt`, and optionally `repo` and `model` |
| `daily_cap_usd` | Optional, 10 by default. See [Limits](#limits) |

**The filter** names fields of the event, nested ones with dots. Each must have the given value, one of a list, or with
`not_in` none of a list, and all conditions must be met.

- Values are texts, whole numbers or `true` and `false`. They are compared as text, with upper and lower case: `5` is the same as
  `"5"`.
- A field that is missing, `null`, a list, an object or a fraction never meets a condition, **not even `not_in`**. So a typo in a
  field name starts no run instead of too many.
- A name that itself has a dot cannot be used.

**What runs do with an event:**

- The agent gets it as a file, which its prompt calls data. Only from a [comment on GitHub](github-app.md#what-starts-a-run) whose author can
  write to the repository does the author's own text become part of the prompt.
- It is untrusted: whoever can cause an event can write to your agent, so give the trigger a sandbox
  and a repository that you would give to a stranger's text. It cannot change the sandbox, network policy, repository or prompt.
- The run belongs to the trigger. Everyone can see it, and only admins can cancel it, follow up on it or download its snapshot.
- The limit of concurrent runs applies to the runs of triggers and users together.
- `repo` must also be in `TERRARIUM_GITHUB_REPOS`. `config-check` does not know that setting: events are logged as `refused` then.

**Why did nothing start?** In the web UI, open **triggers** in the line under **Runs**. Each event from a known sender is listed there with
the reason ([contract](contracts/api.md#triggers)). Requests with wrong credentials are not.

Triggers work only while Terrarium runs. Removing a file stops the trigger; its runs, queued ones too, go on.

### Schedules

Schedules start runs at planned times. This file, `triggers/dependencies.yaml`, starts one at 06:30 on every weekday:

```yaml
source: schedule
schedule:
  cron: "30 6 * * 1-5"
  time_zone: Europe/Berlin
run:
  sandbox: default
  repo: octocat/Hello-World
  harness: claude-code
  prompt: Update the dependencies, run the tests and open a draft pull request.
daily_cap_usd: 5
```

| `schedule` | |
|---|---|
| `cron` | Five fields: minute, hour, day of month, month, day of week (0 is Sunday). Each is `*`, a number, a range `1-5`, a step `*/15` or a list of them with commas; months and days also have names like `jan` and `mon`. Put it in quotes, because YAML does not accept a `*` at the start |
| `time_zone` | Optional, `UTC` by default. A name like `Europe/Berlin` |
| `paused` | Optional. `true` starts no runs until you remove it |

Like all files, they take effect with `mise run up`, which also warns if `repo` is not in `TERRARIUM_GITHUB_REPOS`. The agent gets the planned time as its event:
`{"planned_at":"2027-01-04T06:30:00+01:00","time_zone":"Europe/Berlin"}`.

- **One run at a time.** If a run of the trigger is still queued or running at the next time, no other one is started, and the log of
  deliveries says `skipped`. A follow-up by an admin does not count: it is the admin's run.
- **After downtime, a missed schedule runs once**, no matter how many times it missed in up to a year. It starts as soon as Terrarium
  is up, and `planned_at` is the first time it missed. The log does not list the others. If a run is still
  recorded as active then, the missed one waits up to two minutes to see whether that is so, and is then `skipped`.
- **A missed time counts only for the schedule that missed it.** If you add, change or unpause a schedule while Terrarium is down, it
  starts with its next time. Changing something else in the file, such as the prompt, does not matter.
- **Over the daily cap**, the time is logged as `over_cap` and not made up for.
- **Not both kinds of day.** Cron programs disagree on what it means if the day of the month and the day of the week are both set, so that
  is an error. One of them must be `*`.
- **Check the minute.** `* 6 * * *` means every minute from 06:00 to 06:59, not once at 06:00. Terrarium does not refuse this: only one run
  works at a time, and the daily cap limits what they cost.

**Daylight saving time.** A time that the clock skips in spring does not happen on that day. In autumn, when an hour comes twice, a
time in it happens once or twice, depending on the time zone: `30 2 * * *` once in Berlin, but `30 1 * * *` twice in New York. Schedules with
several times an hour can pause for more than an hour then. To avoid all this, use `UTC` or another hour.

Temporal keeps the schedules. Do not pause or change them in its web UI: Terrarium does not notice. If you delete one there, the next
start of the worker makes it again. Schedules that you made yourself in the same Temporal are left alone.

### Webhooks

With `source: webhook`, everything that can send JSON over HTTP can start a run. Senders use
`POST http://127.0.0.1:8090/triggers/<name of the trigger>`.

**1. Choose a secret** of at least 32 characters. This puts a new one on the clipboard:

```bash
openssl rand -hex 32 | tr -d '\n' | pbcopy
```

**2. Store it** with `mise run credentials`, under **Secret of a trigger**: enter the name that the trigger file uses, such as `ci`, and
paste the secret. It goes to the keychain, and from there only to the listener. Give the sender the same secret.

**3. Write the trigger file**, run `mise run up`, and send an event. With a file `ci-failed.yaml` like the one above:

```bash
SECRET="$(security find-generic-password -a "$USER" -s terrarium-trigger-ci -w)"
curl --fail-with-body http://127.0.0.1:8090/triggers/ci-failed \
  -H "Authorization: Bearer $SECRET" -H "Idempotency-Key: try-$(date +%s)" \
  --data-binary '{"conclusion":"failure","branch":"main","actor":"octocat"}'
```

`up` warns about secrets that are missing or too short, whose triggers then refuse all requests, and about repositories that are not in
`TERRARIUM_GITHUB_REPOS`. If no trigger uses webhooks, the listener does not run and its port is closed.

**Without a keychain**, set `TERRARIUM_TRIGGER_SECRETS` in the environment of `mise run up`, with a line `name=value` for each secret.
It then replaces all secrets from the keychain. Do not write it to a file in the checkout.

#### How senders prove who they are

The trigger file needs no setting for it: a request with a `webhook-signature` must have a valid one, and any other needs the token. Both use the
same secret.

| | Bearer token | Signature |
|---|---|---|
| Headers | `Authorization: Bearer <secret>` | `webhook-id`, `webhook-timestamp` and `webhook-signature`, as in [Standard Webhooks](https://www.standardwebhooks.com) |
| For | curl, CI jobs, Alertmanager and most tools with a field for a token or header | GitLab (**Signing token**) and other tools that follow the standard |
| Whoever reads a request | Has the secret and can send any event | Can only repeat that request, for 5 minutes, and that starts no second run |

- The signature is `v1,` and the base64 of HMAC-SHA256 over `<webhook-id>.<webhook-timestamp>.<body>`. The time is in seconds and may be off by 5
  minutes, so the sender's clock must be right.
- A secret that starts with `whsec_` is base64, as the standard says: its decoded bytes are the key. Any other is used as it is.
- **GitHub's own webhooks do not work here**: they use another signature, which does not cover the event's id. For comments there is the source
  [`github`](github-app.md). For other events, let a [workflow](#example-a-failed-job-in-github-actions) send them.

To sign with a secret that does not start with `whsec_`:

```bash
ID="signed-$(date +%s)"
TIME="$(date +%s)"
BODY='{"conclusion":"failure","branch":"main","actor":"octocat"}'
SIGNATURE="$(printf '%s' "$ID.$TIME.$BODY" | openssl dgst -sha256 -hmac "$SECRET" -binary | base64)"
curl --fail-with-body http://127.0.0.1:8090/triggers/ci-failed --data-binary "$BODY" \
  -H "webhook-id: $ID" -H "webhook-timestamp: $TIME" -H "webhook-signature: v1,$SIGNATURE"
```

#### When two requests are the same event

Each event starts at most one run, however often it is sent. Its id decides:

| Request | Id |
|---|---|
| Signed | `webhook-id` |
| With a token | `Idempotency-Key`. It must be new for each event and the same when that event is sent again. Never configure a fixed value |
| With a token, without that header | A hash of the body |

**Without an id, the same body is the same event, forever.** So put something into it that differs each time, such as a build number or the time of the
event. And if the sender changes the body when it tries again, for example with the time of sending, each attempt is an event of its own.

#### Answers

| Status | Meaning |
|---|---|
| `200` | The event is in the [delivery log](contracts/api.md#triggers). `outcome` says what became of it, such as `started` or `filtered`, `reason` why there is no run, and `run_id` which run it has. **`200` does not mean that a run started** |
| `401` | Unknown trigger, wrong or old credentials, or a secret that is not set. Not in the log |
| `408` | The request took longer than 10 seconds |
| `413` | Larger than 1 MiB. Events may have 256 KB; those in between are logged as `refused` |
| `429` | The trigger has had 60 requests at once and more than one per second since. Try again after `Retry-After` |
| `503`, or no answer | The event was not stored. Send it again, with the same id |

Requests without valid credentials do not count toward `429`, so strangers cannot use up what a trigger accepts. If more than 256 of their
connections are open, the oldest is closed for each new one.

#### Example: a failed job in GitHub Actions

Put the secret into the repository's Actions secrets as `TERRARIUM_WEBHOOK_SECRET`, and add a job to the workflow that runs if another one,
here `test`, has failed:

```yaml
  ask-terrarium:
    needs: [test]
    # Workflows from forks do not get the secret.
    if: failure() && github.event_name == 'push'
    runs-on: ubuntu-latest
    steps:
      - env:
          SECRET: ${{ secrets.TERRARIUM_WEBHOOK_SECRET }}
        run: |
          jq -n '{conclusion: "failure", workflow: env.GITHUB_WORKFLOW, branch: env.GITHUB_REF_NAME, commit: env.GITHUB_SHA,
            actor: env.GITHUB_ACTOR, run: env.GITHUB_RUN_ID}' |
          curl --fail-with-body --connect-timeout 10 --retry 5 --retry-all-errors https://hooks.example.com/triggers/ci-failed \
            -H "Authorization: Bearer $SECRET" -H "Idempotency-Key: $GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT" --data-binary @-
```

The agent cannot read the job's log on GitHub. It has the repository, so ask it to check out the commit and repeat the tests, or put the
relevant part of the log into the event.

**GitHub's servers cannot reach a listener on 127.0.0.1**, and neither can any other service on the internet. To try it with a local Terrarium:

- Run the commands of the job yourself, with `http://127.0.0.1:8090`.
- Or let a tunnel, such as `cloudflared tunnel --url http://127.0.0.1:8090` or `ngrok http 8090`, give the listener a public HTTPS address, and use that in the
  workflow. The tunnel must lead to port 8090 only. The other ports have logins for people, or none at all.

On AWS the listener can have [a host name of yours](aws.md#webhooks). Anywhere else put a proxy with HTTPS before it, which also limits the
connections it accepts: over plain HTTP, everyone on the way could read the token.

## Snapshots

The owner of a run and admins can download its snapshot in the web UI, under **Details**, or from
`GET /runs/<id>/snapshot`. **Do not trust what is in it:** an agent wrote it, links in it can point outside the directory
you unpack it in, and git hooks, project settings and scripts can run commands. Unpack it in an empty directory
inside a container or VM.

Snapshots of ended runs go to `storage`, a local S3-compatible service
([VersityGW](https://github.com/versity/versitygw)) without a published port. Each can take up to 1 GiB for 30
days. If it is down, runs work as usual and only their snapshots are missing. The server reads them for downloads through
`storage-read`, a second, read-only service on the same files with its own key.

To use Amazon S3 instead, set
`TERRARIUM_SNAPSHOT_ENDPOINT` to an empty value, and `TERRARIUM_SNAPSHOT_BUCKET` and
`TERRARIUM_SNAPSHOT_REGION`; the credentials then come from the instance's role. The server only needs
`s3:GetObject`; the worker also writes, lists and deletes. Never share a bucket between two
deployments: each deletes the snapshots it does not know.

## Temporal's database

Temporal keeps its state in two databases, `temporal` and `temporal_visibility`, on the same
Postgres server. `mise run up` creates and upgrades them, also on an existing volume. To put them on
another server, set `TERRARIUM_TEMPORAL_DB_HOST`, `_PORT`, `_USER` and `_PASSWORD`; the user must be
allowed to create databases.

## Upgrading from a version without GitHub Apps

- Nothing changes without an app. `mise run up` adds two tables to the database.
- If you start the gateway with Compose and not with `mise run up`, set `TERRARIUM_GITHUB_APP_PRIVATE_KEY`, which may be empty.

## Upgrading from a version without config files of repositories

- Nothing changes for repositories without a `.terrarium.yaml`, except that every run with a repository now asks GitHub for the file
  when it starts, and fails if GitHub cannot be reached. Consider [a token](#github) if you have none and start more than 20 such runs per hour.
- If a repository already has a file with this name for something else, its runs fail until it is renamed.
- Follow-ups of older runs keep the earlier run's sandbox.

## Upgrading from a version without `extends`

Your sandboxes and network policies work as before, with one exception: a policy that allows `github.com` or one of its subdomains is now
an error, and `mise run up` stops until you [remove it](#network-policies). Runs that exist already keep what they were created with.

## Upgrading from a version with presets

Presets are called sandboxes now, and `platform/config/presets.yaml` is gone.

- **If you changed `presets.yaml`**, save a copy and undo the change before `git pull`, or git refuses. Then make a [file of your
  own](#your-own) for each preset you changed or added. There are no common defaults anymore: each file is complete. `network.allow`
  becomes a network policy, and `max_agent_steps` must be more than 0.
- **API and MCP clients:** `preset` is now `sandbox`, in requests and answers, and `GET /presets` is `GET /sandboxes`. Requests with
  `preset` get `400`. Shipped names and settings are the same.
- **Existing runs** keep their settings, and active ones go on. Follow-ups need a sandbox file with the name of the old preset.
- `TERRARIUM_PRESETS_FILE` no longer has an effect.

## Upgrading from a version without passwords

`mise run up` ends every login and API token from before. Nobody
can log in until you run `mise run users add <name>` for them, with `--admin` for yourself; `up` lists the
names. They keep their runs. Then create new API tokens for your MCP clients and scripts.

## Stopping and deleting

`mise run down` stops everything and keeps the data. `mise run reset` also deletes the databases and snapshots, without
asking. `mise run vm-delete` deletes the whole VM.
