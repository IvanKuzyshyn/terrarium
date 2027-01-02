# Terrarium on AWS

`deploy/aws` runs the stack of `deploy/compose.yaml` on one EC2 instance, with gVisor. Nothing can connect to
the instance from the internet, unless you switch on [webhooks](#webhooks): you reach it through AWS Session Manager.

> **Not verified on AWS yet** ([#40](https://github.com/IvanKuzyshyn/terrarium/issues/40)), and that includes the
> automatic stop. Until then, check in the EC2 console that the instance has stopped.

## Cost

US dollars per month in `eu-north-1`, without tax and model usage:

| | Price | Always on (730 h) | 8 h on 22 days (176 h) | 320 h |
|---|---|---|---|---|
| `t4g.xlarge` | $0.1376 per hour | 100.45 | 24.22 | 44.03 |
| Public IPv4 address, only while running | $0.005 per hour | 3.65 | 0.88 | 1.60 |
| Root disk, 40 GB gp3, also while stopped | $0.0836 per GB | 3.34 | 3.34 | 3.34 |
| Data volume, 10 GB gp3, also while stopped | $0.0836 per GB | 0.84 | 0.84 | 0.84 |
| Snapshots in S3, for 10 GB | $0.023 per GB | 0.23 | 0.23 | 0.23 |
| Backups in S3, for 10 GB | $0.023 per GB | 0.23 | 0.23 | 0.23 |
| Budget with email alerts | $0 | 0 | 0 | 0 |
| **Total** | | **108.74** | **29.74** | **50.27** |

**Always on costs about twice the budget of $50 to 60.** That budget pays for 318 to 388 hours. The instance
[stops itself](#operate) when nobody uses it; the 30 minutes until then cost $0.07 each time.

- On top: more than 100 GB a month of traffic to the internet, and CPU bursts. Above an average of 40% of its
  CPU the instance costs up to $0.096 more per hour.
- [Webhooks](#webhooks), if you switch them on, need an address that stays. It costs $0.005 per hour also while the instance is
  stopped: $3.65 a month in all instead of the amount above, so $2.77 more at 176 h. The certificate is free; the domain is yours.
- There is no NAT gateway: at $0.046 per hour it would add $34 a month.
- Prices are from AWS's public price lists, published on 2026-12-29 (EC2, EBS, NAT) and 2026-12-14 (addresses,
  S3) and read on 2027-01-01. The same on the price pages:
  [EC2](https://aws.amazon.com/ec2/pricing/on-demand/), [EBS](https://aws.amazon.com/ebs/pricing/),
  [VPC](https://aws.amazon.com/vpc/pricing/), [S3](https://aws.amazon.com/s3/pricing/),
  [Budgets](https://aws.amazon.com/aws-cost-management/aws-budgets/pricing/).

**Budget alerts.** AWS sends an email when the account has cost $40 and $50 in a month, and when it forecasts more than
$50. Change the amount in `budget.tf`.

- **An alert stops nothing.** AWS keeps running and charging.
- **It comes late.** AWS updates the numbers up to three times a day, and usage is billed with a delay. An instance that is always on
  costs $3.42 a day, so it takes about three days from $40 to $50.
- The forecast needs about five weeks of data, so it does not work in the first month.
- The budget covers the whole account, not only Terrarium. A filter by the tag `Project` would work only after you activate the
  tag in the billing console, and would miss costs that have no tag. An account only for Terrarium is best.
- Credits lower the costs that the budget sees. While they last, no alert comes.

## Deploy

You need an AWS account with a login that may create networks, instances, roles, buckets, parameters and budgets, the
[AWS CLI](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html) version 2 with its
[Session Manager plugin](https://docs.aws.amazon.com/systems-manager/latest/userguide/session-manager-working-with-install-plugin.html),
and Terraform, which `mise install` provides.

**1. Store the keys.** They go from your terminal to Parameter Store, encrypted, and never through Terraform. Only
the Anthropic key is needed for a start; see [Credentials](operations.md#credentials) for what each enables.

```bash
export AWS_REGION=eu-north-1
put_key() {
  printf '%s: ' "$1"; read -rs value; echo
  printf '%s' "$value" | aws ssm put-parameter --name "/terrarium/$1" --type SecureString --overwrite \
    --value file:///dev/stdin
  unset value
}
put_key anthropic-api-key
put_key openai-api-key
put_key github-token
```

A [GitHub App](github-app.md#on-aws) is optional too; its key is stored from the file.

**2. Describe the deployment** in `deploy/aws/terraform.tfvars`, which git ignores:

```hcl
# A commit on main, in full: git rev-parse origin/main
revision = "..."
# For the budget alerts.
alert_email = "you@example.com"
# Any setting from docs/operations.md, such as TERRARIUM_MAX_RUNS. Never a key.
settings = {
  TERRARIUM_GITHUB_REPOS = "octocat/Hello-World,expressjs/cors"
}
```

`region`, `instance_type` (arm64 only), `idle_minutes` and [`webhook_host`](#webhooks) can be set too.

**3. Create it.** To restore a backup into this deployment, skip step 5: see [Restore](#restore).

```bash
cd deploy/aws
terraform init
terraform apply
```

**4. Open a shell on the instance** and wait until the log says `Finished terrarium.service`. The first start
builds all images, which takes several minutes. If it starts before its data volume is attached, it says so and
tries again after a minute.

```bash
aws ssm start-session --target "$(terraform output -raw instance_id)"
sudo -i
journalctl -fu terrarium
```

**5. Create the first admin** in that shell. The password is printed once. If your account logs Session Manager
sessions, it is in that log too: change it in the web UI.

```bash
cd /opt/terrarium
mise run users add --admin alice
```

**6. Open the web UI.** This forwards it to http://localhost:3000 until you end the command; port 8080 is the
API and 8233 the Temporal UI.

```bash
aws ssm start-session --target "$(terraform output -raw instance_id)" \
  --document-name AWS-StartPortForwardingSession \
  --parameters portNumber=3000,localPortNumber=3000
```

## Webhooks

[Webhooks](operations.md#webhooks) from the internet are off by default. Switched on, one port is open, 443, and serves nothing but
`POST https://<your host name>/triggers/<name>`. The web UI and the API stay behind Session Manager.

You need a host name in a domain of yours, such as `hooks.example.com`.

**1. Open the port.** Add `webhook_host = "hooks.example.com"` to `terraform.tfvars`. Apply it while no run is active: the instance gets another
address, and its open connections break.

```bash
terraform apply
terraform output webhook_address
```

**2. Create a DNS record** of type A with that address at your domain's provider. The address stays the same from then on, also while the instance is stopped.

**3. Store the secret** of each trigger, under the name that its file uses. `put_key` is from [Deploy](#deploy):

```bash
put_key trigger-secrets/ci
```

**4. Add the trigger files** in `/root/.terrarium/config/triggers`, like [your other files](#operate), and restart the service. It says in
`journalctl -u terrarium` which secrets are missing.

[Caddy](https://caddyserver.com) then gets a certificate from Let's Encrypt, which takes a few seconds, and renews it while the instance runs. Without
the DNS record it keeps trying; `docker logs terrarium-webhook-https-1` says why. Certificates are public, so expect strangers to find the host name
within minutes.

**While the instance is stopped, webhooks are lost, and they do not start it.** It stops after 30 minutes without use, and only runs and
Session Manager count as use, not events that start no run. What happens to an event then depends on its sender:

| Sender | If nothing answers |
|---|---|
| curl, as in the [example](operations.md#example-a-failed-job-in-github-actions) | Tries 5 more times, within about two minutes. Then the job fails |
| GitLab | Does not try again. You can resend the event by hand. After 4 failures in a row it pauses the webhook, after 40 for good |
| [GitHub](github-app.md) | Does not try again. You can resend the event by hand within 3 days |
| Others that follow Standard Webhooks | Should try again for days |

So webhooks suit an instance that is on when the events come, for example during working hours. An instance that is always on
[costs](#cost) about twice the budget.

To switch them off, remove `webhook_host`, apply, and restart the service.

## Operate

**Start.** This starts the stopped instance, waits until Terrarium is up and prints the date of the last backup and the
command for the web UI. It needs the directory with the Terraform state. If the instance is just stopping, AWS refuses: try again after a minute.

```bash
./start-instance.sh
```

**Automatic stop.** The instance shuts itself down after 30 minutes without use (`idle_minutes`, 20 to 120). A stopped instance
costs only its storage. Every minute it checks:

| | |
|---|---|
| A run is queued or running, or the snapshot of an ended run is being made | In use |
| A Session Manager session is open: a shell, or a tunnel to the web UI or API | In use |
| A backup is running | Not in use, but the stop waits for it |
| The stack is starting, its start keeps failing, or the database does not answer | Cannot tell: stops after 2 hours without use |

- **The time starts when the stack is up**, so a missed backup is made first.
- **To repair a failing start**, open a shell: the instance stays on while it is open. Session Manager closes a session after 20
  minutes without input, unless you change that in its preferences. If the instance has stopped, start it again; you have two hours to log in.
- **An open tunnel counts as use**, also if nobody opens the web UI. Close it when you are done.
- **A run that hangs does not keep the instance on.** If no run was created, started or ended for an hour beyond the time limit of the last one,
  the remaining ones no longer count.
- **A run started in the last moment**, between the check and the shutdown, is not lost if it was still queued: it starts after the next
  start. If it was running already, it fails with `sandbox lost`. This takes a tunnel opened, or a time of a schedule, in that same second.
- **If the first boot could not download the repository**, the instance stops after 2 hours, but once started again it does not stop
  itself. Replace it, as described below, instead of starting it.
- To keep the instance on, run `sudo systemctl stop terrarium-idle.timer` on it. This lasts until the next start of the instance or of
  `terrarium.service`.
- `journalctl -u terrarium-idle -g stopping` shows when and why it stopped. To stop it yourself, from your machine:

```bash
aws ec2 stop-instances --instance-ids "$(terraform output -raw instance_id)"
```

**Schedules.** [They](operations.md#schedules) work only while the instance runs, and nothing starts it for them.

- **At the next start, a missed schedule runs once**, as soon as the stack is up. The instance cannot stop before that, because its time without use
  starts only then. The run counts as use, and after it the instance stops as usual. It does not start again by itself.
- **A schedule that runs more often than every `idle_minutes` keeps the instance on**, at $3.42 a day, until the trigger's daily cap is
  reached. For such a schedule, calculate with [always on](#cost).
- To run something every night, something outside has to start the instance, such as your own EventBridge schedule. Terrarium has none.

**Your own sandboxes, network policies and triggers.** Put the [files](operations.md#your-own) in `/root/.terrarium/config` on the
instance, then run `cd /opt/terrarium && mise run config-check` in the root shell and restart the service. They are on the data volume, so
upgrades and a new instance keep them. They are not in the backups: keep a copy.

**Upgrade, or change a setting or key.** Change `revision` or `settings` and run `terraform apply`, or run
`put_key` again. If the instance is off, start it. Otherwise, on the instance:

```bash
sudo systemctl restart terrarium
```

This checks out the commit, prepares the host with that commit's scripts, builds the images and runs `mise run up`.
If it fails it tries again every minute; `journalctl -u terrarium` says why. Migrations cannot be undone, so going
back to an older commit may need a [restore](#restore). Before an upgrade, [make a backup](#backups).

**An upgrade never replaces the instance.** cloud-init only clones the repository and starts
`terrarium.service`. Everything that can change is in `deploy/aws/instance`, which the service takes from the new
commit. Terraform ignores newer Ubuntu images and changed user data; Ubuntu installs its security updates itself.
A change that does need a new instance shows up in the plan as `must be replaced`, and AWS refuses it because of
`deletion_protection`.

**Replace the instance**, for example for a newer Ubuntu image. Wait until no run is active, because its sandbox is
on the old instance. Then:

```bash
terraform apply -var deletion_protection=false
terraform apply -replace=aws_instance.terrarium
```

The first command only lifts the protection, the second sets it again on the new instance. Terraform stops the old
instance, moves the data volume and creates the new one with the newest image and the configured `revision`. It
builds all images again and then has the same users, runs, logins and commit author. If the second command fails
halfway, repeat it.

**Commits by agents** have no author of yours until you set one, in the root shell:
`git config --global user.name ...` and `user.email ...`, then restart the service.

**Delete everything.**

```bash
terraform apply -var deletion_protection=false
volume="$(terraform output -raw data_volume_id)"
terraform state rm aws_ebs_volume.data
terraform destroy
aws ssm delete-parameters --names /terrarium/anthropic-api-key /terrarium/openai-api-key /terrarium/github-token /terrarium/github-app-private-key
aws ssm delete-parameters --names /terrarium/trigger-secrets/ci
aws ec2 delete-volume --volume-id "$volume"
```

`destroy` deletes the instance, all snapshots and backups, the network and the roles. It knows neither the keys nor,
after `state rm`, the data volume, so the last three commands delete those. List the secret of each trigger. Without the first command AWS refuses to
delete the instance and buckets that are not empty. Without `state rm`, `terraform destroy` refuses to start because of the
volume (`prevent_destroy`), and nothing is deleted.

## Data and backups

| What | Where | If the instance is replaced | If the data volume is lost |
|---|---|---|---|
| Users, runs, results, events (`terrarium`) and workflows (`temporal`, `temporal_visibility`) | Data volume | Kept | Back to the last backup |
| Generated keys (`/root/.terrarium`) | Data volume | Kept | New ones are made: everyone has to log in again |
| Your sandboxes, network policies and triggers (`/root/.terrarium/config`) | Data volume | Kept | Put them there again |
| Commit author (`/root/.gitconfig`) | Data volume | Kept | Set it again |
| Workspaces of ended runs | Snapshot bucket | Kept | Kept |
| API keys and settings | Parameter Store | Kept | Kept |
| Workspaces of active runs, images | Root disk | Runs fail; images are built again | Kept |

The data volume is a separate encrypted EBS volume, mounted at `/var/lib/terrarium`. The instance finds it by its id. If
it is not attached, `terrarium.service` fails and Postgres does not start, so there is never an empty database on
the root disk instead. It is formatted only if it starts with 16 MB of zeros, as a new volume does.

- To enlarge it, change `size` in `data.tf`, apply, and restart the instance. It cannot shrink.
- `mise run reset` does not delete the databases here.
- There is no migration for a deployment that has its databases on the root disk, because none exists: this came
  before the first one. `terrarium.service` would refuse to start there.

### Backups

`terrarium-backup.timer` copies all databases to the backup bucket once a night, after 03:00 UTC. It looks every 15
minutes whether the last night's backup is there. So a backup that was missed because the instance was off,
interrupted or failed is made up for within 15 minutes of the next start, and then again every 15 minutes
until one succeeds.

- **Consistent.** It is a copy of Postgres' files at one moment (`pg_basebackup`), with Terrarium's and Temporal's
  databases in the same state. Runs go on meanwhile.
- **Complete or not at all.** The copy is made and checked on the instance, and then uploaded. Each upload is a new version
  of the object `postgres.tar.gz`; the ones before it stay for 30 days after they were replaced. The newest never expires,
  also if the instance is off for months. Without users in the database, the backup fails.
- **Protected.** The instance may only write this one object. It cannot read, list or delete backups, so a compromised
  worker, which is root there, cannot destroy them. It could upload a useless one; the versions before it remain.
- **No keys in it.** It contains prompts, results, password hashes and hashes of API tokens. The generated keys are left out,
  because losing them costs only a new login. S3 encrypts the bucket, and public access is blocked.

Make one now, for example before an upgrade (on the instance):

```bash
sudo systemctl start terrarium-backup
```

**Check that backups work.** Nothing sends a message when they fail. `sudo -i` on the instance prints when the last one was made and
whether the last attempt failed; `journalctl -u terrarium-backup` says why. From your machine, this lists them
with their dates, also while the instance is off:

```bash
aws s3api list-object-versions --bucket "$(terraform output -raw backup_bucket)" \
  --query 'Versions[].[LastModified,Size,VersionId]' --output table
```

### Restore

A restore replaces all databases, those of Temporal too. The instance cannot read backups, so you give it a link,
which your own login creates.

**1. Choose the case.**

- *After a bad migration:* set `revision` back to the commit from before the upgrade and run `terraform apply`. Do not restart
  the service yet; it may be failing every minute, which does no harm.
- *The data volume is lost or damaged:* make Terraform forget it and create an empty one. This stops the instance,
  so start it again. A damaged volume stays in your account until you delete it.

  ```bash
  terraform state rm aws_ebs_volume.data
  terraform apply
  aws ec2 start-instances --instance-ids "$(terraform output -raw instance_id)"
  ```

- *Everything is lost but the backup bucket:* [deploy](#deploy) again, without creating an admin.

**2. Create the link**, on your machine. It works for an hour. Anyone who has it can download the backup.

```bash
aws s3 presign "s3://$(terraform output -raw backup_bucket)/postgres.tar.gz"
```

For an older backup, first make it the newest one, with its `VersionId` from the list above:

```bash
bucket="$(terraform output -raw backup_bucket)"
aws s3api copy-object --bucket "$bucket" --key postgres.tar.gz --copy-source "$bucket/postgres.tar.gz?versionId=..."
```

**3. Restore**, in the root shell on the instance, once the stack has started at least once:

```bash
/opt/terrarium/deploy/aws/instance/restore.sh 'https://...'
```

It downloads, unpacks and verifies the backup while the stack still runs. Only then does it stop the stack, exchange
the databases and start the stack again, with the configured `revision`. The replaced databases stay on the data volume, and the script
prints where: the volume needs room for both. Delete them when all is well, because they also hold data that you
may think is gone. To go back, stop the stack and exchange the directories by hand.

**What the restored state means.**

- **Everything after the backup is forgotten:** runs, and also changed passwords, disabled users and deleted API tokens.
  Check `mise run users list`, and repeat what was meant to lock someone out. What runs have done on GitHub stays.
- **Runs that were active at the time of the backup** go on where they were. That mostly means they fail, with
  `sandbox lost` or `timed out`, because their sandbox is gone. Follow up on them to continue.
- **Runs that were queued at that time start now**, even if they ran after the backup. That costs money again and can
  open a second pull request. To prevent it, cancel them in the web UI right away.
- **Runs whose snapshot has expired since** are marked as expired. A follow-up on one still works: it gets the earlier result and
  branch in a clean workspace, and says so.
- **Sandboxes that the restored database does not know** are deleted by the worker within 30 seconds, with their
  files. That is safe: the worker looks only at sandboxes of this deployment, and no run can use them anymore.
- **Snapshots that it does not know** are deleted from the bucket too, when the worker starts. So if you go back to the
  replaced databases, the runs after the backup are there, but follow-ups on them start in a clean workspace.
- **What was spent after the backup** no longer counts toward the daily limits.

## Security

**Who can read the keys.** The instance's role can read parameters under `/terrarium/` and nothing else there, and so
can everyone in the AWS account with that permission. On the instance, `start.sh` passes the keys to `mise run up`
in its environment. From there they go only to the gateway, and the secrets of triggers only to the webhook listener, as on a local machine: Docker keeps them in that container's
files, on the encrypted disk. They are not in the Terraform state, the user data, an image or the logs. Whoever
may open a session on the instance is root there and can read everything.

**What containers can get from AWS.**

| | Instance metadata service | Role |
|---|---|---|
| Sandboxes | No route | None |
| Gateway, web UI, webhook listener, Caddy, databases | Blocked | None |
| Server | Blocked | Its own: read snapshots |
| Worker | Blocked | Its own: read, write, list and delete snapshots |

- The metadata service answers only with a token (IMDSv2), and the hop limit of 1 keeps the token from leaving the
  host for a container. A firewall rule also rejects connections from containers to it.
- Server and worker still need S3. Raising the limit to 2 would give both the instance's role, and with it
  all keys. Instead the host requests credentials for two smaller roles, valid for an hour, and
  puts each into a file that only that container sees (`terrarium-credentials.timer`).
- The worker controls Docker, so it is root on the host anyway. Its role protects against mistakes, not against
  a compromised worker. For the server the boundary is real.
- `mise run test-isolation` shows that sandboxes cannot reach the address 169.254.169.254 when it belongs to the host.
  On EC2 it belongs to AWS's network, so this has to be tried there, without the suite's own copy
  of the address. The suite also does not test the hop limit, the firewall rule or the roles.

**Network.** No inbound rules, or one for port 443 with [`webhook_host`](#webhooks), and Terraform removes those that someone adds to the group. The instance has a public
address only because outgoing connections need one. They are limited to ports 443 and 80, the latter for
Ubuntu's and Debian's signed packages. Sandboxes get out only through the gateway, by host name and on port 443.

**Storage.** The disks are encrypted with the AWS managed key and the buckets with S3's. Public access to the buckets
is blocked. Terrarium deletes snapshots after 30 days, but only while the instance runs; a lifecycle rule
deletes them after 31 days in any case.

**Webhooks.** Strangers can reach Caddy and, through it, the listener. Neither has an API key or the Docker socket, but both
are on the network of the other services, and the listener can use the database. Whoever takes one over can go on from there. See the
[threat model](threat-model.md#35-runaway-spend) for floods.

**Terraform state** is a local file, `deploy/aws/terraform.tfstate`. It holds no keys, but ids of your account, your
settings and the address for alerts. Git ignores it. Keep a copy: without it Terraform cannot change or delete the deployment.
