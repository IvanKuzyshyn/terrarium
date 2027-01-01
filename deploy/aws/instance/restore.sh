#!/bin/bash
# Replaces all databases with those of a backup: restore.sh URL. See docs/aws.md for the URL and for what
# happens to users and runs.
set -euo pipefail
cd /opt/terrarium
data=/var/lib/terrarium
new="$data/postgres.new"
old="$data/postgres.$(date -u +%Y%m%dT%H%M%SZ)"
mountpoint "$data"

# The current databases stay in use until the backup is unpacked and its checksums are right.
rm -rf "$new"
install -d -m 700 -o 999 -g 999 "$new"
curl -fsS "$1" | tar -xz --numeric-owner -C "$new"
docker compose -f deploy/compose.yaml run --rm --no-deps -v "$new:/backup:ro" postgres pg_verifybackup /backup

systemctl stop terrarium
docker compose -f deploy/compose.yaml stop
# Missing if a restore was interrupted here.
if [ -d "$data/postgres" ]; then
  mv "$data/postgres" "$old"
  echo "The replaced databases are in $old. Delete them when you no longer need them."
fi
mv "$new" "$data/postgres"
systemctl start terrarium
