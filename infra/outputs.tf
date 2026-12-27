output "api_dns_name" {
  value = aws_lb.api.dns_name
}

output "database_secret_arn" {
  value = local.db_secret_arn
}
