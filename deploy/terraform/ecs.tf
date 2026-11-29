# ECS cluster with three Fargate services: gateway (behind the ALB), mock LLM
# and Redis (redis.tf). Learner Lab cannot create IAM roles, so every task
# uses the existing LabRole.

data "aws_iam_role" "lab" {
  name = "LabRole"
}

resource "aws_ecs_cluster" "main" {
  name = local.name
}

# Private DNS inside the VPC so the gateway can find the mock and Redis by
# name (mockllm.llm-gateway.local, redis.llm-gateway.local). ECS keeps the
# records pointed at the current task's IP when a task is replaced.
resource "aws_service_discovery_private_dns_namespace" "main" {
  name = "${local.name}.local"
  vpc  = aws_vpc.main.id
}

resource "aws_service_discovery_service" "app" {
  for_each = toset(var.redis_mode == "ecs" ? ["mockllm", "redis"] : ["mockllm"])
  name     = each.key
  dns_config {
    namespace_id   = aws_service_discovery_private_dns_namespace.main.id
    routing_policy = "MULTIVALUE"
    dns_records {
      type = "A"
      ttl  = 10
    }
  }
}

locals {
  mock_host = "mockllm.${aws_service_discovery_private_dns_namespace.main.name}"
  redis_addr = (var.redis_mode == "ecs"
    ? "redis.${aws_service_discovery_private_dns_namespace.main.name}:6379"
  : "${aws_elasticache_cluster.redis[0].cache_nodes[0].address}:6379")

  # Same defaults as docker-compose.yml, so local and AWS runs are comparable.
  gateway_env = merge({
    PORT                = "8080"
    PROVIDER_URL        = "http://${local.mock_host}:9000"
    REDIS_ADDR          = local.redis_addr
    RATE_LIMIT_PER_MIN  = "100"
    RATELIMIT_FAIL_MODE = "open"
    QUEUE_ENABLED       = "true"
    PROVIDER_RPS        = "45"
    TEAM_BUDGETS        = "team-1=5,team-2=5,team-3=5"
    CACHE_TTL_SECONDS   = "300"
    CACHE_COALESCE      = "off"
  }, var.gateway_env)

  mock_env = merge({
    PORT              = "9000"
    LATENCY_MS_MEAN   = "800"
    LATENCY_MS_JITTER = "300"
    RATE_LIMIT_RPS    = "50"
    ERROR_RATE        = "0.0"
  }, var.mock_env)
}

# awslogs settings shared by every container: one log group per service.
locals {
  log_config = { for k, g in aws_cloudwatch_log_group.app : k => {
    logDriver = "awslogs"
    options = {
      awslogs-group         = g.name
      awslogs-region        = var.region
      awslogs-stream-prefix = k
    }
  } }
}

# --- Gateway -------------------------------------------------------------------

resource "aws_ecs_task_definition" "gateway" {
  family                   = "${local.name}-gateway"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = var.gateway_cpu
  memory                   = var.gateway_memory
  execution_role_arn       = data.aws_iam_role.lab.arn
  task_role_arn            = data.aws_iam_role.lab.arn
  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = "X86_64" # images are built with --platform linux/amd64
  }
  container_definitions = jsonencode([{
    name             = "gateway"
    image            = "${aws_ecr_repository.app["gateway"].repository_url}:${var.image_tag}"
    essential        = true
    portMappings     = [{ containerPort = 8080, protocol = "tcp" }]
    environment      = [for k, v in local.gateway_env : { name = k, value = v }]
    logConfiguration = local.log_config["gateway"]
    stopTimeout      = 30 # gateway drains in-flight requests for up to 20 s on SIGTERM
  }])
}

resource "aws_ecs_service" "gateway" {
  name                              = "gateway"
  cluster                           = aws_ecs_cluster.main.id
  task_definition                   = aws_ecs_task_definition.gateway.arn
  launch_type                       = "FARGATE"
  desired_count                     = var.gateway_desired_count
  health_check_grace_period_seconds = 30
  network_configuration {
    subnets          = aws_subnet.public[*].id
    security_groups  = [aws_security_group.gateway.id]
    assign_public_ip = true # no NAT gateway: needed to pull images and send logs
  }
  load_balancer {
    target_group_arn = aws_lb_target_group.gateway.arn
    container_name   = "gateway"
    container_port   = 8080
  }
  depends_on = [aws_lb_listener.http]
}

# --- Mock LLM: exactly ONE task -------------------------------------------------
# Its provider rate limit is enforced per process, so a second task would
# double the "provider limit" and break the queueing and scaling experiments.

resource "aws_ecs_task_definition" "mockllm" {
  family                   = "${local.name}-mockllm"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = var.mock_cpu
  memory                   = var.mock_memory
  execution_role_arn       = data.aws_iam_role.lab.arn
  task_role_arn            = data.aws_iam_role.lab.arn
  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = "X86_64"
  }
  container_definitions = jsonencode([{
    name             = "mockllm"
    image            = "${aws_ecr_repository.app["mockllm"].repository_url}:${var.image_tag}"
    essential        = true
    portMappings     = [{ containerPort = 9000, protocol = "tcp" }]
    environment      = [for k, v in local.mock_env : { name = k, value = v }]
    logConfiguration = local.log_config["mockllm"]
  }])
}

resource "aws_ecs_service" "mockllm" {
  name            = "mockllm"
  cluster         = aws_ecs_cluster.main.id
  task_definition = aws_ecs_task_definition.mockllm.arn
  launch_type     = "FARGATE"
  desired_count   = 1 # fixed on purpose, see above
  # During a redeploy, stop the old task before starting the new one, so two
  # mocks never run at the same time.
  deployment_minimum_healthy_percent = 0
  deployment_maximum_percent         = 100
  network_configuration {
    subnets          = aws_subnet.public[*].id
    security_groups  = [aws_security_group.mock.id]
    assign_public_ip = true
  }
  service_registries {
    registry_arn = aws_service_discovery_service.app["mockllm"].arn
  }
}
