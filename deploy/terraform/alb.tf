# Two load balancers:
#   public ALB    internet -> gateway tasks (HTTP :80)
#   internal NLB  gateway tasks -> mock LLM (:9000) and Redis (:6379)

# Public Application Load Balancer in front of the gateway tasks.
# It sends each request to a healthy task; tasks join and leave the target
# group automatically as ECS starts and stops them.

resource "aws_lb" "main" {
  name               = local.name
  load_balancer_type = "application"
  internal           = false
  subnets            = aws_subnet.public[*].id
  security_groups    = [aws_security_group.alb.id]
}

resource "aws_lb_target_group" "gateway" {
  name        = "${local.name}-gw"
  port        = 8080
  protocol    = "HTTP"
  target_type = "ip" # Fargate tasks register by IP
  vpc_id      = aws_vpc.main.id
  # When a task is stopped, keep it out of rotation but give in-flight
  # requests time to finish (the gateway drains for up to 20 s).
  deregistration_delay = 30
  health_check {
    path                = "/healthz"
    matcher             = "200"
    interval            = 10
    timeout             = 5
    healthy_threshold   = 2
    unhealthy_threshold = 3
  }
}

resource "aws_lb_listener" "http" {
  load_balancer_arn = aws_lb.main.arn
  port              = 80
  protocol          = "HTTP"
  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.gateway.arn
  }
}

# --- Internal NLB: a fixed address for the mock (:9000) and Redis (:6379) ----
# Private only (no public IP), reachable only from gateway tasks. Learner Lab
# blocks Cloud Map, so this is how the gateway finds tasks whose IPs change on
# every restart. Adds well under 1 ms per call.

locals {
  internal_ports = merge(
    { mockllm = 9000 },
    var.redis_mode == "ecs" ? { redis = 6379 } : {},
  )
}

resource "aws_lb" "internal" {
  name                             = "${local.name}-int"
  load_balancer_type               = "network"
  internal                         = true
  subnets                          = aws_subnet.public[*].id
  security_groups                  = [aws_security_group.nlb.id]
  enable_cross_zone_load_balancing = true # the single mock/Redis task lives in one AZ; both NLB nodes must reach it
}

resource "aws_lb_target_group" "internal" {
  for_each             = local.internal_ports
  name                 = "${local.name}-${each.key}"
  port                 = each.value
  protocol             = "TCP"
  target_type          = "ip"
  vpc_id               = aws_vpc.main.id
  preserve_client_ip   = "false"
  deregistration_delay = 10
  health_check {
    protocol            = each.key == "mockllm" ? "HTTP" : "TCP"
    path                = each.key == "mockllm" ? "/healthz" : null
    interval            = 10
    healthy_threshold   = 2
    unhealthy_threshold = 2
  }
}

resource "aws_lb_listener" "internal" {
  for_each          = local.internal_ports
  load_balancer_arn = aws_lb.internal.arn
  port              = each.value
  protocol          = "TCP"
  # The NLB drops connections idle longer than this (default 350 s). go-redis
  # keeps idle pool connections up to 30 min, so stay above that.
  tcp_idle_timeout_seconds = 3600
  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.internal[each.key].arn
  }
}
