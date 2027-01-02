# Starting runs from GitHub

Somebody with write access to a repository writes a comment on an issue or a pull request:

> @my-terrarium the login page is blank in Safari, please find out why and fix it

Terrarium starts a run with that request, and posts its result as a comment when it has ended. For this it needs a GitHub App, which
is an account for programs. You create one for yourself; it is free and takes about ten minutes. You need:

- to be an admin of the repository,
- a public HTTPS address at which GitHub can reach Terrarium: a [tunnel](#a-tunnel-to-your-machine) to try it, or [AWS](#on-aws).

Terrarium works as before without an app. Then agents use the [fine-grained token](operations.md#github), and nobody can start runs by comments.

## 1. Create the webhook secret

GitHub signs its requests with it, so nobody else can send events. This puts a new one on the clipboard:

```bash
openssl rand -hex 32 | tr -d '\n' | pbcopy
```

Run `mise run credentials`, choose **Secret of a trigger**, enter the name `github` and paste it. You need it again in the next step.

### A tunnel to your machine

Your machine has no address that GitHub can reach. A tunnel gives it one for as long as its command runs, for example with
[cloudflared](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/do-more-with-tunnels/trycloudflare/):

```bash
cloudflared tunnel --url http://127.0.0.1:8090
```

It prints an address like `https://some-words.trycloudflare.com`. **The tunnel must lead to port 8090 and no other:** that is the listener
for webhooks, and the other ports have logins for people, or none at all. The address changes with each start of this command; then change it
in the app's settings too.

## 2. Create the app

On GitHub, click your picture at the top right, then **Settings** > **Developer settings** > **GitHub Apps** > **New GitHub App**. For a
repository of an organisation, start at **Your organizations** > **Settings** next to its name instead.

| Field | Value |
|---|---|
| GitHub App name | Any that is free, such as `ada-terrarium`. GitHub turns it into the name for mentions: lower case, and `-` instead of spaces |
| Homepage URL | Anything, such as the address of your repository |
| Callback URL, and everything under *Identifying and authorizing users*, *Post installation* | Leave empty |
| Webhook > Active | On |
| Webhook URL | `https://<the address>/triggers/mentions` |
| Webhook secret | The secret of step 1 |
| SSL verification | Enabled |
| Where can this GitHub App be installed? | Only on this account |

Under **Permissions > Repository permissions**, set these and leave everything else at *No access*:

| Permission | Access | Why |
|---|---|---|
| Contents | Read and write | Clone the repository, and push the branches of runs |
| Issues | Read and write | Get the comments, and post results on issues |
| Pull requests | Read and write | Open draft pull requests, and post results on pull requests |
| Metadata | Read-only, which GitHub sets itself | Ask whether the author of a comment can write to the repository |

**Never add *Workflows*.** With it, an agent could push a workflow that runs with the repository's secrets.

Under **Subscribe to events**, which appears after the permissions, tick **Issue comment** and nothing else. It covers pull requests too. Then click
**Create GitHub App**.

## 3. Store the private key

The page that opens is the app's settings page.

1. Note the **Client ID**, near the top. It is not a secret.
2. Under **Private keys**, click **Generate a private key**. Your browser downloads a `.pem` file. Whoever has it can act as the app in all
   repositories it is installed on.
3. Run `mise run credentials`, choose **GitHub App**, and enter the client ID and the path of the file. It is checked and goes to
   the keychain, and from there only to the gateway.
4. Delete the file.

## 4. Install it on your repository

On the app's settings page, choose **Install App** on the left, then **Install** next to your account. Choose **Only select repositories**,
select the repository, and click **Install**.

Terrarium uses an app only for the repositories on your list. If this one is not there yet, add it, separated by a comma:

```bash
mise set --file mise.local.toml TERRARIUM_GITHUB_REPOS=octocat/Hello-World
```

## 5. Write the trigger file

`~/.terrarium/config/triggers/mentions.yaml`. The file's name is the last part of the webhook URL:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/IvanKuzyshyn/terrarium/main/docs/schemas/trigger.json
source: github
secret: github
github: { mention: my-terrarium }
run:
  sandbox: default
  repo: octocat/Hello-World
  harness: claude-code
  prompt: You help the developers of this project. If you change something, run the tests and open a draft pull request.
daily_cap_usd: 10
```

`mention` is the app's name as it is in the address of its public page, `https://github.com/apps/<name>`. The request in the comment is added to
`prompt`. The other fields are those of [every trigger](operations.md#triggers).

Start it, and ask the gateway whether the app works:

```bash
mise run up
docker logs terrarium-gateway-1 2>&1 | grep 'GitHub App'
```

It must say `GitHub App works` for the repository. Then write a comment that begins with the mention, and look at **Runs** in the web UI. A run
appears within seconds.

## What starts a run

All of this must be true:

- **The comment begins with the mention.** In the middle of a text, or in a quote, it means nothing.
- **It is a new comment** on an issue, or in the conversation of a pull request. Editing it starts nothing. Neither do the text
  of the issue itself, reviews and comments on lines of code.
- **Its author can write to the repository**, at that moment. Terrarium asks GitHub each time. Nobody else gets an answer, so strangers cannot
  make the app write comments.
- **A person wrote it.** Comments of bots and apps are ignored, its own too, so it cannot talk to itself.
- The daily cap of the trigger is not reached.

Each comment starts at most one run, and **each mention is a new run**. It does not know earlier ones, so write all that it needs into the
comment. It can read the repository, but the discussion only as far as GitHub sends it along: title and text of the issue or pull request, and your comment.

**On a pull request** the workspace has the default branch, and the agent is told how to get the pull request's commits. To change
something it starts a branch of its own from them and opens a draft pull request into the pull request's branch. It cannot push to that
branch itself. If the pull request is from a fork, it is told to read the commits and not to run them, and it has no way to push to the fork.

**Write only what you would give to a colleague as a task.** The agent does what the comment says. Lines that begin with `>` are treated as
somebody else's words.

## The comment with the result

It has the run's status, its draft pull request, the agent's summary, and its answer or report. **Everyone who can read the repository can
read it**, so do not mention the app in a public repository to ask for something that is secret.

The agent's text is shown as it is, in a code block: mentions, links, images and commands in it do nothing. There is an invisible character
behind each `@`, which you have to remove if you copy code. Long reports are cut off at about 60,000 characters. The whole text, and the reason if
a run has no result, is on the run's page in Terrarium, whose number the comment has.

**If GitHub does not take the comment**, for example because the conversation is locked, Terrarium tries again for 24 hours. The run's events say
whether it was posted. It is posted once, also if Terrarium is restarted or the connection breaks. Only if GitHub publishes the comment more than a minute after the
connection broke can there be a second one.

## If nothing happens

Open the app's settings page > **Advanced** > **Recent deliveries**, and click the newest one.

| You see | Cause |
|---|---|
| No delivery | The app is not installed on the repository, or the event *Issue comment* is not ticked |
| A delivery without a response | The tunnel or Terrarium does not run, or the address is wrong |
| `401` | The secret in the app is not the one in the keychain, or the address ends in another name than the trigger file's |
| `404` | The address lacks `/triggers/` |
| `503` | GitHub could not be asked about the author. `docker logs terrarium-webhook-1` says why: no app is set up, it is not installed on the repository, the repository is not in `TERRARIUM_GITHUB_REPOS`, or GitHub has problems |
| `200` | The response has the reason, such as `the sender cannot write to the repository`. In the web UI it is under **Runs** > **triggers** |

The first delivery is a `ping` that GitHub sends when the app is created. Its answer `not a new comment on an issue or pull request` means that
address and secret are right.

**GitHub does not repeat a failed delivery itself.** Click **Redeliver**, which works for 3 days, or write another comment. Redelivering an event that
has started a run does not start another.

`503` with `it needs a GitHub App` in the log means that the gateway has none: repeat step 3 and run `mise run up`.

## More than one repository

An app has one webhook address, and a trigger belongs to one repository. For a second repository:

1. Install the app there too, and add the repository to `TERRARIUM_GITHUB_REPOS`.
2. Write a second trigger file with its own secret, such as `mentions-website.yaml`.
3. In the second repository, open **Settings** > **Webhooks** > **Add webhook**. Payload URL: `https://<the address>/triggers/mentions-website`. Content type:
   `application/json`. Secret: the one of this trigger. Choose **Let me select individual events**, and tick only **Issue comments**.

The app also reports the comments of the second repository to the first trigger, which refuses them.

## The app and the fine-grained token

If both exist, **the app is used for the repositories where it is installed**, for clones, pushes and pull requests too, and the token for the others.
Pull requests then have the app as their author and not you. If the app is installed but does not work, runs fail and say so; Terrarium does not
change to the token, which may have other rights. Installing the app takes effect within a minute.

The gateway gets tokens from GitHub that last an hour, for one repository each, and renews them during long runs.

## On AWS

Switch on [webhooks](aws.md#webhooks) first. The address is then `https://<your host name>/triggers/mentions`, and no tunnel is needed.

1. Store the webhook secret with `put_key trigger-secrets/github`, as [described there](aws.md#webhooks).
2. Store the private key. It goes to Parameter Store, encrypted:

```bash
aws ssm put-parameter --name /terrarium/github-app-private-key --type SecureString --overwrite \
  --value file://ada-terrarium.private-key.pem
```

3. Put the client ID into `settings` in `deploy/aws/terraform.tfvars`, and apply:

```hcl
settings = {
  TERRARIUM_GITHUB_REPOS         = "octocat/Hello-World"
  TERRARIUM_GITHUB_APP_CLIENT_ID = "..."
}
```

4. Put the trigger file into `/root/.terrarium/config/triggers` on the instance and restart the service, as for [other files](aws.md#operate).

While the instance is stopped, comments start nothing. **Redeliver** them when it is on again. Results are posted after the next start, if that is within
24 hours after the end of the run.

## Without a keychain

Set these in the environment of `mise run up`. They replace what is in the keychain:

| Variable | Value |
|---|---|
| `TERRARIUM_GITHUB_APP_CLIENT_ID` | The client ID |
| `TERRARIUM_GITHUB_APP_PRIVATE_KEY` | The content of the `.pem` file, with its line breaks |
| `TERRARIUM_TRIGGER_SECRETS` | A line `github=<the webhook secret>` |

## A new private key

Generate a second one on the app's settings page, store it as in step 3, run `mise run up`, and then delete the old one on that page. To
remove the app from Terrarium, uninstall it on GitHub, and delete both values from the keychain:

```bash
security delete-generic-password -s terrarium-github-app-private-key
security delete-generic-password -s terrarium-github-app-client-id
mise run up
```
