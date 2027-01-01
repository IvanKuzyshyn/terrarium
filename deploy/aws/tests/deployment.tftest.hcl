# Runs without an AWS account: the provider is a mock, which makes up what AWS would answer.

mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }
  mock_data "aws_ami" {
    defaults = { id = "ami-11111111111111111" }
  }
  mock_resource "aws_s3_bucket" {
    defaults = { arn = "arn:aws:s3:::snapshots" }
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
  revision = "1111111111111111111111111111111111111111"
}

run "deploy" {
  assert {
    condition     = length(aws_security_group.terrarium.ingress) == 0
    error_message = "Nothing may connect to the instance."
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
    condition     = aws_instance.terrarium.root_block_device[0].encrypted
    error_message = "The disk must be encrypted."
  }
  assert {
    condition     = one(one(aws_s3_bucket_server_side_encryption_configuration.snapshots.rule).apply_server_side_encryption_by_default).sse_algorithm == "AES256"
    error_message = "The bucket must be encrypted."
  }
  assert {
    condition = alltrue([
      aws_s3_bucket_public_access_block.snapshots.block_public_acls,
      aws_s3_bucket_public_access_block.snapshots.block_public_policy,
      aws_s3_bucket_public_access_block.snapshots.ignore_public_acls,
      aws_s3_bucket_public_access_block.snapshots.restrict_public_buckets,
    ])
    error_message = "The bucket must not become public."
  }
  assert {
    condition     = aws_s3_bucket_lifecycle_configuration.snapshots.rule[0].expiration[0].days > 30
    error_message = "The bucket must not delete snapshots before Terrarium does."
  }
  assert {
    condition     = aws_instance.terrarium.disable_api_termination && !aws_s3_bucket.snapshots.force_destroy
    error_message = "Data must be protected by default."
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
        Action   = ["ssm:GetParameter", "ssm:GetParameters"]
        Resource = "arn:aws:ssm:eu-north-1:123456789012:parameter/terrarium/*"
      },
      {
        Effect   = "Allow"
        Action   = "sts:AssumeRole"
        Resource = ["arn:aws:iam::123456789012:role/server", "arn:aws:iam::123456789012:role/worker"]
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

run "protection_can_be_switched_off" {
  variables {
    deletion_protection = false
  }
  assert {
    condition     = !aws_instance.terrarium.disable_api_termination && aws_s3_bucket.snapshots.force_destroy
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
