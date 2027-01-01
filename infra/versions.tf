terraform {
  required_version = ">= 1.10" # -target-file, for the first step of a release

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
