# One CloudWatch log group per service. Every container writes JSON lines to
# stdout; the awslogs driver ships them here. Short retention keeps cost ~0.

resource "aws_cloudwatch_log_group" "app" {
  for_each          = toset(["gateway", "mockllm", "redis"])
  name              = "/ecs/${local.name}/${each.key}"
  retention_in_days = var.log_retention_days
}
