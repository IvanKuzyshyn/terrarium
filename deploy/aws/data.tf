# Postgres and the generated keys (instance/data-volume.sh), so that they outlive the instance.
resource "aws_ebs_volume" "data" {
  availability_zone = aws_subnet.terrarium.availability_zone
  type              = "gp3"
  # Can only grow.
  size      = 10
  encrypted = true
  tags      = { Name = "terrarium-data" }

  lifecycle {
    # EBS has no protection of its own. This makes `terraform destroy` fail before it deletes anything.
    prevent_destroy = true
  }
}

resource "aws_volume_attachment" "data" {
  volume_id   = aws_ebs_volume.data.id
  instance_id = aws_instance.terrarium.id
  # Required, but the instance sees an NVMe device and finds it by the volume's id.
  device_name = "/dev/sdf"
  # Before the instance is replaced: a mounted volume cannot be detached.
  stop_instance_before_detaching = true
}

# Not the bucket for snapshots, where the worker may delete.
resource "aws_s3_bucket" "backups" {
  bucket_prefix = "terrarium-backups-"
  force_destroy = !var.deletion_protection
}

resource "aws_s3_bucket_public_access_block" "backups" {
  bucket                  = aws_s3_bucket.backups.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_server_side_encryption_configuration" "backups" {
  bucket = aws_s3_bucket.backups.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

# Every backup is a new version of the same object, and nothing on the instance may delete versions.
resource "aws_s3_bucket_versioning" "backups" {
  bucket = aws_s3_bucket.backups.id
  versioning_configuration {
    status = "Enabled"
  }
}

resource "aws_s3_bucket_lifecycle_configuration" "backups" {
  bucket = aws_s3_bucket_versioning.backups.bucket
  rule {
    id     = "expire-replaced-backups"
    status = "Enabled"
    filter {}
    # Not `expiration`: the newest backup stays, however long the instance is off or backups fail.
    noncurrent_version_expiration {
      noncurrent_days = 30
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }
}
