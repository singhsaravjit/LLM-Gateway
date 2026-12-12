# Demo: the gateway on AWS, and adding a node

Owner: Kanad · Issue #24 · About **2 minutes** of the live demo, on a Mac, against the AWS stack.
Not rehearsed end to end yet: every command below is one we ran during Experiment 7, but not in this order.
Slides: [kanad-slides.md](kanad-slides.md) (AWS deployment, Exp 7 scaling, Exp 7 autoscaling).

Two segments, each with a result the audience can read:

| # | Shows | Time | Fallback if it misbehaves |
|---|---|---|---|
| A | The gateway running on ECS behind the ALB: a request through the internet, `X-Cache` MISS then HIT from different nodes, logs in CloudWatch | 50 s | Slide 1 |
| B | Adding a gateway node: from 2 to 3 tasks, the new one serving traffic in about 40 s | 70 s | Slide 3 (autoscaling timeline) |

Autoscaling itself takes about 6 minutes to react (Experiment 7), too long to show live, so Segment B adds a
node by hand to show how fast a task starts, and slide 3 shows how slow the automatic decision is.

## Before the demo (~15 minutes, then the stack runs for ~$0.12 per hour)

1. Learner Lab: **Start Lab**, then paste the "AWS CLI" block from **AWS Details** into `~/.aws/credentials`
   (never into the repo). Check: `aws sts get-caller-identity`. Make sure Docker is running.
2. Deploy with 2 gateways (the default), from the repo root:
   ```bash
   terraform -chdir=deploy/terraform init
   terraform -chdir=deploy/terraform apply -target=aws_ecr_repository.app -target=aws_ecr_lifecycle_policy.app
   deploy/push-images.sh
   terraform -chdir=deploy/terraform apply
   aws ecs wait services-stable --cluster llm-gateway --services gateway mockllm redis
   ```
3. Wait 2 more minutes (the internal NLB drops new connections at first), then define two helpers:
   ```bash
   export ALB=$(terraform -chdir=deploy/terraform output -raw alb_url)
   ask() { curl -s -o /dev/null -D - "$ALB/v1/chat/completions" -H 'Authorization: Bearer demo-key' \
     -H 'X-Team-ID: team-1' -H 'Content-Type: application/json' -d "{\"messages\":[{\"role\":\"user\",\"content\":\"$1\"}]}" |
     grep -i -E '^(HTTP|x-cache|x-model-used|x-request-id)'; }
   healthy() { aws elbv2 describe-target-health --target-group-arn "$(aws elbv2 describe-target-groups \
     --names llm-gateway-gw --query 'TargetGroups[0].TargetGroupArn' --output text)" \
     --query "length(TargetHealthDescriptions[?TargetHealth.State=='healthy'])" --output text; }
   ```
4. Dry check: `ask warmup` returns `HTTP/1.1 200`, and `deploy/aws.sh status` shows gateway `2 2`.

## A · The gateway on AWS (50 s)

```bash
deploy/aws.sh status                 # gateway 2 running, mockllm 1, redis 1
ask "What is a distributed system?"  # X-Cache: MISS, X-Model-Used: cheap
ask "What is a distributed system?"  # X-Cache: HIT, usually answered by the other gateway
aws logs tail /ecs/llm-gateway/gateway --since 1m | grep '"msg":"request"' | tail -2
```

**Say:** the request went over the internet to the ALB, to one of two gateways on Fargate, through the
internal NLB to the mock. The second, identical request was a cache hit even if the other gateway took it,
because the cache lives in the shared Redis. The two log lines (one per gateway) show `"cache":"MISS"` and
`"cache":"HIT"` with the same team and their latency.

## B · Adding a node (70 s)

```bash
aws ecs update-service --cluster llm-gateway --service gateway --desired-count 3 --query 'service.desiredCount'
for i in $(seq 1 8); do echo "$(date +%T)  healthy gateways: $(healthy)"; sleep 10; done
deploy/aws.sh status                 # gateway 3 running
```

**Expect:** healthy goes from 2 to 3 within about 40 s (Experiment 7: a task starts and passes the ALB health
check in about 30 s).

**Say:** a new node needs nothing but Redis's address: no data to copy, no warm-up, so it takes its share
of traffic as soon as it is healthy. That is why 2 nodes did exactly twice the work of 1 in Experiment 7.
What is slow is the *decision*: AWS's autoscaling took 5.6 minutes to ask for this node after a surge
(slide 3), while the node itself takes 30 seconds.

## If something goes wrong

| Problem | Do this |
|---|---|
| `ask` is slow (3–9 s) or returns nothing right after deploy | The internal NLB is still warming up: wait a minute and retry |
| `ExpiredToken` from any `aws` command | Credentials expire after ~4 h: paste fresh ones from Learner Lab |
| The new task does not get healthy in 80 s | Move on to slide 3 and check `deploy/aws.sh status` afterwards |
| No AWS at all | Present slides 1–3; the charts are the same runs |

## After the demo

```bash
terraform -chdir=deploy/terraform destroy
```

Then check "Used $X" in Learner Lab. The demo stack costs about $0.12 per hour while it runs.
