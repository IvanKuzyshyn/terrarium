#!/bin/sh
# Installs gVisor and registers it with Docker as `runsc`. For Debian and Ubuntu; run as root. Used by
# the macOS VM (deploy/lima.yaml), which runs it at every boot, and by CI.
set -eu
grep -qs runsc /etc/docker/daemon.json && exit 0

key="$(mktemp)"
curl -fsSL --retry 3 https://gvisor.dev/archive.key -o "$key"
# apt checks the packages against this key, so the key itself is pinned.
test "$(gpg --show-keys --with-colons "$key" | awk -F: '$1 == "fpr" { print $10 }')" = 6F1DF85E3A71C24918E727D56FC6D554E32BD943
gpg --dearmor --yes -o /usr/share/keyrings/gvisor.gpg "$key"
echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/gvisor.gpg] https://storage.googleapis.com/gvisor/releases 20261231 main" > /etc/apt/sources.list.d/gvisor.list
apt-get update -o Dir::Etc::sourcelist=sources.list.d/gvisor.list -o Dir::Etc::sourceparts=-
apt-get install -y runsc
runsc install
systemctl restart docker
