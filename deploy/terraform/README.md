# Terraform (owner: Kanad)

The whole AWS stack. How to deploy, run experiments and tear down: [docs/aws.md](../../docs/aws.md).

| File              | Resources                                                                 |
|-------------------|---------------------------------------------------------------------------|
| `main.tf`         | provider, common tags, availability zones                                 |
| `variables.tf`    | every setting; copy `terraform.tfvars.example` to `terraform.tfvars`      |
| `network.tf`      | VPC, 2 public subnets, internet gateway, security groups (no NAT)         |
| `ecr.tf`          | ECR repos for `gateway` and `mockllm`                                     |
| `ecs.tf`          | ECS cluster, gateway and mock LLM services (tasks use the existing `LabRole`) |
| `redis.tf`        | Redis as one Fargate task (default) or ElastiCache (`redis_mode`)         |
| `alb.tf`          | public ALB → gateway (`/healthz` check); internal NLB → mock and Redis    |
| `autoscaling.tf`  | target tracking on the gateway service (off by default)                   |
| `monitoring.tf`   | CloudWatch log groups                                                     |
| `outputs.tf`      | ALB URL, cluster and service names, ECR URLs                              |

No SQS: the overflow queue uses Redis Streams. No billing alarm: Learner Lab has
no billing access, so check "Used $X" on the Learner Lab page instead.

Cost rules: smallest task sizes, **`terraform destroy` after every session**.
