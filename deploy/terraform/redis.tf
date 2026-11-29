# Redis holds all shared state (cache, rate-limit buckets, budgets, queue).
# Two options, picked with var.redis_mode:
#   ecs          one Fargate task running redis:7 behind the internal NLB (default)
#   elasticache  one managed ElastiCache node with its own endpoint (if Learner Lab allows it)
# Either way only gateway tasks (directly or through the NLB) can reach port 6379.

# --- Option 1: Redis on ECS ------------------------------------------------------

resource "aws_ecs_task_definition" "redis" {
  count                    = var.redis_mode == "ecs" ? 1 : 0
  family                   = "${local.name}-redis"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = var.redis_cpu
  memory                   = var.redis_memory
  execution_role_arn       = data.aws_iam_role.lab.arn
  task_role_arn            = data.aws_iam_role.lab.arn
  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = "X86_64"
  }
  container_definitions = jsonencode([{
    name      = "redis"
    image     = "public.ecr.aws/docker/library/redis:7-alpine" # AWS mirror: no Docker Hub pull limits
    essential = true
    # In-memory only: no snapshots or append-only file. A restart starts empty,
    # which is fine for experiments.
    command          = ["redis-server", "--save", "", "--appendonly", "no"]
    portMappings     = [{ containerPort = 6379, protocol = "tcp" }]
    logConfiguration = local.log_config["redis"]
  }])
}

resource "aws_ecs_service" "redis" {
  count                              = var.redis_mode == "ecs" ? 1 : 0
  name                               = "redis"
  cluster                            = aws_ecs_cluster.main.id
  task_definition                    = aws_ecs_task_definition.redis[0].arn
  launch_type                        = "FARGATE"
  desired_count                      = 1
  deployment_minimum_healthy_percent = 0
  deployment_maximum_percent         = 100
  network_configuration {
    subnets          = aws_subnet.public[*].id
    security_groups  = [aws_security_group.redis.id]
    assign_public_ip = true # to pull the image
  }
  load_balancer {
    target_group_arn = aws_lb_target_group.internal["redis"].arn
    container_name   = "redis"
    container_port   = 6379
  }
  depends_on = [aws_lb_listener.internal]
}

# --- Option 2: ElastiCache ---------------------------------------------------------

resource "aws_elasticache_subnet_group" "redis" {
  count      = var.redis_mode == "elasticache" ? 1 : 0
  name       = "${local.name}-redis"
  subnet_ids = aws_subnet.public[*].id
}

resource "aws_elasticache_cluster" "redis" {
  count                = var.redis_mode == "elasticache" ? 1 : 0
  cluster_id           = "${local.name}-redis"
  engine               = "redis"
  engine_version       = "7.1"
  node_type            = var.elasticache_node_type
  num_cache_nodes      = 1
  port                 = 6379
  parameter_group_name = "default.redis7"
  subnet_group_name    = aws_elasticache_subnet_group.redis[0].name
  security_group_ids   = [aws_security_group.redis.id]
}
