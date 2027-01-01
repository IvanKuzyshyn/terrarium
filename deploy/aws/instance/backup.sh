#!/bin/bash
# Copies all databases to S3. terrarium-backup.timer runs it every 15 minutes, but it makes only one backup per
# night, and tries again after a failure. `systemctl start terrarium-backup` always makes one.
set -euo pipefail
last=/var/lib/terrarium/last-backup
# The night begins at 03:00 UTC.
night="$(date -u -d '3 hours ago' +%F)"
if [ -n "${TRIGGER_UNIT:-}" ] && [ "$(cat "$last" 2> /dev/null)" = "$night" ]; then
  exit 0
fi

postgres=(docker exec terrarium-postgres-1)
users="$("${postgres[@]}" psql -U terrarium -tAc 'SELECT count(*) FROM users')"
if [ "$users" = 0 ]; then
  echo "There are no users: refusing to back up an empty database" >&2
  exit 1
fi

# A copy of the files, not a dump: it has Terrarium's and Temporal's databases at the same moment.
# Uploaded only when it is complete. The unit's PrivateTmp removes the file, also after an interruption.
file="$(mktemp /var/tmp/backup.XXXXXX)"
# `fast` writes at most 128 MB at once (shared_buffers); the default would spread that over minutes.
"${postgres[@]}" pg_basebackup -U terrarium -D - --checkpoint=fast --format=tar --wal-method=fetch --gzip > "$file"
# The last file that Postgres sends. tar also checks the compressed data up to its end.
tar -tzf "$file" global/pg_control > /dev/null
aws s3 cp --only-show-errors "$file" "s3://$TERRARIUM_BACKUP_BUCKET/postgres.tar.gz"
echo "$night" > "$last"
echo "Backed up $(stat -c %s "$file") bytes"
