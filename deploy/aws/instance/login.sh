# shellcheck shell=sh
# Shown to everyone who opens a root shell, because nothing else reports a failed backup.
echo "Last backup of the databases: $(date -r /var/lib/terrarium/last-backup 2> /dev/null || echo none)"
if systemctl is-failed --quiet terrarium-backup; then
  echo "THE LAST ATTEMPT FAILED: journalctl -u terrarium-backup"
fi
