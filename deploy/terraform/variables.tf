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
  description = "Number of gateway tasks."
  type        = number
  default     = 2
}

variable "image_tag" {
  description = "Tag of the gateway and mockllm images in ECR (pushed by the push script)."
  type        = string
  default     = "latest"
}

# --- Task sizes (Fargate: cpu 256 = 0.25 vCPU, memory in MiB) ---------------

variable "gateway_cpu" {
  type    = number
  default = 256
}

variable "gateway_memory" {
  type    = number
  default = 512
}

variable "mock_cpu" {
  description = "Enough for Experiments 1-6 (<= ~150 rps). Raise to 1024 for Experiment 7: there is only one mock task, and it must not become the bottleneck when many gateways call it."
  type        = number
  default     = 256
}

variable "mock_memory" {
  type    = number
  default = 512
}

variable "redis_cpu" {
  description = "Only used with redis_mode = \"ecs\". Redis is single-threaded; raise to 1024 for Experiment 7."
  type        = number
  default     = 256
}

variable "redis_memory" {
  type    = number
  default = 512
}

# --- Redis -------------------------------------------------------------------

variable "redis_mode" {
  description = "ecs = Redis as one Fargate task (default, always works in Learner Lab); elasticache = a managed ElastiCache node."
  type        = string
  default     = "ecs"
  validation {
    condition     = contains(["ecs", "elasticache"], var.redis_mode)
    error_message = "redis_mode must be \"ecs\" or \"elasticache\"."
  }
}

variable "elasticache_node_type" {
  type    = string
  default = "cache.t3.micro"
}

# --- App settings (same env var names the binaries already read) -----------

variable "gateway_env" {
  description = "Extra or overriding gateway env vars, e.g. { CACHE_COALESCE = \"redis\", QUEUE_ENABLED = \"false\" }. Merged over the defaults in ecs.tf. See docs/api.md for every variable."
  type        = map(string)
  default     = {}
}

variable "mock_env" {
  description = "Extra or overriding mock LLM env vars, e.g. { LATENCY_MS_MEAN = \"50\", RATE_LIMIT_RPS = \"0\" }."
  type        = map(string)
  default     = {}
}

variable "log_retention_days" {
  description = "How long CloudWatch keeps container logs."
  type        = number
  default     = 3
}

# --- Gateway autoscaling -------------------------------------------------------
# Off by default: Experiments 1-6 need a fixed number of gateway nodes
# (gateway_desired_count). Turn it on for Experiment 7 and the demo.

variable "enable_autoscaling" {
  type    = bool
  default = false
}

variable "autoscaling_min" {
  type    = number
  default = 1
}

variable "autoscaling_max" {
  type    = number
  default = 8
}

variable "scaling_metric" {
  description = "requests = ALB requests per gateway task (default), cpu = average CPU of the gateway service."
  type        = string
  default     = "requests"
  validation {
    condition     = contains(["requests", "cpu"], var.scaling_metric)
    error_message = "scaling_metric must be \"requests\" or \"cpu\"."
  }
}

variable "requests_per_target" {
  description = "Target for scaling_metric = requests: ALB requests per gateway task per MINUTE (3000 = 50 rps per task)."
  type        = number
  default     = 3000
}

variable "cpu_target" {
  description = "Target average CPU % for scaling_metric = cpu."
  type        = number
  default     = 60
}

variable "scale_out_cooldown" {
  description = "Seconds after a scale-out before another scale-out."
  type        = number
  default     = 60
}

variable "scale_in_cooldown" {
  description = "Seconds after a scale-in before another scale-in."
  type        = number
  default     = 120
}
