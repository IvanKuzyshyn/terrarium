#!/bin/bash
# Stops the instance when nobody has used it for TERRARIUM_IDLE_MINUTES. terrarium-idle.timer runs it every
# minute. See "Automatic stop" in docs/aws.md for the rules.
set -euo pipefail
state=/run/terrarium
# When it cannot be told whether the stack is in use. Longer than building all images takes, and than a run.
limit=120

mkdir -p "$state"
# The first check after a boot.
[ -e "$state/used" ] || touch "$state/used" "$state/unknown"
minutes_since() { echo $((($(date +%s) - $(stat -c %Y "$state/$1")) / 60)); }

# Session Manager has one such process for each open shell and each tunnel, and the web UI and the API can only
# be reached through a tunnel. Checked before the runs: without a session, only a schedule can start one after that
# check.
if pgrep -f '^[^ ]*/ssm-session-worker( |$)' > /dev/null; then
  touch "$state/used"
  exit 0
fi

# Runs that should have ended an hour ago do not count: without a worker they would keep the instance on
# forever. Queued ones wait for other runs, so some run starts or ends in that time.
runs="$(timeout --kill-after=5 30 docker exec terrarium-postgres-1 psql -U terrarium -tAc "
  SELECT count(*) FROM runs
  WHERE (status IN ('queued', 'running') OR snapshot_status = 'pending')
    AND (SELECT max(greatest(created_at, ended_at, started_at + (spec->'limits'->>'ttl_seconds')::int * interval '1 second'))
      FROM runs) > now() - interval '1 hour'")" || runs=unknown

if [ "$runs" = unknown ] || ! systemctl is-active --quiet terrarium; then
  touch "$state/unknown"
fi
if [ "$runs" != unknown ] && [ "$runs" -gt 0 ]; then
  touch "$state/used"
  exit 0
fi

unused="$(minutes_since used)"
# Counted from when the stack was up, so that a missed backup is made first.
known="$(minutes_since unknown)"
idle="${TERRARIUM_IDLE_MINUTES:-$limit}"
if [ "$unused" -lt "$limit" ] && { [ "$unused" -lt "$idle" ] || [ "$known" -lt "$idle" ]; }; then
  exit 0
fi
# Does not count as use: one that fails is repeated every 15 minutes, and would keep the instance on.
if [ "$(systemctl is-active terrarium-backup)" = activating ]; then
  exit 0
fi

echo "Not used for $unused minutes: stopping the instance"
systemctl poweroff
