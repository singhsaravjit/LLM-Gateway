# Slides: AWS deployment, horizontal scaling and autoscaling

Owner: Kanad · Issue #24 · 3 slides that go with the live demo in [kanad-demo.md](kanad-demo.md).
All numbers are from Experiment 7 on AWS (Part A Dec 5, Part B Dec 12); details in
`experiments/07-scaling/RESULTS.md` and sections 3.4 and 4 (Experiment 7) of `docs/report/REPORT.md`.

Image paths are relative to this file.

---

## Slide 1: The gateway on AWS

- **One `terraform apply`** builds the whole stack in Learner Lab in about 10 minutes; `terraform destroy` removes it (we destroyed after every session).
- **Public ALB → gateway tasks** on ECS Fargate (0.25 vCPU each), health check on `/healthz`, autoscaling on requests per task.
- **Internal NLB → one mock task and one Redis task.** Learner Lab blocks Cloud Map, so the NLB gives them a fixed address.
- **Locked down:** security groups allow only ALB → gateway → NLB → mock and Redis; no NAT gateway, so it runs for about **$0.12 per hour**.
- **Experiments change settings, not code:** every gateway env var is a Terraform variable, and `deploy/aws.sh` resets Redis between runs. All AWS experiment scripts (Exp. 1–5, 7) use it.

```
internet → ALB :80 → gateway tasks (1–8) → internal NLB → mock (1 task) · Redis (1 task)
                                  all logs → CloudWatch
```

Speaker notes:
- Point at the two load balancers: the public one spreads clients over gateways, the internal one is only there because Learner Lab has no service discovery.
- "Exactly one mock" matters: its rate limit is per process, so two mocks would double the "provider limit".
- Mention the one surprise: Go crashed when building Intel images on an Apple Silicon Mac, so the Dockerfile cross-compiles.

---

## Slide 2: Experiment 7a: throughput vs gateway nodes

- **1 → 2 nodes: 529 → 1,058 rps, exactly 2×.** Nothing a node knows locally matters, so a node adds its full capacity.
- **Shared state is not the limit:** every request makes 2 Redis round trips, yet at over 2,000 rps Redis used **at most 20% of one vCPU**, the mock 45%.
- **4 and 8 nodes: 75% and ≥ 50% of linear.** The busiest gateway was at 100% CPU while the average was 52–55%: uneven load, and the slowest node sets p99.
- Latency is flat (p50 ~85 ms) up to about 70% of a node's capacity, then climbs fast.

Chart: `../../experiments/07-scaling/results/aws/scaling.png`

![Throughput vs gateway nodes](../../experiments/07-scaling/results/aws/scaling.png)

Speaker notes:
- The dashed line is perfect scaling; the blue line sits on it up to 2 nodes, then bends.
- The bend is not Redis: Redis CPU stayed low. One hot gateway at 100% decides when the whole cluster fails its p99.
- Each node is 0.25 vCPU; bigger tasks and per-task request counts are what I would check next.

---

## Slide 3: Experiment 7b: autoscaling is too slow for a surge

- **Load step 106 → 794 rps on 1 node:** AWS decided to scale after **5.6 min**; new tasks were serving at **6.1 min**. A task starts in ~30 s; the rest is the alarm waiting for minute data.
- **Meanwhile the overloaded node served 172 rps, a third of its capacity,** and **78% of requests timed out.** Overload makes a node worse, not just full.
- **Request-count scaling can be blind:** in a first attempt with a bigger surge, requests timed out before reaching the ALB, the count stayed low and **nothing scaled for 10 minutes**.
- **It overshoots and holds on:** 8 tasks (6 needed), scale-in starting 17.7 min after the load dropped.
- **Takeaway:** keep headroom (a higher minimum, a lower target) and reject early (queue backpressure, Exp. 5); autoscaling handles slow growth, not spikes.

Chart: `../../experiments/07-scaling/results/aws/partB_timeline.png`

![Autoscaling timeline](../../experiments/07-scaling/results/aws/partB_timeline.png)

Speaker notes:
- Top panel: orange (errors) dominates for six minutes after "load up", then disappears the moment the new tasks turn healthy.
- Bottom panel: the dotted "desired" line steps 1 → 4 → 5 → 8; running and healthy follow within about 30 s.
- The 8 tasks stay long after the load is gone: AWS scales in slowly on purpose, but that is capacity paid for and not used.
