#!/bin/bash
# Waits until the stack is up, or says why it is not. Run by start-instance.sh on the operator's machine.
set -euo pipefail

# Session Manager ends a session after 20 minutes without input.
for _ in {1..180}; do
  case "$(systemctl show --property SubState --value terrarium)" in
    exited)
      echo "Terrarium is up."
      sh /opt/terrarium/deploy/aws/instance/login.sh
      exit
      ;;
    auto-restart)
      journalctl -u terrarium -n 20 --no-pager
      echo "TERRARIUM DID NOT START. It tries again every minute: repeat this command to wait for that."
      exit
      ;;
  esac
  sleep 5
done
echo "Terrarium is still starting. Repeat this command to go on waiting."
