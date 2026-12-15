# Demo application infrastructure released by Oprelease on every push.
# Runs against real AWS, or against LocalStack when var.aws_endpoint is set
# (the Oprelease server sets TF_VAR_aws_endpoint for local runs).
terraform {
  required_version = ">= 1.6.0"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "5.80.0"
    }
  }
  # Partial config: bucket, key, region, lock table and endpoints are passed
  # by the Oprelease runner with -backend-config.
  backend "s3" {}
}

variable "aws_endpoint" {
  description = "Override AWS endpoint (LocalStack). Empty means real AWS."
  type        = string
  default     = ""
}

variable "region" {
  type    = string
  default = "us-east-1"
}

locals {
  local = var.aws_endpoint != ""
  name  = "oprelease-demo"
}

provider "aws" {
  region                      = var.region
  skip_credentials_validation = local.local
  skip_requesting_account_id  = local.local
  skip_metadata_api_check     = local.local
  s3_use_path_style           = local.local

  dynamic "endpoints" {
    for_each = local.local ? [1] : []
    content {
      s3       = var.aws_endpoint
      sqs      = var.aws_endpoint
      dynamodb = var.aws_endpoint
      sts      = var.aws_endpoint
    }
  }

  default_tags {
    tags = {
      managed-by = "oprelease"
      app        = local.name
    }
  }
}
