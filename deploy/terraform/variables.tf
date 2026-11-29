variable "region" {
  description = "AWS region. Learner Lab normally only allows us-east-1."
  type        = string
  default     = "us-east-1"
}

variable "project" {
  description = "Name prefix for every resource."
  type        = string
  default     = "llm-gateway"
}

variable "vpc_cidr" {
  type    = string
  default = "10.0.0.0/16"
}

variable "alb_allowed_cidrs" {
  description = "Who can reach the load balancer on port 80."
  type        = list(string)
  default     = ["0.0.0.0/0"]
}

variable "metrics_allowed_cidrs" {
  description = "Extra CIDRs (e.g. your laptop's IP/32) allowed to reach each gateway task's port 8080 directly, to scrape per-node /metrics. Empty = only the ALB can reach the gateways."
  type        = list(string)
  default     = []
}

variable "gateway_desired_count" {
  type    = number
  default = 2
}
