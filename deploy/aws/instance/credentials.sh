#!/bin/bash
# Gives the server and the worker credentials of their own roles, as files. They cannot get any from the
# instance metadata service: that would hand them the instance's role, which can read the API keys.
set -euo pipefail
umask 077

renew() {
  local dir="/run/terrarium/$1" role="$2" user="$3"
  install -d -m 700 -o "$user" -g "$user" "$dir"
  aws sts assume-role --role-arn "$role" --role-session-name "terrarium-$1" \
    --query Credentials --output json > "$dir/new"
  chown "$user:$user" "$dir/new"
  mv "$dir/new" "$dir/credentials.json"
}

renew worker "$TERRARIUM_WORKER_ROLE" 0
# `nonroot` in deploy/Dockerfile.
renew server "$TERRARIUM_SERVER_ROLE" 65532
