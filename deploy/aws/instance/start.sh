#!/bin/bash
# Starts the stack with the revision and settings from Terraform and the keys from Parameter Store. Run by
# terrarium.service at every boot; `systemctl restart terrarium` applies changes of any of them.
set -euo pipefail
cd /opt/terrarium

# First, so that an instance also stops if its start keeps failing.
systemctl link "$PWD"/deploy/aws/instance/terrarium-idle.service
systemctl enable --now "$PWD"/deploy/aws/instance/terrarium-idle.timer

deploy/aws/instance/setup.sh

settings="$(aws ssm get-parameter --name /terrarium/settings --query Parameter.Value --output text)"
set -a
eval "$settings"
set +a

if [ "$(git rev-parse HEAD)" != "$TERRARIUM_REVISION" ]; then
  git fetch origin "$TERRARIUM_REVISION"
  git checkout --detach "$TERRARIUM_REVISION"
  # The rest is up to the new revision's scripts.
  exec deploy/aws/instance/start.sh
fi

deploy/aws/instance/data-volume.sh

systemctl link "$PWD"/deploy/aws/instance/terrarium-{credentials,backup}.service
systemctl enable "$PWD"/deploy/aws/instance/terrarium-{credentials,backup}.timer
ln -sf "$PWD/deploy/aws/instance/login.sh" /etc/profile.d/terrarium.sh
systemctl daemon-reload
mkdir -p /run/terrarium
printf '%s\n' "$settings" > /run/terrarium/settings
systemctl start terrarium-credentials.service terrarium-credentials.timer terrarium-backup.timer

# The hop limit already keeps the instance's credentials from containers. This also closes the rest of the
# metadata service to them, whatever the limit is.
block=(DOCKER-USER -d 169.254.169.254 -j REJECT)
iptables -C "${block[@]}" 2> /dev/null || iptables -I "${block[@]}"

# A key that does not exist is not an error: the gateway says what is missing.
keys="$(aws ssm get-parameters --with-decryption --output json \
  --names /terrarium/anthropic-api-key /terrarium/openai-api-key /terrarium/github-token /terrarium/github-app-private-key)"
key() {
  printf '%s' "$keys" | jq -r --arg name "/terrarium/$1" '.Parameters[] | select(.Name == $name).Value'
}
TERRARIUM_ANTHROPIC_API_KEY="$(key anthropic-api-key)"
TERRARIUM_OPENAI_API_KEY="$(key openai-api-key)"
TERRARIUM_GITHUB_TOKEN="$(key github-token)"
TERRARIUM_GITHUB_APP_PRIVATE_KEY="$(key github-app-private-key)"
TERRARIUM_TRIGGER_SECRETS="$(aws ssm get-parameters-by-path --with-decryption --output json --path /terrarium/trigger-secrets |
  jq -r '.Parameters[] | (.Name | ltrimstr("/terrarium/trigger-secrets/")) + "=" + .Value')"
export TERRARIUM_ANTHROPIC_API_KEY TERRARIUM_OPENAI_API_KEY TERRARIUM_GITHUB_TOKEN TERRARIUM_GITHUB_APP_PRIVATE_KEY TERRARIUM_TRIGGER_SECRETS

mise run up
compose=(docker compose -f deploy/compose.yaml -f "$TERRARIUM_COMPOSE_OVERRIDE")
# `mise run up` has started the listener only if a trigger needs it.
if [ -n "$TERRARIUM_WEBHOOK_HOST" ] && [ -n "$("${compose[@]}" ps --quiet webhook)" ]; then
  "${compose[@]}" up -d --no-deps webhook-https
else
  "${compose[@]}" rm -fs webhook-https
fi
# Each start can leave the images of an earlier build behind, and a full disk stops Postgres.
docker image prune --force
