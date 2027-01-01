# Terrarium on AWS

`deploy/aws` runs the stack of `deploy/compose.yaml` on one EC2 instance, with gVisor. Nothing can connect to
the instance from the internet: you reach it through AWS Session Manager.

> **Not verified on AWS yet** ([#40](https://github.com/IvanKuzyshyn/terrarium/issues/40)). Also still missing:
> a separate disk with backups for the databases ([#38](https://github.com/IvanKuzyshyn/terrarium/issues/38)), so
> losing the instance loses all users and runs, and the automatic stop with a budget alert
> ([#39](https://github.com/IvanKuzyshyn/terrarium/issues/39)), so you have to stop the instance yourself.

## Cost

US dollars per month in `eu-north-1`, without tax and model usage:

| | Price | Always on (730 h) | 8 h on 22 days (176 h) | 320 h |
|---|---|---|---|---|
| `t4g.xlarge` | $0.1376 per hour | 100.45 | 24.22 | 44.03 |
| Public IPv4 address, only while running | $0.005 per hour | 3.65 | 0.88 | 1.60 |
| Disk, 40 GB gp3, also while stopped | $0.0836 per GB | 3.34 | 3.34 | 3.34 |
| Snapshots in S3, for 10 GB | $0.023 per GB | 0.23 | 0.23 | 0.23 |
| **Total** | | **107.67** | **28.67** | **49.20** |

**Always on costs about twice the budget of $50 to 60.** That budget pays for 325 to 395 hours.

- On top: more than 100 GB a month of traffic to the internet, and CPU bursts. Above an average of 40% of its
  CPU the instance costs up to $0.096 more per hour.
- There is no NAT gateway: at $0.046 per hour it would add $34 a month.
- Prices are from AWS's public price lists, published on 2026-12-29 (EC2, EBS, NAT) and 2026-12-14 (addresses,
  S3) and read on 2027-01-01. The same on the price pages:
  [EC2](https://aws.amazon.com/ec2/pricing/on-demand/), [EBS](https://aws.amazon.com/ebs/pricing/),
  [VPC](https://aws.amazon.com/vpc/pricing/), [S3](https://aws.amazon.com/s3/pricing/).

## Deploy

You need an AWS account with a login that may create networks, instances, roles, buckets and parameters, the
[AWS CLI](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html) version 2 with its
[Session Manager plugin](https://docs.aws.amazon.com/systems-manager/latest/userguide/session-manager-working-with-install-plugin.html),
and Terraform and jq, which `mise install` provides.

**1. Store the keys.** They go from your terminal to Parameter Store, encrypted, and never through Terraform. Only
the Anthropic key is needed for a start; see the [README](../README.md#prerequisites) for what each enables.

```bash
export AWS_REGION=eu-north-1
put_key() {
  printf '%s: ' "$1"; read -rs value; echo
  printf '%s' "$value" | jq -Rs --arg name "/terrarium/$1" \
    '{Name: $name, Value: ., Type: "SecureString", Overwrite: true}' |
    aws ssm put-parameter --cli-input-json file:///dev/stdin
  unset value
}
put_key anthropic-api-key
put_key openai-api-key
put_key github-token
```

**2. Describe the deployment** in `deploy/aws/terraform.tfvars`, which git ignores:

```hcl
# A commit on main, in full: git rev-parse origin/main
revision = "..."
# Any setting from the README, such as TERRARIUM_MAX_RUNS. Never a key.
settings = {
  TERRARIUM_GITHUB_REPOS = "octocat/Hello-World,expressjs/cors"
}
```

`region` and `instance_type` (arm64 only) can be set too.

**3. Create it.**

```bash
cd deploy/aws
terraform init
terraform apply
```

**4. Open a shell on the instance** and wait until the stack runs. The first start builds all images, which takes
several minutes.

```bash
aws ssm start-session --target "$(terraform output -raw instance_id)"
sudo -i
journalctl -fu terrarium     # until "Finished terrarium.service"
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

## Operate

**Stop and start.** A stopped instance costs only its storage. After a start, the stack is back in a few minutes.

```bash
aws ec2 stop-instances --instance-ids "$(terraform output -raw instance_id)"
aws ec2 start-instances --instance-ids "$(terraform output -raw instance_id)"
```

**Upgrade, or change a setting or key.** Change `revision` or `settings` and run `terraform apply`, or run
`put_key` again. Then, on the instance:

```bash
sudo systemctl restart terrarium
```

This checks out the commit, prepares the host with that commit's scripts, builds the images and runs `mise run up`.
If it fails it tries again every minute; `journalctl -u terrarium` says why. Migrations cannot be undone, so going
back to an older commit may not work.

**An upgrade never replaces the instance.** cloud-init only clones the repository and starts
`terrarium.service`. Everything that can change is in `deploy/aws/instance`, which the service takes from the new
commit. Terraform ignores newer Ubuntu images and changed user data; Ubuntu installs its security updates itself.
A change that does need a new instance, such as another subnet, shows up in the plan as `must be replaced`, and
AWS refuses it because of `deletion_protection`. Do not force it before #38: the databases are on the instance's disk.

**Commits by agents** have no author of yours until you set one, in the root shell:
`git config --global user.name ...` and `user.email ...`, then restart the service.

**Delete everything.**

```bash
terraform apply -var deletion_protection=false
terraform destroy
aws ssm delete-parameters --names /terrarium/anthropic-api-key /terrarium/openai-api-key /terrarium/github-token
```

`destroy` deletes the instance with its disk, all snapshots, the network and the roles. It does not know the keys,
so the last command deletes them. Without the first command, AWS refuses to delete the instance and a bucket that is not
empty. `destroy` may have removed smaller parts by then; `terraform apply` brings them back.

## Security

**Who can read the keys.** The instance's role can read parameters under `/terrarium/` and nothing else there, and so
can everyone in the AWS account with that permission. On the instance, `start.sh` passes the keys to `mise run up`
in its environment. From there they go only to the gateway, as on a local machine: Docker keeps them in that container's
files, on the encrypted disk. They are not in the Terraform state, the user data, an image or the logs. Whoever
may open a session on the instance is root there and can read everything.

**What containers can get from AWS.**

| | Instance metadata service | Role |
|---|---|---|
| Sandboxes | No route | None |
| Gateway, web UI, databases | Blocked | None |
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

**Network.** No inbound rules, and Terraform removes those that someone adds to the group. The instance has a public
address only because outgoing connections need one. They are limited to ports 443 and 80, the latter for
Ubuntu's and Debian's signed packages. Sandboxes get out only through the gateway, by host name and on port 443.

**Storage.** The disk is encrypted with the AWS managed key and the bucket with S3's. Public access to the bucket
is blocked. Terrarium deletes snapshots after 30 days, but only while the instance runs; a lifecycle rule
deletes them after 31 days in any case.

**Terraform state** is a local file, `deploy/aws/terraform.tfstate`. It holds no keys, but ids of your account and your
settings. Git ignores it. Keep a copy: without it Terraform cannot change or delete the deployment.
