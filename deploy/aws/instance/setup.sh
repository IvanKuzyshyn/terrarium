#!/bin/bash
# Installs what the stack needs on the host. Runs before every start and changes nothing if all is there.
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive

packages=(docker.io docker-compose-v2 docker-buildx awscli curl git gpg iptables jq make openssl)
if ! dpkg -s "${packages[@]}" > /dev/null 2>&1; then
  # Ubuntu's own updates may run at the same time.
  apt-get -o DPkg::Lock::Timeout=600 update
  apt-get -o DPkg::Lock::Timeout=600 install -y --no-install-recommends "${packages[@]}"
fi

deploy/install-gvisor.sh

# Only runs the tasks in mise.toml. The tools listed there are for development.
mise=/usr/local/bin/mise
checksum="48eadba755372e3598eda52a8069df946ac03ff7a443d2129690948baff5d197"
if ! echo "$checksum  $mise" | sha256sum --check --status 2> /dev/null; then
  curl -fsSL --retry 3 -o "$mise.new" https://github.com/jdx/mise/releases/download/v2026.12.23/mise-v2026.12.23-linux-arm64
  echo "$checksum  $mise.new" | sha256sum --check --status
  chmod 755 "$mise.new"
  mv "$mise.new" "$mise"
fi
mise trust --quiet
mise settings task_run_auto_install=false
