# Runs without an AWS account: the provider is a mock, which makes up what AWS would answer.

mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }
  mock_data "aws_ami" {
    defaults = { id = "ami-11111111111111111" }
  }
  override_resource {
    target = aws_s3_bucket.snapshots
    values = { arn = "arn:aws:s3:::snapshots" }
  }
  override_resource {
    target = aws_s3_bucket.backups
    values = { arn = "arn:aws:s3:::backups" }
  }
  override_resource {
    target = aws_iam_role.instance
    values = { arn = "arn:aws:iam::123456789012:role/instance" }
  }
  override_resource {
    target = aws_iam_role.snapshots["server"]
    values = { arn = "arn:aws:iam::123456789012:role/server" }
  }
  override_resource {
    target = aws_iam_role.snapshots["worker"]
    values = { arn = "arn:aws:iam::123456789012:role/worker" }
  }
}

variables {
  revision    = "1111111111111111111111111111111111111111"
  alert_email = "you@example.com"
}

run "deploy" {
  assert {
    condition = (
      length(aws_security_group.terrarium.ingress) == 0 &&
      length(aws_eip.webhook) == 0 &&
      strcontains(aws_ssm_parameter.settings.value, "TERRARIUM_WEBHOOK_HOST=''\n")
    )
    error_message = "Nothing may connect to the instance, unless webhook_host is set."
  }
  assert {
    condition     = toset([for rule in aws_security_group.terrarium.egress : "${rule.protocol} ${rule.from_port}-${rule.to_port}"]) == toset(["tcp 443-443", "tcp 80-80"])
    error_message = "Only HTTPS and package downloads may leave."
  }
  assert {
    condition = (
      aws_instance.terrarium.metadata_options[0].http_tokens == "required" &&
      aws_instance.terrarium.metadata_options[0].http_put_response_hop_limit == 1
    )
    error_message = "Containers must not get the instance's credentials."
  }
  assert {
    condition     = aws_instance.terrarium.root_block_device[0].encrypted && aws_ebs_volume.data.encrypted
    error_message = "The disks must be encrypted."
  }
  assert {
    condition = alltrue([
      for encryption in [
        aws_s3_bucket_server_side_encryption_configuration.snapshots,
        aws_s3_bucket_server_side_encryption_configuration.backups,
      ] : one(one(encryption.rule).apply_server_side_encryption_by_default).sse_algorithm == "AES256"
    ])
    error_message = "The buckets must be encrypted."
  }
  assert {
    condition = alltrue([
      for block in [aws_s3_bucket_public_access_block.snapshots, aws_s3_bucket_public_access_block.backups] :
      block.block_public_acls && block.block_public_policy && block.ignore_public_acls && block.restrict_public_buckets
    ])
    error_message = "The buckets must not become public."
  }
  assert {
    condition     = aws_s3_bucket_lifecycle_configuration.snapshots.rule[0].expiration[0].days > 30
    error_message = "The bucket must not delete snapshots before Terrarium does."
  }
  assert {
    condition     = aws_instance.terrarium.disable_api_termination && !aws_s3_bucket.snapshots.force_destroy && !aws_s3_bucket.backups.force_destroy
    error_message = "Data must be protected by default."
  }
  assert {
    condition = (
      aws_volume_attachment.data.volume_id == aws_ebs_volume.data.id &&
      aws_volume_attachment.data.instance_id == aws_instance.terrarium.id &&
      aws_volume_attachment.data.stop_instance_before_detaching &&
      strcontains(aws_ssm_parameter.settings.value, "TERRARIUM_DATA_VOLUME='${aws_ebs_volume.data.id}'")
    )
    error_message = "The instance must have the data volume, know which one it is, and stop before it is detached."
  }
  assert {
    condition     = aws_s3_bucket_versioning.backups.versioning_configuration[0].status == "Enabled"
    error_message = "A new backup must not replace the ones before it."
  }
  assert {
    condition = (
      aws_s3_bucket_lifecycle_configuration.backups.rule[0].noncurrent_version_expiration[0].noncurrent_days == 30 &&
      length(aws_s3_bucket_lifecycle_configuration.backups.rule) == 1 &&
      length(aws_s3_bucket_lifecycle_configuration.backups.rule[0].expiration) == 0
    )
    error_message = "The newest backup must never expire."
  }
  assert {
    condition     = aws_instance.terrarium.instance_initiated_shutdown_behavior == "stop"
    error_message = "The instance shuts itself down when idle, and must not be deleted by that."
  }
  assert {
    condition     = strcontains(aws_ssm_parameter.settings.value, "TERRARIUM_IDLE_MINUTES='30'")
    error_message = "The instance must learn after which time to stop."
  }
  assert {
    condition = (
      aws_budgets_budget.monthly.budget_type == "COST" &&
      aws_budgets_budget.monthly.time_unit == "MONTHLY" &&
      aws_budgets_budget.monthly.limit_amount == "50" &&
      aws_budgets_budget.monthly.limit_unit == "USD" &&
      length(aws_budgets_budget.monthly.cost_filter) == 0
    )
    error_message = "The budget must be $50 a month for the whole account."
  }
  assert {
    condition = toset([for n in aws_budgets_budget.monthly.notification :
      "${n.notification_type} ${n.comparison_operator} ${n.threshold} ${n.threshold_type} ${join(",", n.subscriber_email_addresses)}"
      ]) == toset([
      "ACTUAL GREATER_THAN 80 PERCENTAGE you@example.com",
      "ACTUAL GREATER_THAN 100 PERCENTAGE you@example.com",
      "FORECASTED GREATER_THAN 100 PERCENTAGE you@example.com",
    ])
    error_message = "The alerts must come before the budget is used up."
  }

  # Written out in full, so that no permission is added unnoticed.
  assert {
    condition = jsondecode(aws_iam_role_policy.instance.policy).Statement == [
      {
        Effect = "Allow"
        Action = [
          "ssm:UpdateInstanceInformation",
          "ssmmessages:CreateControlChannel",
          "ssmmessages:CreateDataChannel",
          "ssmmessages:OpenControlChannel",
          "ssmmessages:OpenDataChannel",
        ]
        Resource = "*"
      },
      {
        Effect   = "Allow"
        Action   = ["ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath"]
        Resource = "arn:aws:ssm:eu-north-1:123456789012:parameter/terrarium/*"
      },
      {
        Effect   = "Allow"
        Action   = "sts:AssumeRole"
        Resource = ["arn:aws:iam::123456789012:role/server", "arn:aws:iam::123456789012:role/worker"]
      },
      {
        Effect   = "Allow"
        Action   = "s3:PutObject"
        Resource = "arn:aws:s3:::backups/postgres.tar.gz"
      },
    ]
    error_message = "The instance's role has other permissions than expected."
  }
  assert {
    condition = jsondecode(aws_iam_role_policy.snapshots["server"].policy).Statement == [
      { Effect = "Allow", Action = ["s3:GetObject"], Resource = "arn:aws:s3:::snapshots/runs/*" },
    ]
    error_message = "The server may only read snapshots."
  }
  assert {
    condition = jsondecode(aws_iam_role_policy.snapshots["worker"].policy).Statement == [
      { Effect = "Allow", Action = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"], Resource = "arn:aws:s3:::snapshots/runs/*" },
      { Effect = "Allow", Action = ["s3:ListBucket"], Resource = "arn:aws:s3:::snapshots" },
    ]
    error_message = "The worker has other permissions than expected."
  }
  assert {
    condition = alltrue([for role in aws_iam_role.snapshots :
      jsondecode(role.assume_role_policy).Statement[0].Principal == { AWS = "arn:aws:iam::123456789012:role/instance" }
    ])
    error_message = "Only the instance may use the roles for the bucket."
  }
}

# A mock does not know which changes replace an instance, so this checks that there is no change at all.
run "upgrade_keeps_the_instance" {
  variables {
    revision = "2222222222222222222222222222222222222222"
  }
  override_data {
    target = data.aws_ami.ubuntu
    values = { id = "ami-22222222222222222" }
  }
  assert {
    condition = (
      aws_instance.terrarium.ami == "ami-11111111111111111" &&
      strcontains(aws_instance.terrarium.user_data, "1111111111111111111111111111111111111111")
    )
    error_message = "A new revision or image must not replace or stop the instance."
  }
  assert {
    condition     = strcontains(aws_ssm_parameter.settings.value, "TERRARIUM_REVISION='2222222222222222222222222222222222222222'")
    error_message = "The instance must learn about the new revision."
  }
}

# What docs/aws.md says about replacing the instance on purpose.
run "replacement_keeps_the_volume" {
  plan_options {
    replace = [aws_instance.terrarium]
  }
  variables {
    revision = "2222222222222222222222222222222222222222"
  }
  override_data {
    target = data.aws_ami.ubuntu
    values = { id = "ami-22222222222222222" }
  }
  assert {
    condition     = aws_instance.terrarium.id != run.deploy.instance_id && aws_volume_attachment.data.instance_id == aws_instance.terrarium.id
    error_message = "The new instance must get the volume."
  }
  assert {
    condition     = aws_ebs_volume.data.id == run.deploy.data_volume_id
    error_message = "The volume must stay."
  }
  assert {
    condition = (
      aws_instance.terrarium.ami == "ami-22222222222222222" &&
      strcontains(aws_instance.terrarium.user_data, "2222222222222222222222222222222222222222")
    )
    error_message = "A new instance must start with the current image and revision."
  }
}

run "protection_can_be_switched_off" {
  variables {
    deletion_protection = false
  }
  assert {
    condition     = !aws_instance.terrarium.disable_api_termination && aws_s3_bucket.snapshots.force_destroy && aws_s3_bucket.backups.force_destroy
    error_message = "Without protection, destroy must be able to remove everything."
  }
}

run "refuses_a_branch" {
  command = plan
  variables {
    revision = "main"
  }
  expect_failures = [var.revision]
}

run "refuses_secrets" {
  command = plan
  variables {
    settings = { TERRARIUM_ANTHROPIC_API_KEY = "x" }
  }
  expect_failures = [var.settings]
}

run "refuses_quotes" {
  command = plan
  variables {
    settings = { TERRARIUM_GITHUB_REPOS = "a/b'; reboot '" }
  }
  expect_failures = [var.settings]
}

run "idle_period_can_be_changed" {
  variables {
    idle_minutes = 60
  }
  assert {
    condition     = strcontains(aws_ssm_parameter.settings.value, "TERRARIUM_IDLE_MINUTES='60'")
    error_message = "The instance must learn about the new period."
  }
}

run "refuses_to_stop_before_a_missed_backup" {
  command = plan
  variables {
    idle_minutes = 19
  }
  expect_failures = [var.idle_minutes]
}

run "webhooks_open_one_port" {
  variables {
    webhook_host = "hooks.example.com"
  }
  assert {
    condition = [for rule in aws_security_group.terrarium.ingress : "${rule.protocol} ${rule.from_port}-${rule.to_port} ${join(",", rule.cidr_blocks)}"] == [
      "tcp 443-443 0.0.0.0/0",
    ]
    error_message = "Only HTTPS may come in."
  }
  assert {
    condition     = one(aws_eip.webhook).instance == aws_instance.terrarium.id && output.webhook_address == one(aws_eip.webhook).public_ip
    error_message = "The DNS record needs an address that stays."
  }
  assert {
    condition     = strcontains(aws_ssm_parameter.settings.value, "TERRARIUM_WEBHOOK_HOST='hooks.example.com'")
    error_message = "The instance must learn for which name to get a certificate."
  }
  assert {
    condition     = aws_instance.terrarium.id == run.idle_period_can_be_changed.instance_id
    error_message = "Switching webhooks on must keep the instance."
  }
}

run "webhooks_can_be_switched_off_again" {
  assert {
    condition     = length(aws_security_group.terrarium.ingress) == 0 && length(aws_eip.webhook) == 0
    error_message = "The port must be closed again."
  }
}

run "refuses_a_url_as_webhook_host" {
  command = plan
  variables {
    webhook_host = "https://hooks.example.com"
  }
  expect_failures = [var.webhook_host]
}
