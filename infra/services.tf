resource "aws_ecs_cluster" "this" {
  name = var.name

  # The same rule the worker checks at start, caught before anything changes.
  lifecycle {
    precondition {
      condition     = var.stop_timeout_seconds > var.drain_grace_seconds + 8
      error_message = "stop_timeout_seconds must be more than drain_grace_seconds + 8"
    }
  }
}

resource "aws_ssm_parameter" "erp_base_url" {
  name  = "/${var.name}/worker/erp-base-url"
  type  = "SecureString"
  value = var.erp_base_url
}

locals {
  db_secret_arn = aws_db_instance.this.master_user_secret[0].secret_arn

  # No password here: it is read from DB_SECRET_ARN.
  database_environment = {
    DATABASE_URL  = "postgres://${aws_db_instance.this.username}@${aws_db_instance.this.address}:5432/${aws_db_instance.this.db_name}?sslmode=require"
    DB_SECRET_ARN = local.db_secret_arn
  }

  # Both processes run the migrations before they listen, and may wait up to
  # two minutes for another one that holds the lock.
  startup_seconds = 150
}

module "api" {
  source = "./modules/service"

  name               = "${var.name}-api"
  region             = var.region
  cluster_arn        = aws_ecs_cluster.this.arn
  image              = var.image
  ecr_repository_arn = var.ecr_repository_arn
  entry_point        = ["/usr/local/bin/api"]
  subnet_ids         = var.private_subnet_ids
  security_group_id  = aws_security_group.api.id

  environment      = local.database_environment
  task_secret_arns = [local.db_secret_arn]

  container_port   = 8080
  target_group_arn = aws_lb_target_group.api.arn

  desired_count = var.api_count
  # The API shuts down within 20s.
  stop_timeout_seconds = var.stop_timeout_seconds
  # Never fewer healthy tasks than desired during a deploy.
  minimum_healthy_percent           = 100
  maximum_percent                   = 200
  health_check_grace_period_seconds = local.startup_seconds

  depends_on = [aws_lb_listener.https]
}

module "worker" {
  source = "./modules/service"

  name               = "${var.name}-worker"
  region             = var.region
  cluster_arn        = aws_ecs_cluster.this.arn
  image              = var.image
  ecr_repository_arn = var.ecr_repository_arn
  entry_point        = ["/usr/local/bin/worker"]
  subnet_ids         = var.private_subnet_ids
  security_group_id  = aws_security_group.worker.id

  environment = merge(local.database_environment, {
    DRAIN_GRACE  = "${var.drain_grace_seconds}s"
    STOP_TIMEOUT = "${var.stop_timeout_seconds}s"
    # Not read by the worker. ECS resolves a parameter only when a task starts:
    # this turns a new address into a new revision, and so into a deployment.
    ERP_BASE_URL_VERSION = tostring(aws_ssm_parameter.erp_base_url.version)
  })
  injected_parameters = { ERP_BASE_URL = aws_ssm_parameter.erp_base_url.arn }
  task_secret_arns    = [local.db_secret_arn]

  health_check_command      = ["CMD", "/usr/local/bin/worker", "-healthcheck"]
  health_check_start_period = local.startup_seconds

  desired_count        = var.worker_count
  stop_timeout_seconds = var.stop_timeout_seconds
  # A worker may go away before its replacement is up: the queue waits, and a
  # draining worker finishes or releases its jobs.
  minimum_healthy_percent = 50
  maximum_percent         = 200
}

# The operator's tool. Nothing runs until someone starts it:
#   aws ecs run-task --task-definition <name>-ops --overrides '{"containerOverrides":
#     [{"name": "<name>-ops", "command": ["inspect", "ord_123"]}]}' ...
# It needs a definition of its own, because run-task cannot change an entry point.
module "ops" {
  source         = "./modules/service"
  run_as_service = false

  name                 = "${var.name}-ops"
  region               = var.region
  cluster_arn          = aws_ecs_cluster.this.arn
  image                = var.image
  ecr_repository_arn   = var.ecr_repository_arn
  entry_point          = ["/usr/local/bin/opsctl"]
  stop_timeout_seconds = var.stop_timeout_seconds

  environment      = local.database_environment
  task_secret_arns = [local.db_secret_arn]
}
