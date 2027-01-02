# Terrarium threat model

Scope: the local prototype (one machine, Docker Compose) and the design for a real deployment.
Every control is marked **Demonstrated** (built and verified in this repo, with the check that
proves it) or **Design** (described, not built). The [README](../README.md#architecture) has the
architecture.

## 1. Assets and trust boundaries

| Asset | Where it lives | Who must never get it |
|---|---|---|
| Anthropic API key | Gateway container only (compose secret from the host keychain, `mise run credentials`) | Sandboxes, logs, the database |
| OpenAI API key (optional; Codex is experimental) | Same as above | Sandboxes, logs, the database |
| GitHub token, one fine-grained token for all users | Gateway container only (compose secret from the host keychain, `mise run credentials`) | Sandboxes, logs, the database |
| GitHub App's private key (optional), and the tokens made with it | Gateway container only: the key as a compose secret from the host keychain, the tokens in memory for at most an hour | Sandboxes, webhook listener, logs, the database |
| Secrets of triggers | Webhook listener container only (compose secret from the host keychain) | Sandboxes, logs, the database, trigger files |
| Session key (derives each run's gateway secret and sandboxd token) | Worker container only (compose secret) | Sandboxes, server, gateway, database, Temporal |
| Snapshots of workspaces and transcripts | Storage service or S3 bucket, 30 days | Sandboxes, engineers other than the owner and admins |
| Storage key (local only) | Worker and storage containers only (compose secret, generated) | Sandboxes, server, logs, the database |
| Read-only storage key (local only) | Server and `storage-read` containers only (compose secret, generated) | Sandboxes, logs, the database |
| Passwords | Argon2id hashes in the database; an admin sees a generated one once | Everyone else, logs |
| Session and API tokens | Random; the database stores sha256 only. The web UI keeps the session token in an encrypted httpOnly cookie. An API token is shown once | Browser JS (session token), other engineers |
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
        WH[Webhook listener]
    end
    X[Senders, and on AWS the internet] -->|secret or signature| WH
    WH --> PG
    WH --> T
    ENG[Engineer device] -->|password, bearer token| SRV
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
| Allowlisted hosts (package registries) | Yes, port 443 only | CONNECT proxy with per-run allowlist from the frozen spec. The TLS server name must be the same host |
| Other sites on the CDN of an allowlisted host | On Cloudflare no, on Fastly some, on Google yes | §3.3, [Allowed hosts on shared CDNs](#allowed-hosts-on-shared-cdns) |
| GitHub | The run's repository only, if the operator lists it: fetch, create and update branches named `terrarium/<run-id>/*` and, in a follow-up, the one branch of the earlier run; open draft PRs from them | Gateway `/github/` route, which has no way to comment or to ask for permissions; network policies that allow `github.com` or its subdomains are refused |
| Real API keys | No | The sandbox holds placeholders derived from a per-run secret; the gateway swaps them |
| Inference paid by the deployment's API keys | Yes, until the run ends or reaches its cost limit or token budget | The placeholder is a capability for the gateway; it works only while the run is `running` |
| Other runs' sandboxes | Network yes, control no | Shared network; sandboxd requires a per-sandbox token that agents never see |
| Other vendor APIs the keys can call (files, batches, stored responses, model lists) | No | Exact route allowlist: two Anthropic routes and one OpenAI route |
| Server API | No | The server is not on the sandbox network (verified from a live sandbox), and the API, including `/mcp`, also refuses every request from the pinned sandbox subnet |
| Webhook listener | No | Not on the sandbox network (isolation tests). Runs only if a trigger needs it |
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
| Agent cannot widen its own permissions | Demonstrated | Spec frozen before the sandbox exists: at creation, or with a repository when its config file was applied; gateway and worker read only the frozen spec |
| Injection tripwire on tool output | Demonstrated (unit + live) | Gateway scans new tool output in each inference request (`internal/gateway/guard.go`). Live, both harnesses: a `cat`-ed "ignore all previous instructions" file, including one split across lines, is recorded as egress event `flagged` (`monitor`, default) or refused with `403` and the agent fails (`block`); the dotfiles repo read end to end raised no flags. Regex only: paraphrase, other languages or encodings get through |
| Tool-level deny rules (e.g. WebFetch) | Demonstrated for Claude Code | `/etc/claude-code/managed-settings.json` in the image. Codex: `web_search = "disabled"` in its config |
| The repository's config file is untrusted | It can choose only what the operator lists, nothing by default, and block hosts. The hosts of the run are always a subset of those of a sandbox that the request or the operator chose; cost limit and token budget never rise. 16 KB at most, known fields only, no symbolic links. An invalid file fails the run, so breaking it does not remove a `deny` | Demonstrated (test over all combinations of choices + live). **Residual:** whoever can merge to the default branch can choose the offered sandbox with the most access, or make all runs fail |
| A pull request or an agent changes the config file | It is read from the default branch on GitHub, once, before the sandbox exists, and not from the workspace. The run records the commit | Demonstrated (tests + live: changed in the workspace, on the run's branch, and on the default branch while the run worked; a restarted worker did not read it again). **Residual:** without branch protection, everyone with write access can change it. Merging an agent's pull request can change it too, so review it like CI configuration |
| Errors quote the config file | Text from the repository reaches the run's `error`, which people and MCP clients read. 2,000 bytes at most, without control characters, shown as plain text | Demonstrated (tests). **Residual** for MCP clients: see below |
| The event that started a trigger's run | It cannot change the run: sandbox, network policy, repository, prompt, name and file path come from the trigger file or are fixed. The agent gets it as a JSON file, encoded again by Terrarium, and its prompt says that it is data. 256 KB at most | Demonstrated (tests + live with the example source: injected instructions, path and control characters). **Residual:** the agent may still follow what it says, with everything its sandbox and repository allow, and so may a follow-up |
| A comment on GitHub becomes the agent's task | Only the author's own text does, only after a mention at the beginning, and only if GitHub says at that moment that the author can write to the repository. Such a person can change what agents read anyway. Everything else stays data: title and text of the issue, other comments, and quoted lines. The sentence in the prompt that says so names only the repository, the issue's number and the login | Demonstrated (tests + live, with a fake model, which shows what the prompt has and not what a model makes of it). **Residual:** a person can pass on hostile text without noticing, by pasting it without `>` or by asking the agent to do what an issue says. Then only the sandbox, the gateway's checks and the draft pull request limit it, as for every run |
| The code of a pull request from a fork | Nobody but the author may have read it. Terrarium never checks it out, runs setup commands on it or reads its config file: runs start on the default branch. The prompt tells the agent to read it only | Demonstrated (tests + live: a push to the pull request and to an existing branch was refused). **Residual:** the agent can run it all the same. It then has what the agent has: the sandbox, the allowed hosts, and pushes to the run's own branches |
| Agent output read by a local MCP client | Residual | `/mcp` labels it as untrusted in the tool descriptions, which an injected client can ignore. That client can then start runs with the user's token, up to the user's daily limit |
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
| Become the first admin, or sign up | No endpoint creates users. `mise run users` writes to the database, which takes access to Docker on the host. Until it has run nobody can log in, and there is no default password | Demonstrated (tests + live, fresh and upgraded) |
| Keep using a login from before there were passwords | The migration deletes the old tokens, and the old name-only endpoint is gone | Demonstrated (live upgrade: old token and old login `401`) |
| Guess a password | At least 15 characters, as NIST SP 800-63B-4 asks for a single factor. After 5 failures per name, attempts wait up to a minute, so about 1,440 guesses a day. Parallel ones count before they are checked | Demonstrated (tests + live). The counts are lost on a restart of the server |
| Crack a stolen database | Argon2id with a salt, 64 MiB, 3 passes and 4 lanes: the option of RFC 9106 for hosts that cannot spare 2 GiB. 30 ms on an M4 Pro. Tokens are 256 random bits, so sha256 is enough | Demonstrated (tests) |
| Lock a user out by failing in their name | A browser that had a session of the user within 90 days is counted and queued apart from all others. Sessions and API tokens are not affected | Demonstrated (tests). **Residual:** while an attack lasts, a new browser or client may have to try for a long time |
| Exhaust memory with parallel logins | At most two hashes at once, one each for known and unknown browsers, and 16 waiting for each; the rest get `429`. Counters have a fixed size | Demonstrated (tests; live 40 clients with made-up names: the server stayed at 208 MiB) |
| Find out who has an account | Unknown, disabled and known users get the same answer, take the same time and are throttled alike | Demonstrated (tests + live). Every user can see the names of run owners |
| Use a session after logout, a password change or disabling | Checked in the database on every request, and every 10 seconds while one stays open | Demonstrated (tests + live, with a copied cookie) |
| Use a leaked API token | It cannot create tokens or change the password, and can be revoked; `/account` shows its last use | Demonstrated (tests). **Residual:** until then it can do with runs what its user can: start them, and cancel, continue and download the snapshots of the user's own, or of all if the user is an admin. It need not expire |
| Make a user's browser act (CSRF) | Login, tokens, password and logout are server actions, which Next.js accepts only from its own origin; `/api/token` checks the same, and cookies are `SameSite=Lax`. The API takes no cookies, and refuses logins from pages of other origins | Demonstrated (tests + live for `/api/token`) |
| DNS rebinding: a website points its name at 127.0.0.1 and becomes the same origin | It gets no cookie, because that belongs to another host. Login answers only for `TERRARIUM_LOGIN_ALLOWED_HOSTS` (default `localhost`), so it cannot try passwords or use up attempts | Demonstrated (tests) |
| Steal a token from the browser | httpOnly encrypted cookie; pages never contain the session token. Browser code sees an API token when the user creates one, and a 24-hour one from `/api/token` when the user copies an example | Demonstrated (live) |
| Take secrets out of a snapshot | Only the workspace and transcripts are archived. The worker overwrites the run's gateway secret and `sandboxd` token in them; both are useless once the run has ended | Demonstrated (isolation tests search a stored snapshot after the agent dumped its environment, with a control). **Residual:** copies that the agent encoded or compressed, for example in a git commit, and secrets of the user's own in the workspace |
| Start runs with a forged event | A source authenticates the raw request with the trigger's secret before it reads it. Without a secret, a trigger refuses everything. Unknown triggers and wrong credentials get the same answer and are not in the delivery log | Demonstrated (tests + live with webhooks) |
| Guess a trigger's secret | At least 32 characters, or the trigger refuses everything. Nothing slows guessing down, which would let strangers lock the real sender out | Demonstrated (tests). Whether the characters are random is up to the operator |
| Replay a captured webhook | Runs are unique per trigger and event id, forever. A signature covers the id, the body and the time, which may be 5 minutes old | Demonstrated (tests + live). **Residual:** with a bearer token, whoever captures a request has the secret. So only over HTTPS |
| Start a run on GitHub without write access | GitHub's signature over the body is checked with the trigger's secret. Event, repository, author and comment are read from the body only: the headers with GitHub's event name and delivery id are not signed and are not used. The gateway asks GitHub for the permission of the author, whose numeric id must match too. No answer in time, an error, a rate limit or a missing app start nothing (`503`) | Demonstrated (tests + live: forged, missing and repeated signatures, other delivery id, reader, stranger, GitHub down, slow and rate limited). `author_association` in the event is ignored. **Residual:** somebody whose access ends between the check and the run still gets the run |
| Make the app talk to itself or to another bot | Comments of bots, of apps, and those that a person's app wrote are ignored. In results, mentions are broken up | Demonstrated (tests + live) |
| Get a GitHub credential or a permission check from the webhook listener | It has neither, and no connection to the gateway. It writes its question into a table of the database, and the gateway answers there. So there is no port or route for it that a sandbox could find | Demonstrated (tests + live: the sandbox gets `403` for comments, permissions and tokens). **Residual:** whoever can write to the database can answer these questions, and could start runs anyway |
| Flood with comments | Those that do not begin with the mention cost a log entry. Strangers' mentions also cost one request to GitHub each. All count toward the trigger's limit of 60 and then one per second | **Residual:** in a public repository, strangers who comment that fast can hold up real mentions, and push out entries of the delivery log. GitHub limits how fast a user can comment |
| Read a secret of an event from the delivery log | It has only the event's id and names of fields, never values. Trigger files have only the names of secrets | Demonstrated (tests). **Residual:** every user can see the ids, and can read in a run's events what its agent prints of the event |
| Pass for a trigger | `trigger:<name>` cannot be a user name: the command and the database refuse the colon | Demonstrated (tests) |
| Act on the run of someone else | One policy, asked by the HTTP API and MCP before every cancel, follow-up and download. Only the owner and admins pass, and the run's events name who it was | Demonstrated (tests with owner, admin and another user, with both kinds of token and over MCP; download also live through the web UI). Every user can still read every run, its events included |
| Change or delete snapshots through the server | The server has its own key to a second storage service, which is read-only and has the files mounted read-only | Demonstrated (live: reading worked, writing and deleting were refused, and the worker's key was unknown there). **Residual:** a compromised server can read all snapshots. With Amazon S3, server and worker get the same rights unless each has a role of its own; the server needs only `s3:GetObject` |
| Compromise of the host or Docker socket | The worker holds the Docker socket (root-equivalent); the server does not | Accepted locally. Design: replace with a sandbox runtime API (Kata/Firecracker) with scoped credentials |

### 3.3 Exfiltration

| Channel | Control | Status |
|---|---|---|
| Arbitrary HTTPS | Default deny | Demonstrated |
| DNS tunnelling | No external DNS on the internal network | Demonstrated (`getent hosts example.com` fails in the sandbox) |
| `git push` to an attacker repo, gist | GitHub only via the gateway route: the run's repository only, and only if it is on the operator's list; pushes only to `terrarium/<run-id>/*` and the branch a follow-up inherited; no deletes or tags; only draft PRs | Demonstrated (live drill: fetch of another repo `403`, recorded as an egress event; gateway tests) |
| Pushes to existing branches | Refused, unless the run created the branch or, in a follow-up, the earlier run published its work there | Demonstrated (tests + live). Branch protection is still recommended: it also holds if the gateway has a bug or the token leaks |
| Access through the shared GitHub token or App | Repository list of the operator (`TERRARIUM_GITHUB_REPOS`), empty by default, checked when a run is created and on every request | Demonstrated (tests + live). **Residual risk.** Every user can have agents read and change every listed repository, whatever access they have on GitHub, and can read the runs of others. GitHub shows the token's owner as the author |
| CI of the repository | The token must not have the *Workflows* permission, so GitHub refuses pushes that change workflows. The tokens of a GitHub App never have it, because the gateway asks only for contents and pull requests | **Residual risk.** Terrarium does not check the token's permissions. Existing workflows for pushes and pull requests run the agent's code, with whatever secrets they have |
| Pushed content on the run's branches / PR | Visible to everyone who can read the repository; never merged automatically | **Residual risk.** A prompt-injected agent can publish workspace data to a branch or PR body |
| Result posted as a comment | Only for runs that a comment started, only on that issue or pull request. It has the status, the checked pull request and the agent's result, all of it in a code block: no mentions, links, images, hidden markup, commands or words that close issues. The run's error is never in it, because it can have details of the deployment | Demonstrated (tests with hostile text + live). **Residual risk.** An injected agent can write anything it has read into its result, which on a public repository everyone can read. It can read the repository and what the allowed hosts serve, and has no real credentials |
| Another site behind the address of an allowed host, by its TLS server name | The gateway reads the server name and refuses any other than the allowed host, none, and connections without TLS | Demonstrated (gateway and isolation tests, and live from a sandbox) |
| Another site behind the address of an allowed host, by the `Host` header inside TLS | The gateway cannot see it; only the CDN can refuse it | **Residual risk.** Cloudflare refuses it, Fastly does not always, Google does not: see below |
| Allowed name that resolves to an internal address | The gateway connects to public addresses only | Demonstrated (gateway tests) |
| Allowed hosts: `npm publish` | Allowlist by host only today | **Residual risk.** Design: package registries through a read-only mirror |
| Allowed hosts: module paths sent to the Go mirror | None: the mirror asks the server in the path, so an attacker's server learns the path | **Residual risk** with the policy `go@1`, which no shipped sandbox uses |
| The model API itself (data in prompts) | Cannot be closed; inference is the product | Residual, documented. Data reaching the vendor is what the engineer already accepts by using the agent |
| Server-side tools of the model APIs (web search or fetch, remote MCP servers) | The gateway forwards only requests whose tools all run in the sandbox | Demonstrated (gateway tests) |
| Images and documents given to the model by URL | The vendor fetches them; the gateway does not check for them | **Residual risk.** An agent that calls the gateway directly can have the vendor contact a host outside the egress allowlist |
| Covert channels via request timing / sizes to allowed hosts | – | Out of scope |

#### Allowed hosts on shared CDNs

`registry.npmjs.org` is on Cloudflare; `pypi.org`, `files.pythonhosted.org` and `deb.debian.org` are on Fastly. Such an
address serves many customers' sites. Measured on 2027-01-01 with `GET` requests for public front pages:

| Request to the address of an allowed host | Cloudflare | Fastly |
|---|---|---|
| Server name of another site | Served `example.org`. Now refused by the gateway | Served `www.python.org`. Now refused by the gateway |
| Right server name, `Host` of another site | `403` for all 6 sites tried | **Served** `www.python.org` and `www.fastly.com`, also through `deb.debian.org`, whose owner is another. `421` for 8 sites that these addresses do not serve under their own server name either, as far as tried |
| Right server name, another one in the second ClientHello, which the server can ask for | Ignored | Handshake fails |
| Encrypted Client Hello for another site, with the allowed host as the readable name | Handshake fails | Does not decrypt it |

Measured the same way on 2027-01-02, with `Host` of another site:

- **Google** (`proxy.golang.org` and `sum.golang.org`, policy `go@1`) **served** `storage.googleapis.com`, `www.google.com`, `docs.google.com` and
  `script.google.com`; the first was also tried from a sandbox. Anyone can store data in Cloud Storage, so allowing these hosts is in effect allowing that,
  although the policy leaves `storage.googleapis.com` out. Use `go@1` only where this is acceptable.
- **Fastly** served GitHub Pages (`octocat.github.io`) through `pypi.org` and `deb.debian.org`. It refused `upload.pypi.org` through `pypi.org`,
  `files.pythonhosted.org` and `deb.debian.org`, so the policy for Python does not allow publishing.

So with a Fastly host on the allowlist, and two are in the default sandbox's policy, an agent can still reach some other
Fastly sites and send data there. Whether an attacker can get a site of their own onto these addresses was not tested;
assume it. Closing this takes a registry mirror, or a gateway that decrypts TLS, which Terrarium does not do.

Encrypted Client Hello (ECH) is not refused. Browsers send a meaningless ECH extension (GREASE) to every site, made so that
nobody on the path can tell it from a real one, and the gateway cannot either. It checks the readable name, which for
real ECH is that of the CDN, such as `cloudflare-ech.com`, so normal use of ECH is refused. A client that puts the
allowed host there instead passes the gateway, and then only the CDN can refuse it, as Cloudflare does.

None of this concerns what an allowed host itself accepts. A package published to npm with a token that the
attacker supplies is an upload to the right host.

### 3.4 Untrusted dependencies and insecure agent-written code

| Risk | Control | Status |
|---|---|---|
| `npm install` / `pip install` runs attacker code | It runs inside the same sandbox boundary: non-root, no capabilities, read-only root, no host mounts, egress allowlist | Demonstrated (isolation tests, from inside the sandbox) |
| Setup commands run code of the repository or its dependencies | The operator writes the commands, but `npm ci` and the like run foreign code. They have the same user, boundary, network policy and placeholders as the agent, and JSON in their output is stored as text, not as an event of the agent | Demonstrated (tests + live, `docs/drills.md`) |
| Typosquatted or malicious package | Design: internal registry mirror with allowlisted packages, lockfile-only installs | Design |
| Container escape via kernel bug | gVisor by default: the sandbox talks to its userspace kernel, not to the host's. The worker refuses to start if Docker's `runsc` is missing or does not identify itself as gVisor. Plain containers need `TERRARIUM_SANDBOX_RUNTIME=unsafe-runc`, which only the operator can set; each run records its runtime and the web UI marks unsafe ones. On macOS the stack runs in a VM that sees no files of the Mac | Demonstrated (live, `docs/drills.md`). Residual: gVisor is not a hardware boundary, an escape into the macOS VM reaches services on the Mac's 127.0.0.1, and with the unsafe setting the kernel is shared. Design: Kata/Firecracker microVM per sandbox in the real setup |
| A sandbox sends a hostile archive | The worker unpacks nothing. It refuses absolute and `..` paths, hard links, devices and everything outside the three directories, and looks at the claimed size before reading, so a sparse file or millions of entries end it at once. Limits: 1 GiB, 250,000 entries | Demonstrated (tests; sparse file and many files also live) |
| A restored snapshot writes outside the workspace | It is unpacked inside the new sandbox, as its user, and each directory is opened so that no path or link leads out. The checksum is checked first | Demonstrated (tests and isolation tests) |
| A downloaded snapshot attacks the one who opens it | The browser only saves it: attachment, `nosniff`, and a name made by the server. The web UI and the API docs warn before unpacking | Demonstrated (tests + live). **Residual risk:** links in it can point outside the directory, and hooks, project settings and scripts can run commands. Nothing stops a user who unpacks it on their own machine |
| A damaged or exchanged snapshot is downloaded | The server compares it with the checksum in the database while sending, and sends the last byte only if it is right | Demonstrated (tests + live): the download fails, and the run's events say why |
| A restored snapshot carries on an attack | Code, git hooks, `.git/config` and the agent settings of the project are in it and can run commands at once, but only in the new sandbox, as its user. It has the same boundaries as any other, and the follow-up's own limits and credentials | Demonstrated (live: a command in `.git/config` and a hook in the project's `.claude/settings.json` ran in the sandbox). **Residual:** an injection in one run also controls its follow-ups, until the user starts clean. Even then the earlier result and branch are untrusted |
| `.git/config` in a snapshot sends git elsewhere or brings back old credentials | The gateway checks the repository and branch of every request, whatever git believes. Old gateway secrets are overwritten and belong to a run that has ended. The repository list is checked again when a follow-up is created and on every request | Demonstrated (live: a rewritten URL and an old remote got `403`; tests) |
| A forged conversation | The model reads it as its own past. Claude Code gets its system prompt again and does not use the recorded one. The conversation's id, which becomes an argument of the next agent, must be a UUID | Demonstrated (live + tests). **Residual risk:** forged messages reach the model, and Codex takes over the instructions recorded in the conversation. They can mislead the agent, not widen what it can reach |
| A follow-up is made to push to a branch of someone else | The branch is read from the database, from pushes that the gateway had allowed and the pull request the platform checked, must have the prefix of a run, and is fixed when the follow-up is created | Demonstrated (tests; live: a push to another name with the same beginning was refused) |
| Agent-written code with vulnerabilities or backdoors | The gateway refuses merging, approving, marking a PR as ready and pushes to other branches; agents have no push credentials | Demonstrated (tests + live). Recommended on GitHub: branch protection with required review and CI. Design: SAST on agent PRs |
| A web page exploits the agent's browser | Chromium runs with `--no-sandbox`, so the page then has what any code in the sandbox has: the agent's files and placeholders, and the hosts on the allowlist. The sandbox is the boundary | Demonstrated (isolation tests: a browser test passes with all restrictions in place). Residual: with the unsafe setting only the shared kernel is left |
| Fork bomb | Forks fail at the sandbox's `pids`, by cgroup limit in plain containers and by per-user limit under gVisor. `sandboxd` reserves its threads at startup, so it survives | Demonstrated (isolation tests and live, `docs/drills.md`). Residual: the agent itself may abort, which fails the run, and under gVisor running out of memory ends the whole sandbox |

### 3.5 Runaway spend

Every request is billed to the deployment's API keys. The gateway estimates cost from list prices;
the vendor's invoice is authoritative. The daily limit is per user, so also set a monthly spend limit in the
vendor's console.

| Control | Status |
|---|---|
| Cost limit ($2) and token budget per run, enforced at the gateway (all inference passes through it). Overshoot: at most 4 requests (`docs/contracts/gateway.md`) | Demonstrated (tests + live) |
| Requests whose cost is not known are refused: unpriced models, server-side tools, other service tiers | Demonstrated (tests; unpriced model also live) |
| Usage of requests in flight when the gateway restarts | **Residual risk.** It is lost, at most 4 requests per run and restart |
| Max agent steps (`--max-turns`) | Demonstrated |
| Time limit per run (30 minutes), enforced by its workflow | Demonstrated (tests + live) |
| Limit on runs at once, for all users together (2), so that they cannot use up the machine's memory. The others wait in a queue | Demonstrated (tests with concurrent workers + live, `docs/drills.md`). **Residual:** the sandbox of an ended run exists until its snapshot is saved, up to 10 minutes while the storage is down, and what the agent left running in it goes on. One user can fill the queue: order is by creation time only, and nothing limits its length |
| Daily limit per user ($10), admins included, from the current cost of the runs started that day (UTC). Checked when a run or follow-up is requested and, one run at a time, when it starts; running runs count with their whole cost limit | Demonstrated (tests with parallel starts + live). Worst case under $12 a day plus requests in flight, see `docs/contracts/api.md`. **Residual risk:** requests in flight when a run is cancelled are counted only when they end, so a user who keeps cancelling such runs can go further |
| Daily cap per trigger ($10), apart from the users' limits. Queued runs count in full, so a burst of events cannot fill the queue either. Repeated events start one run, and a schedule has one run at a time, so a mistake such as `* * * * *` costs no more than the cap | Demonstrated (tests with concurrent events + live). Worst case as for users |
| Flood of webhooks. Strangers: the claimed size is checked before reading, a request may take 10 seconds, and of more than 256 connections the oldest is closed, so memory is bounded and nobody is locked out by others that wait. Known senders: 60 requests at once per trigger, then one per second; strangers do not count | Demonstrated (tests + live). **Residual:** whoever opens more than 256 connections in the time that a real request takes, or fills the line, keeps senders out. On AWS, Caddy is before the listener and limits time and header size, but not the number of connections |
| Tokens and estimated cost per run visible in the API | Demonstrated |
| Alerts | Design |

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
4. Allowlisted hosts can receive exfiltrated data, and so can some other sites on the same CDN, with Go's hosts
   also Google Cloud Storage (§3.3).
5. All engineers share one API key per vendor; a gateway compromise exposes both keys.
6. No TLS between components on the local machine; the web UI is plain HTTP on localhost.
7. The per-run home volume has no disk quota (Docker Desktop volumes do not support size
   limits); one agent can fill the Docker VM disk. Real setup: XFS project quotas or a sized
   block volume per sandbox.
8. The sandboxd token is visible to operators via `docker inspect` (not to agents).
9. All users share one GitHub token. The gateway narrows each run to one repository and branch prefix, but a
   gateway compromise exposes the token with all its repositories. A classic token or a `gh` login's token
   still works if it was stored earlier, and reaches far more. With a [GitHub App](github-app.md) the gateway uses tokens for
   one repository that last an hour, but its private key can make them for all repositories where the app is installed.
10. The webhook listener shares a network and the database login with the control plane. A bug in it that lets a sender run code gives
    access to both, and on AWS strangers can send it requests. It has no API keys and no Docker socket.
11. A run can use up the token's GitHub rate limit, which then delays the pull request checks of other runs. Git
    requests are not limited by the gateway either: `git blame` on a file with hundreds of versions makes hundreds,
    unless the agent downloads the versions together as instructed, and GitHub may throttle the token for it.
12. Passwords are the only factor, and without HTTPS they are readable on any network in between. Ports are
    published on 127.0.0.1 only. Cookies do not depend on the port, so another service on the same host name
    receives the encrypted ones and could use them.
13. Snapshots are not encrypted by Terrarium. Locally, whoever can read Docker's volumes can read them, as with
    the database. There is no limit on their total size: each is at most 1 GiB, and a full disk makes new ones
    `missing`, but it can also stop Postgres on the same disk.
14. Temporal has no authentication; anyone on the machine can start, read or end workflows. They hold run ids and outcomes, not prompts
    or output. If a run's workflow is terminated, the run fails and its sandbox is removed.
