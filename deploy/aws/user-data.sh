# shellcheck shell=bash
# The start of the instance's user data, added to it by instance.tf. Runs once, at the first boot, so it does only
# what start.sh cannot do for itself. Everything else can then change without a new instance.
set -eu

# start.sh enables this timer, which stops an unused instance. In case the instance never gets that far:
systemd-run --on-active=2h sh -c 'systemctl is-enabled --quiet terrarium-idle.timer || systemctl poweroff'

echo "AWS_REGION=$AWS_REGION" > /etc/default/terrarium

# Without the agent nobody can reach the instance. Canonical's images should have it.
snap list amazon-ssm-agent || snap install amazon-ssm-agent --classic

until git clone https://github.com/IvanKuzyshyn/terrarium.git /opt/terrarium; do sleep 10; done
git -C /opt/terrarium checkout --detach "$TERRARIUM_REVISION"
# Linked, not copied, so a new revision also brings new units.
systemctl enable --now --no-block /opt/terrarium/deploy/aws/instance/terrarium.service
