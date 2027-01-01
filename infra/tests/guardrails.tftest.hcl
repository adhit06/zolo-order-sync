# Things that would be expensive to see regress. No AWS account needed: the
# provider is mocked, and "apply" only fills in the values it would return.

mock_provider "aws" {
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::123456789012:role/mock" }
  }
  mock_resource "aws_cloudwatch_log_group" {
    defaults = { arn = "arn:aws:logs:ap-southeast-1:123456789012:log-group:mock" }
  }
  mock_resource "aws_ecs_cluster" {
    defaults = { arn = "arn:aws:ecs:ap-southeast-1:123456789012:cluster/mock" }
  }
  mock_resource "aws_ecs_task_definition" {
    defaults = { arn = "arn:aws:ecs:ap-southeast-1:123456789012:task-definition/mock:1" }
  }
  mock_resource "aws_lb" {
    defaults = { arn = "arn:aws:elasticloadbalancing:ap-southeast-1:123456789012:loadbalancer/app/mock/1" }
  }
  mock_resource "aws_lb_listener" {
    defaults = { arn = "arn:aws:elasticloadbalancing:ap-southeast-1:123456789012:listener/app/mock/1/2" }
  }
  mock_resource "aws_lb_target_group" {
    defaults = { arn = "arn:aws:elasticloadbalancing:ap-southeast-1:123456789012:targetgroup/mock/1" }
  }
}

override_resource {
  target = aws_db_instance.this
  values = {
    address            = "db.internal"
    master_user_secret = [{ secret_arn = "arn:aws:secretsmanager:ap-southeast-1:123456789012:secret:db", kms_key_id = "k", secret_status = "active" }]
  }
}

override_resource {
  target = aws_ssm_parameter.erp_base_url
  values = { arn = "arn:aws:ssm:ap-southeast-1:123456789012:parameter/erp-base-url" }
}

variables {
  vpc_id             = "vpc-1"
  private_subnet_ids = ["subnet-a", "subnet-b"]
  image              = "123456789012.dkr.ecr.ap-southeast-1.amazonaws.com/order-sync@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  ecr_repository_arn = "arn:aws:ecr:ap-southeast-1:123456789012:repository/order-sync"
  certificate_arn    = "arn:aws:acm:ap-southeast-1:123456789012:certificate/1"
  alb_allowed_cidrs  = ["10.0.0.0/8"]
  erp_base_url       = "https://erp.example.com"
}

# The release starts the migration task before the rest is applied. This is that
# first, partial apply: what the task needs to pull its image and reach the
# database must be in it. The list is the one in ops-first.targets.
run "the_migration_task_has_its_network_first" {
  command = plan
  plan_options {
    target = [
      module.ops,
      aws_vpc_security_group_ingress_rule.this,
      aws_vpc_security_group_egress_rule.tasks_to_db,
      aws_vpc_security_group_egress_rule.tasks_https,
    ]
  }
  assert {
    condition     = aws_vpc_security_group_ingress_rule.this["db_from_ops"].from_port == 5432
    error_message = "the database must let the ops task in"
  }
  assert {
    condition     = aws_vpc_security_group_egress_rule.tasks_to_db["ops"].to_port == 5432 && aws_vpc_security_group_egress_rule.tasks_https["ops"].to_port == 443
    error_message = "the ops task must reach the database and the AWS APIs"
  }
}

run "worker_is_unreachable" {
  command = apply

  assert {
    condition     = length(aws_security_group.worker.ingress) == 0
    error_message = "the worker security group must have no ingress"
  }
  assert {
    condition     = alltrue([for rule in values(local.ingress_rules) : rule.to != "worker"])
    error_message = "no ingress rule may lead to the worker"
  }
  # The rules above are about this group, so the worker must really be in it.
  assert {
    condition     = module.worker.security_group_ids == toset([aws_security_group.worker.id]) && local.security_groups.worker == aws_security_group.worker.id
    error_message = "the worker must use its own security group"
  }
  assert {
    condition     = length(module.worker.load_balancers) == 0
    error_message = "the worker must not sit behind a load balancer"
  }
}

run "drain_fits_inside_stop_timeout" {
  command = apply

  # 5s to record results and 3s to flush traces, as the worker itself requires.
  assert {
    condition = module.worker.container.stopTimeout > 8 + tonumber(trimsuffix(
    one([for e in module.worker.container.environment : e.value if e.name == "DRAIN_GRACE"]), "s"))
    error_message = "ECS would kill the worker before it has drained"
  }
  assert {
    condition     = one([for e in module.worker.container.environment : e.value if e.name == "STOP_TIMEOUT"]) == "${module.worker.container.stopTimeout}s"
    error_message = "the worker must be told the stop timeout ECS really uses"
  }
}

run "a_drain_longer_than_the_stop_timeout_is_refused" {
  command = plan

  variables {
    drain_grace_seconds  = 22
    stop_timeout_seconds = 30
  }

  expect_failures = [aws_ecs_cluster.this]
}

run "secrets_are_not_shared" {
  command = apply

  # The worker reads exactly one parameter, and the API none.
  assert {
    condition     = [for s in jsondecode(module.worker.execution_policy).Statement : s.Resource if contains(s.Action, "ssm:GetParameters")] == [[aws_ssm_parameter.erp_base_url.arn]]
    error_message = "the worker needs exactly the ERP address"
  }
  assert {
    condition = !anytrue([for a in flatten([for p in [module.api.execution_policy, module.ops.execution_policy] : [for s in jsondecode(p).Statement : s.Action]]) :
    startswith(a, "ssm:") || startswith(a, "secretsmanager:") || startswith(a, "kms:")])
    error_message = "ECS must fetch no secret for the API or the operator"
  }

  # While running, each reads the database secret and nothing else.
  assert {
    condition = alltrue([for policy in [module.api.task_policy, module.worker.task_policy, module.ops.task_policy] :
      length(jsondecode(policy).Statement) == 1
      && jsondecode(policy).Statement[0].Action == ["secretsmanager:GetSecretValue"]
    && jsondecode(policy).Statement[0].Resource == [local.db_secret_arn]])
    error_message = "a task role may only read the database secret"
  }

  # ECR only offers the login token on "*".
  assert {
    condition = alltrue([for s in concat(
      jsondecode(module.api.execution_policy).Statement, jsondecode(module.worker.execution_policy).Statement,
      jsondecode(module.ops.execution_policy).Statement
    ) : !contains(s.Resource, "*") || s.Action == ["ecr:GetAuthorizationToken"]])
    error_message = "access must be granted by ARN"
  }

  assert {
    condition = alltrue([for c in [module.api.container, module.worker.container, module.ops.container] :
    one([for e in c.environment : e.value if e.name == "DB_SECRET_ARN"]) == local.db_secret_arn])
    error_message = "without DB_SECRET_ARN a rotated password needs a redeploy"
  }
}

# The worker's only way out to the ERP must be the port it will really dial.
run "erp_port_from_an_explicit_port" {
  command = plan
  variables { erp_base_url = "https://erp.example.com:8443/api" }
  assert {
    condition     = local.erp_port == 8443
    error_message = "explicit port ignored"
  }
}

run "erp_port_ignores_a_numeric_password" {
  command = plan
  variables { erp_base_url = "https://user:1234@erp.example.com/api" }
  assert {
    condition     = local.erp_port == 443
    error_message = "the password was taken for the port"
  }
}

run "erp_port_ignores_colons_in_ipv6" {
  command = plan
  variables { erp_base_url = "http://[fd00::10]/api" }
  assert {
    condition     = local.erp_port == 80
    error_message = "part of the address was taken for the port"
  }
}

run "an_image_the_tasks_cannot_pull_is_refused" {
  command = plan
  variables { image = "ghcr.io/someone/order-sync@sha256:0000000000000000000000000000000000000000000000000000000000000000" }
  expect_failures = [var.image]
}

run "a_name_rds_refuses_is_refused" {
  command = plan
  variables { name = "order--sync" }
  expect_failures = [var.name]
}

run "a_new_erp_address_restarts_the_worker" {
  command = apply
  assert {
    condition = one([for e in module.worker.container.environment : e.value if e.name == "ERP_BASE_URL_VERSION"]
    ) == tostring(aws_ssm_parameter.erp_base_url.version)
    error_message = "running tasks would keep the old address"
  }
}

run "the_operator_task_only_runs_by_hand" {
  command = apply
  assert {
    condition     = module.ops.services == 0 && module.worker.services == 1 && module.api.services == 1
    error_message = "only the API and the worker are services"
  }
  assert {
    condition     = alltrue([for rule in values(local.ingress_rules) : rule.to != "ops"])
    error_message = "no ingress rule may lead to an operator task"
  }
}
