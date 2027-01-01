# For tests: what the service is allowed to do and how it is run.
output "execution_policy" {
  value = local.execution_policy
}

output "task_policy" {
  value = one(aws_iam_role_policy.task[*].policy)
}

output "container" {
  value = local.container
}

output "load_balancers" {
  value = aws_ecs_service.this.load_balancer
}

output "security_group_ids" {
  value = aws_ecs_service.this.network_configuration[0].security_groups
}
