variable "name" {
  description = "Prefix for every resource, e.g. order-sync-staging."
  type        = string
  default     = "order-sync"

  # The target group is "<name>-api" and may have 32 characters. RDS refuses a
  # dash at the end or two in a row.
  validation {
    condition     = can(regex("^[a-z][a-z0-9]*(-[a-z0-9]+)*$", var.name)) && length(var.name) <= 28
    error_message = "name must be at most 28 lowercase letters and digits, in words joined by single dashes"
  }
}

variable "region" {
  type    = string
  default = "ap-southeast-1"
}

# The network exists already.
variable "vpc_id" {
  type = string
}

variable "private_subnet_ids" {
  description = "Tasks, database and the internal load balancer. Need a NAT gateway or VPC endpoints."
  type        = list(string)
}

variable "public_subnet_ids" {
  description = "Only used when the load balancer is internet facing."
  type        = list(string)
  default     = []
}

variable "image" {
  description = "Image in ECR, by digest, so that staging and production run the same bytes."
  type        = string

  validation {
    condition     = can(regex("^[0-9]{12}\\.dkr\\.ecr\\.[a-z0-9-]+\\.amazonaws\\.com/[^@]+@sha256:[0-9a-f]{64}$", var.image))
    error_message = "image must be in ECR, the only registry the tasks may pull from, and pinned by digest: <account>.dkr.ecr.<region>.amazonaws.com/<repository>@sha256:..."
  }
}

variable "ecr_repository_arn" {
  type = string
}

variable "certificate_arn" {
  description = "ACM certificate for the HTTPS listener."
  type        = string
}

# The API has no authentication of its own, so it is private unless asked.
variable "alb_internal" {
  type    = bool
  default = true
}

variable "alb_allowed_cidrs" {
  description = "Who may call the API."
  type        = list(string)
}

variable "erp_base_url" {
  description = "Read by the worker only. Stored as a SecureString parameter."
  type        = string
  sensitive   = true

  validation {
    condition     = can(regex("^https?://[^/]+", var.erp_base_url))
    error_message = "erp_base_url must start with http:// or https://"
  }
}

variable "stop_timeout_seconds" {
  description = "How long ECS waits after SIGTERM before SIGKILL. Fargate allows 120."
  type        = number
  default     = 30

  # Below 23 the API cannot finish its 20s shutdown and flush its traces.
  validation {
    condition     = var.stop_timeout_seconds >= 23 && var.stop_timeout_seconds <= 120
    error_message = "stop_timeout_seconds must be between 23 and 120"
  }
}

variable "drain_grace_seconds" {
  description = "How long the worker lets in-flight jobs finish."
  type        = number
  default     = 20

  # The worker requires ERP timeout (10s) < drain grace < lease (30s).
  validation {
    condition     = var.drain_grace_seconds > 10 && var.drain_grace_seconds < 30
    error_message = "drain_grace_seconds must be between 11 and 29"
  }
}

variable "api_count" {
  type    = number
  default = 2
}

variable "worker_count" {
  type    = number
  default = 2
}

variable "db_instance_class" {
  type    = string
  default = "db.t4g.small"
}

variable "db_multi_az" {
  type    = bool
  default = true
}
