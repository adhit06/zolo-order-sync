terraform {
  required_version = ">= 1.8" # mock_provider in tests

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }

  # State is described in DECISIONS.md, not built: an S3 backend with locking,
  # one state file per environment.
}

provider "aws" {
  region = var.region
}
