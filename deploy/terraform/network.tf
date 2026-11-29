# VPC with two public subnets in two AZs. No NAT gateway (saves ~$1/day):
# Fargate tasks get a public IP and reach ECR and CloudWatch through the
# internet gateway. Security groups, not private subnets, keep them closed.

resource "aws_vpc" "main" {
  cidr_block           = var.vpc_cidr
  enable_dns_support   = true
  enable_dns_hostnames = true # needed for private DNS names (service discovery)
  tags                 = { Name = local.name }
}

resource "aws_internet_gateway" "main" {
  vpc_id = aws_vpc.main.id
  tags   = { Name = local.name }
}

resource "aws_subnet" "public" {
  count             = length(local.azs)
  vpc_id            = aws_vpc.main.id
  availability_zone = local.azs[count.index]
  cidr_block        = cidrsubnet(var.vpc_cidr, 8, count.index) # 10.0.0.0/24, 10.0.1.0/24
  tags              = { Name = "${local.name}-public-${local.azs[count.index]}" }
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.main.id
  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.main.id
  }
  tags = { Name = "${local.name}-public" }
}

resource "aws_route_table_association" "public" {
  count          = length(aws_subnet.public)
  subnet_id      = aws_subnet.public[count.index].id
  route_table_id = aws_route_table.public.id
}

# --- Security groups ----------------------------------------------------------
# internet -> ALB :80 -> gateway :8080 -> internal NLB -> mock :9000 and Redis :6379.
# (With ElastiCache, the gateway reaches Redis directly.)
# Every group allows all outbound traffic (image pulls, logs, calls between services).

resource "aws_security_group" "nlb" {
  name        = "${local.name}-nlb"
  description = "Internal NLB: mock and Redis ports, only from gateway tasks"
  vpc_id      = aws_vpc.main.id
}

resource "aws_security_group" "alb" {
  name        = "${local.name}-alb"
  description = "Load balancer: HTTP from allowed CIDRs"
  vpc_id      = aws_vpc.main.id
}

resource "aws_security_group" "gateway" {
  name        = "${local.name}-gateway"
  description = "Gateway tasks: only from the ALB (plus optional metrics CIDRs)"
  vpc_id      = aws_vpc.main.id
}

resource "aws_security_group" "mock" {
  name        = "${local.name}-mockllm"
  description = "Mock LLM: only from gateway tasks"
  vpc_id      = aws_vpc.main.id
}

resource "aws_security_group" "redis" {
  name        = "${local.name}-redis"
  description = "Redis: only from gateway tasks"
  vpc_id      = aws_vpc.main.id
}

resource "aws_vpc_security_group_ingress_rule" "alb_http" {
  for_each          = toset(var.alb_allowed_cidrs)
  security_group_id = aws_security_group.alb.id
  cidr_ipv4         = each.value
  ip_protocol       = "tcp"
  from_port         = 80
  to_port           = 80
}

resource "aws_vpc_security_group_ingress_rule" "gateway_from_alb" {
  security_group_id            = aws_security_group.gateway.id
  referenced_security_group_id = aws_security_group.alb.id
  ip_protocol                  = "tcp"
  from_port                    = 8080
  to_port                      = 8080
}

resource "aws_vpc_security_group_ingress_rule" "gateway_metrics" {
  for_each          = toset(var.metrics_allowed_cidrs)
  security_group_id = aws_security_group.gateway.id
  cidr_ipv4         = each.value
  ip_protocol       = "tcp"
  from_port         = 8080
  to_port           = 8080
}

resource "aws_vpc_security_group_ingress_rule" "nlb_from_gateway" {
  for_each                     = toset(["9000", "6379"])
  security_group_id            = aws_security_group.nlb.id
  referenced_security_group_id = aws_security_group.gateway.id
  ip_protocol                  = "tcp"
  from_port                    = tonumber(each.value)
  to_port                      = tonumber(each.value)
}

# The NLB forwards traffic (and sends health checks) from its own IPs, so the
# mock and Redis accept the NLB's security group rather than the gateway's.
resource "aws_vpc_security_group_ingress_rule" "mock_from_nlb" {
  security_group_id            = aws_security_group.mock.id
  referenced_security_group_id = aws_security_group.nlb.id
  ip_protocol                  = "tcp"
  from_port                    = 9000
  to_port                      = 9000
}

resource "aws_vpc_security_group_ingress_rule" "redis_from_nlb" {
  security_group_id            = aws_security_group.redis.id
  referenced_security_group_id = aws_security_group.nlb.id
  ip_protocol                  = "tcp"
  from_port                    = 6379
  to_port                      = 6379
}

# Used by the ElastiCache option, where there is no NLB in between.
resource "aws_vpc_security_group_ingress_rule" "redis_from_gateway" {
  security_group_id            = aws_security_group.redis.id
  referenced_security_group_id = aws_security_group.gateway.id
  ip_protocol                  = "tcp"
  from_port                    = 6379
  to_port                      = 6379
}

resource "aws_vpc_security_group_egress_rule" "all" {
  for_each = {
    alb     = aws_security_group.alb.id
    nlb     = aws_security_group.nlb.id
    gateway = aws_security_group.gateway.id
    mock    = aws_security_group.mock.id
    redis   = aws_security_group.redis.id
  }
  security_group_id = each.value
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "-1"
}
