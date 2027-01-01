variable "name" { type = string }
variable "region" { type = string }
variable "cluster_arn" { type = string }
variable "image" { type = string }
variable "ecr_repository_arn" { type = string }
variable "entry_point" { type = list(string) }
variable "stop_timeout_seconds" { type = number }

variable "run_as_service" {
  description = "False for a task that is only started by hand. The next five are then not needed."
  type        = bool
  default     = true
}

variable "subnet_ids" {
  type    = list(string)
  default = null
}

variable "security_group_id" {
  type    = string
  default = null
}

variable "desired_count" {
  type    = number
  default = null
}

variable "minimum_healthy_percent" {
  type    = number
  default = null
}

variable "maximum_percent" {
  type    = number
  default = null
}

variable "environment" {
  type    = map(string)
  default = {}
}

variable "injected_parameters" {
  description = "Environment variable name to SSM parameter ARN, resolved when the task starts."
  type        = map(string)
  default     = {}
}

variable "task_secret_arns" {
  description = "Secrets the running application reads itself."
  type        = list(string)
  default     = []
}

variable "cpu" {
  type    = number
  default = 256
}

variable "memory" {
  type    = number
  default = 512
}

variable "container_port" {
  type    = number
  default = 8080
}

variable "target_group_arn" {
  description = "Set only for a service behind the load balancer."
  type        = string
  default     = null
}

variable "health_check_grace_period_seconds" {
  type    = number
  default = null
}

variable "health_check_command" {
  type    = list(string)
  default = null
}

variable "health_check_start_period" {
  type    = number
  default = 0
}

variable "log_retention_days" {
  type    = number
  default = 30
}
