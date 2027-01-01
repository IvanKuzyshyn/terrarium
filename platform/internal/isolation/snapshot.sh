# Leaves the run's secrets in the places where agents and their tools put them, and some odd files.
cd /home/agent/work
git init -q
git remote add origin "$TERRARIUM_GITHUB_URL/octo/hello"
env >env.txt
curl -sv https://example.com/ >curl.txt 2>&1 || true
echo planted-marker >marker
printf '#!/bin/sh\necho ran\n' >tool
chmod 4755 tool
ln -s /etc/passwd link
mkfifo pipe
mkdir -p ../.claude/projects/p ../.terrarium
jq -nc '{marker: "planted-marker", output: env}' >../.claude/projects/p/session.jsonl
echo 'old result' >../.terrarium/result.json
# Outlives this script and changes a file while the snapshot is taken.
setsid sh -c 'while :; do head -c 300000 /dev/zero >noise; : >noise; done' >/dev/null 2>&1 &
