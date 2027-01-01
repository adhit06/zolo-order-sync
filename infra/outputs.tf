output "api_dns_name" {
  value = aws_lb.api.dns_name
}

output "database_secret_arn" {
  value = local.db_secret_arn
}

# For aws ecs run-task.
output "ops_task" {
  value = {
    family         = module.ops.task_family
    cluster        = aws_ecs_cluster.this.name
    security_group = aws_security_group.ops.id
    subnets        = var.private_subnet_ids
  }
}
