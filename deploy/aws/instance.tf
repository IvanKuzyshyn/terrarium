# Same release as the local VM (deploy/lima.yaml).
data "aws_ami" "ubuntu" {
  owners      = ["099720109477"] # Canonical
  most_recent = true
  filter {
    name   = "name"
    values = ["ubuntu/images/hvm-ssd-gp3/ubuntu-resolute-26.04-arm64-server-*"]
  }
}

resource "aws_instance" "terrarium" {
  ami                     = data.aws_ami.ubuntu.id
  instance_type           = var.instance_type
  subnet_id               = aws_subnet.terrarium.id
  vpc_security_group_ids  = [aws_security_group.terrarium.id]
  iam_instance_profile    = aws_iam_instance_profile.instance.name
  disable_api_termination = var.deletion_protection
  # instance/idle.sh shuts the instance down. `terminate` would delete it.
  instance_initiated_shutdown_behavior = "stop"

  user_data = join("\n", [
    "#!/bin/bash",
    "export AWS_REGION=${var.region} TERRARIUM_REVISION=${var.revision}",
    file("${path.module}/user-data.sh"),
  ])

  metadata_options {
    http_tokens = "required"
    # The answer with the token does not survive the hop into a container.
    http_put_response_hop_limit = 1
  }

  root_block_device {
    volume_type = "gp3"
    volume_size = 40
    encrypted   = true
  }

  tags = { Name = "terrarium" }

  lifecycle {
    # Both change with time and matter only to a new instance. A new image would replace this one and
    # end its runs, and new user data would stop it for nothing.
    ignore_changes = [ami, user_data]
  }

  # The first boot needs all of these.
  depends_on = [
    aws_route_table_association.terrarium,
    aws_iam_role_policy.instance,
    aws_iam_role_policy.snapshots,
    aws_ssm_parameter.settings,
  ]
}

# Read by instance/start.sh at every start, so a change reaches the instance without replacing it.
resource "aws_ssm_parameter" "settings" {
  name = "/terrarium/settings"
  type = "String"
  value = join("\n", [for name, value in merge(var.settings, {
    TERRARIUM_REVISION          = var.revision
    TERRARIUM_SNAPSHOT_BUCKET   = aws_s3_bucket.snapshots.bucket
    TERRARIUM_SNAPSHOT_REGION   = var.region
    TERRARIUM_SNAPSHOT_ENDPOINT = "" # Amazon S3
    TERRARIUM_WORKER_ROLE       = aws_iam_role.snapshots["worker"].arn
    TERRARIUM_SERVER_ROLE       = aws_iam_role.snapshots["server"].arn
    TERRARIUM_DATA_VOLUME       = aws_ebs_volume.data.id
    TERRARIUM_BACKUP_BUCKET     = aws_s3_bucket.backups.bucket
    TERRARIUM_IDLE_MINUTES      = var.idle_minutes
    TERRARIUM_WEBHOOK_HOST      = var.webhook_host
    TERRARIUM_COMPOSE_OVERRIDE  = "deploy/aws/instance/compose.yaml"
  }) : "${name}='${value}'"])
}
