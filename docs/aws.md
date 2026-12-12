# Running on AWS (Learner Lab)

Owner: Kanad · Issues #21, #22 · Terraform in [`deploy/terraform`](../deploy/terraform)

```
internet ──► ALB :80 ──► gateway tasks :8080 (1–8, Fargate) ──► internal NLB ──► mock LLM :9000 (exactly 1 task)
              /healthz                                                  └──────► Redis :6379    (1 task, or ElastiCache)
                                         all container logs ──► CloudWatch /ecs/llm-gateway/<service>
```

- **No NAT gateway.** Tasks run in public subnets with public IPs (to pull images and send logs); security groups allow only ALB → gateway → NLB → mock/Redis.
- **Exactly one mock task.** Its provider rate limit is per process; two mocks would double the "provider limit".
- **Internal NLB instead of service discovery.** Learner Lab blocks Cloud Map, so the gateway reaches the mock and Redis through a private load balancer whose DNS name never changes.
- **IAM:** Learner Lab cannot create roles; every task uses the existing `LabRole`.

## Cost

| What is running | Per hour | Per day if forgotten |
|---|---|---|
| Default (2 gateways, mock, Redis, 2 load balancers, public IPs) | ~$0.12 | ~$3 |
| Experiment 7 at its largest (8 gateways, bigger mock and Redis) | ~$0.35 | ~$8.50 |
| After `terraform destroy` | $0 | $0 |

The lab session ending does **not** stop ECS or the load balancers. Always run `terraform destroy`,
and check "Used $X" on the Learner Lab page at the start and end of a session (there is no billing alarm in Learner Lab).

## One-time setup

Tools: Docker (running), Terraform ≥ 1.6, AWS CLI v2.

```bash
cp deploy/terraform/terraform.tfvars.example deploy/terraform/terraform.tfvars
```

`terraform.tfvars` is git-ignored. To read each gateway's `/metrics` from your laptop (Experiment 1),
put your IP in it: `metrics_allowed_cidrs = ["<output of curl -s https://checkip.amazonaws.com>/32"]`.

## Deploy (~10 minutes)

1. **Credentials** (every session, they expire after ~4 h): Learner Lab → Start Lab → AWS Details → AWS CLI → Show.
   Paste the block into `~/.aws/credentials` (never into the repo), then check: `aws sts get-caller-identity`.
2. **Create the image repositories, push the images, create the rest:**
   ```bash
   cd deploy/terraform && terraform init
   terraform apply -target=aws_ecr_repository.app -target=aws_ecr_lifecycle_policy.app
   cd ../.. && deploy/push-images.sh
   cd deploy/terraform && terraform apply
   ```
   The push script builds `linux/amd64` images (also on Apple Silicon) and tags them `:latest` and `:<git sha>`.
3. **Wait until healthy, then ~2 more minutes.** The internal NLB drops some new connections for its first minute,
   so the first requests can take 3–9 s.
   ```bash
   aws ecs wait services-stable --cluster llm-gateway --services gateway mockllm redis
   ```
4. **Smoke test** (first `MISS`, then `HIT`):
   ```bash
   ALB=$(terraform -chdir=deploy/terraform output -raw alb_url)
   curl -s -i $ALB/v1/chat/completions -H 'Authorization: Bearer test-key' \
     -H 'Content-Type: application/json' -d '{"messages":[{"role":"user","content":"hello"}]}' | grep -i '^x-'
   ```

## Running an experiment

```bash
export TARGET=$(terraform -chdir=deploy/terraform output -raw alb_url)
```

Then run the experiment's `run.sh` with `TARGET` set (see each `experiments/0N-*/run.sh`).

| To change | How |
|---|---|
| Gateway settings (any env var in [api.md](api.md)) | `gateway_env = { CACHE_COALESCE = "redis" }` in `terraform.tfvars`, then `terraform apply` (rolling restart, ~2 min) |
| Mock settings | `mock_env = { LATENCY_MS_MEAN = "50", RATE_LIMIT_RPS = "0" }`, then `terraform apply` |
| Number of gateway nodes | `gateway_desired_count = 4`, then `terraform apply` |
| Autoscaling | `enable_autoscaling = true` (min/max/metric/cooldowns in `terraform.tfvars.example`) |
| Start from empty Redis and zeroed counters | `deploy/aws.sh reset` (restarts Redis, then the gateways) |
| Every gateway's `/metrics` (for `METRICS_URLS`) | `export METRICS_URLS=$(deploy/aws.sh metrics-urls)` |
| Task counts | `deploy/aws.sh status` |
| New code | `REDEPLOY=1 deploy/push-images.sh` |
| Logs | `aws logs tail /ecs/llm-gateway/gateway --since 10m` (or CloudWatch → Log groups) |

Autoscaling is off by default because Experiments 1–6 need a fixed number of nodes. It tracks ALB requests
per gateway task (default 3,000/min = 50 rps), since the gateway mostly waits on the provider and its CPU stays low;
`scaling_metric = "cpu"` is the alternative.

What Experiment 7 measured ([RESULTS](../experiments/07-scaling/RESULTS.md)), and what it means for settings:
- **Scale-out takes about 6 minutes** after a load step (5.6 min to decide, ~30 s for a task to start and pass
  the ALB health check); **scale-in starts about 18 minutes** after the load drops and removes one task at a time.
- **Keep headroom for surges.** In those 6 minutes an overloaded task served a third of its normal throughput
  and 78% of requests failed. Set `autoscaling_min` above 1 and `requests_per_target` well below one task's
  capacity (one 0.25 vCPU gateway handles about 529 rps with the mock at 50 ms).
- **The request-count metric only sees requests that reach the ALB.** If clients time out before that, it
  undercounts demand and may not scale at all (Experiment 7, first attempt). Keep the target low, or use `cpu`.

**Monitoring on AWS:** we do not run Prometheus/Grafana in ECS (another service to deploy, secure and pay for).
On AWS we use CloudWatch (ALB request count, latency and 5xx; ECS CPU and task counts; container logs) plus the
load generator's own per-request output; Grafana stays the tool for local runs.

## Tear down (every session)

```bash
terraform -chdir=deploy/terraform destroy
```

This removes everything, including the image repositories (push again next time). Then check "Used $X" in Learner Lab.
