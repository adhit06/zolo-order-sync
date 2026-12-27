resource "aws_lb" "api" {
  name                       = var.name
  internal                   = var.alb_internal
  load_balancer_type         = "application"
  security_groups            = [aws_security_group.alb.id]
  subnets                    = var.alb_internal ? var.private_subnet_ids : var.public_subnet_ids
  drop_invalid_header_fields = true
  # The API keeps idle connections for longer than this (75s).
  idle_timeout = 60

  lifecycle {
    precondition {
      condition     = var.alb_internal || length(var.public_subnet_ids) >= 2
      error_message = "an internet facing load balancer needs two public subnets"
    }
  }
}

resource "aws_lb_target_group" "api" {
  name        = "${var.name}-api"
  port        = 8080
  protocol    = "HTTP"
  target_type = "ip"
  vpc_id      = var.vpc_id

  # Longer than any request (5s handler deadline).
  deregistration_delay = 20

  # Readiness, not liveness: a new task takes traffic, and counts towards the
  # deployment, only once it reaches the database. Several failures are needed,
  # so that a short database blip does not recycle every task.
  health_check {
    path                = "/readyz"
    matcher             = "200"
    interval            = 15
    timeout             = 5
    healthy_threshold   = 2
    unhealthy_threshold = 5
  }
}

resource "aws_lb_listener" "https" {
  load_balancer_arn = aws_lb.api.arn
  port              = 443
  protocol          = "HTTPS"
  ssl_policy        = "ELBSecurityPolicy-TLS13-1-2-2021-06"
  certificate_arn   = var.certificate_arn

  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.api.arn
  }
}

# Metrics are not for callers. Nothing scrapes them on AWS yet: see DECISIONS.md.
resource "aws_lb_listener_rule" "hide_metrics" {
  listener_arn = aws_lb_listener.https.arn
  priority     = 10

  condition {
    path_pattern {
      values = ["/metrics"]
    }
  }

  action {
    type = "fixed-response"
    fixed_response {
      content_type = "text/plain"
      status_code  = "404"
    }
  }
}
