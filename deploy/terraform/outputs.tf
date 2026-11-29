output "region" {
  value = var.region
}

output "vpc_id" {
  value = aws_vpc.main.id
}

output "ecr_repository_urls" {
  description = "Where scripts push the images."
  value       = { for k, r in aws_ecr_repository.app : k => r.repository_url }
}

output "alb_url" {
  description = "Send traffic here: TARGET=<this> for the experiment scripts."
  value       = "http://${aws_lb.main.dns_name}"
}

output "cluster_name" {
  value = aws_ecs_cluster.main.name
}

output "service_names" {
  value = concat([aws_ecs_service.gateway.name, aws_ecs_service.mockllm.name], aws_ecs_service.redis[*].name)
}

output "redis_addr" {
  description = "What the gateways use as REDIS_ADDR (reachable only from inside the VPC)."
  value       = local.redis_addr
}
