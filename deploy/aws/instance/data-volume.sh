#!/bin/bash
# Mounts the data volume and makes Postgres and `mise run up` keep their data there. Without the volume it
# fails, and with it the start of the stack: an empty database on the root disk would look like a working one.
set -euo pipefail
data=/var/lib/terrarium

if ! mountpoint --quiet "$data"; then
  # Device names such as /dev/nvme1n1 depend on the order in which the volumes appear. This link, from udev,
  # contains the volume's id.
  device="/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_${TERRARIUM_DATA_VOLUME/-/}"
  if [ ! -b "$device" ]; then
    echo "The data volume $TERRARIUM_DATA_VOLUME is not attached" >&2
    exit 1
  fi
  mkdir -p "$data"
  # A new volume is all zeros. Anything else is not formatted, even if it is not a file system that can be
  # mounted: it may be a damaged one.
  if cmp --silent --bytes=16M /dev/zero "$device"; then
    mkfs.ext4 -q "$device"
    mount "$device" "$data"
    # Only here: if they are missing later, something is wrong. 999 is `postgres` in its image.
    install -d -m 700 -o 999 -g 999 "$data/postgres"
    install -d -m 700 "$data/keys"
  else
    mount "$device" "$data"
  fi
  # For a volume that was enlarged.
  resize2fs "$device"
fi

# -T fails if there is a directory with keys already.
ln -sfnT "$data/keys" /root/.terrarium
ln -sfnT "$data/gitconfig" /root/.gitconfig

# Created here and not by Compose, so that it is the same volume for every command, whichever Compose files it
# uses. Docker does not start Postgres if the directory is missing.
volume=terrarium_postgres-data
docker volume create --label com.docker.compose.project=terrarium --label com.docker.compose.volume=postgres-data \
  --opt type=none --opt o=bind --opt "device=$data/postgres" "$volume"
if [ "$(docker volume inspect --format '{{.Options.device}}' "$volume")" != "$data/postgres" ]; then
  echo "The Docker volume $volume existed already and is on the root disk" >&2
  exit 1
fi
