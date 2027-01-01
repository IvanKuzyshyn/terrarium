#!/bin/bash
# Starts the instance, from your machine and with your AWS login, and waits until Terrarium is up.
set -euo pipefail
cd "$(dirname "$0")"
instance="$(terraform output -raw instance_id)"
AWS_REGION="$(terraform output -raw region)"
export AWS_REGION

aws ec2 start-instances --instance-ids "$instance" > /dev/null
echo "Starting $instance. This takes a few minutes."
tries=0
until [ "$(aws ssm get-connection-status --target "$instance" --query Status --output text)" = connected ]; do
  tries=$((tries + 1))
  if [ "$tries" = 60 ]; then
    echo "Session Manager cannot reach the instance after 5 minutes. Look at its log in the EC2 console." >&2
    exit 1
  fi
  sleep 5
done
# Not Run Command, for which the instance's role would need more permissions.
aws ssm start-session --target "$instance" --document-name AWS-StartNonInteractiveCommand \
  --parameters '{"command":["sudo /opt/terrarium/deploy/aws/instance/wait.sh"]}'
cat << END
For the web UI, run this and open http://localhost:3000:
  aws ssm start-session --region $AWS_REGION --target $instance \\
    --document-name AWS-StartPortForwardingSession --parameters portNumber=3000,localPortNumber=3000
END
