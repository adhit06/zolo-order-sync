# Ingress is what matters here: the load balancer reaches the API, the API, the
# worker and operator tasks reach the database, and nothing reaches those two.

resource "aws_security_group" "alb" {
  name_prefix = "${var.name}-alb-"
  description = "Load balancer in front of the API"
  vpc_id      = var.vpc_id
}

resource "aws_security_group" "api" {
  name_prefix = "${var.name}-api-"
  description = "API tasks"
  vpc_id      = var.vpc_id
}

resource "aws_security_group" "worker" {
  name_prefix = "${var.name}-worker-"
  description = "Worker tasks: outbound only"
  vpc_id      = var.vpc_id
  ingress     = [] # stated, so that the test can hold us to it
}

resource "aws_security_group" "ops" {
  name_prefix = "${var.name}-ops-"
  description = "Operator tasks: outbound only"
  vpc_id      = var.vpc_id
}

resource "aws_security_group" "db" {
  name_prefix = "${var.name}-db-"
  description = "Postgres"
  vpc_id      = var.vpc_id
}

# Every way in, in one list: the tests read it, and check-guardrails.sh refuses a
# rule defined anywhere else.
locals {
  ingress_rules = merge(
    { for cidr in var.alb_allowed_cidrs : "alb_from_${cidr}" => { to = "alb", from = null, cidr = cidr, port = 443 } },
    {
      api_from_alb   = { to = "api", from = "alb", cidr = null, port = 8080 }
      db_from_api    = { to = "db", from = "api", cidr = null, port = 5432 }
      db_from_worker = { to = "db", from = "worker", cidr = null, port = 5432 }
      db_from_ops    = { to = "db", from = "ops", cidr = null, port = 5432 }
    },
  )

  security_groups = {
    alb    = aws_security_group.alb.id
    api    = aws_security_group.api.id
    worker = aws_security_group.worker.id
    ops    = aws_security_group.ops.id
    db     = aws_security_group.db.id
  }

  task_security_groups = {
    api    = aws_security_group.api.id
    worker = aws_security_group.worker.id
    ops    = aws_security_group.ops.id
  }

  # The worker's way out to the ERP follows the URL, so the two cannot disagree.
  erp_port = nonsensitive(try(
    # Skips user:password@ and [IPv6], whose colons are not the port's.
    tonumber(regex("^https?://(?:[^/@]*@)?(?:\\[[^\\]]*\\]|[^/:?#\\[]+):([0-9]+)(?:[/?#]|$)", var.erp_base_url)[0]),
    startswith(var.erp_base_url, "http://") ? 80 : 443,
  ))
}

resource "aws_vpc_security_group_ingress_rule" "this" {
  for_each                     = local.ingress_rules
  security_group_id            = local.security_groups[each.value.to]
  referenced_security_group_id = each.value.from == null ? null : local.security_groups[each.value.from]
  cidr_ipv4                    = each.value.cidr
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}

resource "aws_vpc_security_group_egress_rule" "alb_to_api" {
  security_group_id            = aws_security_group.alb.id
  referenced_security_group_id = aws_security_group.api.id
  ip_protocol                  = "tcp"
  from_port                    = 8080
  to_port                      = 8080
}

resource "aws_vpc_security_group_egress_rule" "tasks_to_db" {
  for_each                     = local.task_security_groups
  security_group_id            = each.value
  referenced_security_group_id = aws_security_group.db.id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}

# AWS APIs: image pull, logs, parameters and the database secret.
resource "aws_vpc_security_group_egress_rule" "tasks_https" {
  for_each          = local.task_security_groups
  security_group_id = each.value
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_vpc_security_group_egress_rule" "worker_to_erp" {
  count             = local.erp_port == 443 ? 0 : 1
  security_group_id = aws_security_group.worker.id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = local.erp_port
  to_port           = local.erp_port
}
