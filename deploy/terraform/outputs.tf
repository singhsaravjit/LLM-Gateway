output "vpc_id" {
  value = aws_vpc.main.id
}

output "ecr_repository_urls" {
  description = "Where scripts push the images."
  value       = { for k, r in aws_ecr_repository.app : k => r.repository_url }
}
