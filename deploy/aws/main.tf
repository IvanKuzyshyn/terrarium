terraform {
  required_version = "~> 1.17.0"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "6.75.0"
    }
  }
}

provider "aws" {
  region = var.region
  default_tags {
    tags = { Project = "terrarium" }
  }
}

variable "region" {
  type    = string
  default = "eu-north-1"
}

variable "instance_type" {
  description = "An arm64 type. Changing it stops the instance for a moment and keeps its disk."
  type        = string
  default     = "t4g.xlarge"
}

variable "revision" {
  description = "Commit of github.com/IvanKuzyshyn/terrarium that the instance builds and runs."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-f]{40}$", var.revision))
    error_message = "Use the full commit id: a branch or tag can move."
  }
}

variable "settings" {
  description = "Settings of the stack, such as TERRARIUM_GITHUB_REPOS. Not for secrets: they would end up in the state."
  type        = map(string)
  default     = {}
  validation {
    condition = alltrue([for name, value in var.settings :
      can(regex("^TERRARIUM_[A-Z_]+$", name)) && !can(regex("KEY|TOKEN|SECRET|PASSWORD", name))
    ])
    error_message = "Names must start with TERRARIUM_ and must not be those of secrets."
  }
  validation {
    # The instance's shell reads them in single quotes.
    condition     = alltrue([for value in values(var.settings) : !can(regex("['\n]", value))])
    error_message = "Values must not contain single quotes or line breaks."
  }
}

variable "idle_minutes" {
  description = "The instance stops after this time without runs and without an open Session Manager session."
  type        = number
  default     = 30
  validation {
    # A missed backup starts within 16 minutes after the stack is up. After 120, idle.sh stops the instance anyway.
    condition     = var.idle_minutes >= 20 && var.idle_minutes <= 120 && floor(var.idle_minutes) == var.idle_minutes
    error_message = "Use a whole number from 20 to 120."
  }
}

variable "alert_email" {
  description = "AWS sends the budget alerts here."
  type        = string
}

variable "deletion_protection" {
  description = "Set to false, and apply, before `terraform destroy`. Until then AWS refuses to delete the instance and buckets that are not empty. The data volume has a protection of its own."
  type        = bool
  default     = true
}

output "instance_id" {
  value = aws_instance.terrarium.id
}

output "region" {
  value = var.region
}

output "backup_bucket" {
  value = aws_s3_bucket.backups.bucket
}

output "data_volume_id" {
  value = aws_ebs_volume.data.id
}
