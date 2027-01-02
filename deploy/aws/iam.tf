data "aws_caller_identity" "current" {}

# Used by the host only. Containers cannot get its credentials.
resource "aws_iam_role" "instance" {
  name_prefix = "terrarium-instance-"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRole"
      Principal = { Service = "ec2.amazonaws.com" }
    }]
  })
}

resource "aws_iam_instance_profile" "instance" {
  name_prefix = "terrarium-"
  role        = aws_iam_role.instance.name
}

resource "aws_iam_role_policy" "instance" {
  role = aws_iam_role.instance.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        # What Session Manager needs. Not AmazonSSMManagedInstanceCore, which can also read every parameter
        # of the account.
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
        # No permission for KMS is needed: the parameters use the AWS managed key.
        Effect   = "Allow"
        Action   = ["ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath"]
        Resource = "arn:aws:ssm:${var.region}:${data.aws_caller_identity.current.account_id}:parameter/terrarium/*"
      },
      {
        Effect   = "Allow"
        Action   = "sts:AssumeRole"
        Resource = [for role in aws_iam_role.snapshots : role.arn]
      },
      {
        # Writing only: whoever takes over the instance can neither delete backups nor read older ones.
        Effect   = "Allow"
        Action   = "s3:PutObject"
        Resource = "${aws_s3_bucket.backups.arn}/postgres.tar.gz"
      },
    ]
  })
}

# One role each, because the server only hands snapshots out.
locals {
  snapshot_statements = {
    server = [
      { Effect = "Allow", Action = ["s3:GetObject"], Resource = "${aws_s3_bucket.snapshots.arn}/runs/*" },
    ]
    worker = [
      { Effect = "Allow", Action = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"], Resource = "${aws_s3_bucket.snapshots.arn}/runs/*" },
      { Effect = "Allow", Action = ["s3:ListBucket"], Resource = aws_s3_bucket.snapshots.arn },
    ]
  }
}

resource "aws_iam_role" "snapshots" {
  for_each    = toset(["server", "worker"])
  name_prefix = "terrarium-${each.key}-"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRole"
      Principal = { AWS = aws_iam_role.instance.arn }
    }]
  })
}

resource "aws_iam_role_policy" "snapshots" {
  for_each = aws_iam_role.snapshots
  role     = each.value.id
  policy   = jsonencode({ Version = "2012-10-17", Statement = local.snapshot_statements[each.key] })
}
