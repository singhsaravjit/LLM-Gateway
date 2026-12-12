# Experiment 7 — Horizontal scaling and autoscaling on ECS

Owner: Kanad · Issue #23 · Course concept: **horizontal scaling** (stateless nodes, shared state, elasticity)
Status: **AWS** (Part A Dec 5, Part B Dec 12). One run per load step.

## Question
- **Part A, fixed node counts:** how does throughput grow as gateway nodes are added (1, 2, 4, 8), and does
  shared state (Redis) or the single mock provider become the limit?
- **Part B, autoscaling:** when the load jumps, how long does ECS autoscaling take to add nodes and to remove
  them again, and what happens to requests in between?

## Setup (as run)
The point is to measure the **gateway itself**, not the provider, the cache or the limits.

| | |
|---|---|
| Stack | `deploy/terraform` on ECS Fargate, us-east-1 (Learner Lab): public ALB → gateway tasks; internal NLB → mock and Redis |
| Gateway | **0.25 vCPU / 512 MB per task** (the default size). Queue off (so no shared 45 rps pacer), cache off, per-key limit 60 M/min over 50 keys, no budget caps. Every request still makes 2 Redis round trips, as in production: the rate-limit script and recording the team's spend (with no cap, the budget *check* skips Redis) |
| Mock provider | one task, **1 vCPU**, no provider rate limit, latency **50 ± 10 ms** |
| Redis | one Fargate task, **1 vCPU**, in-memory only |
| Load | open loop (`experiments/tools/loadgen`) from one laptop in Boston to the ALB (~30 ms round trip), a unique prompt per request with `no_cache`, client timeout 10 s |
| Pass / fail per step | a 30 s load step passes if ≤ 1% of requests fail **and** p99 ≤ 1 s; the highest passing step is the **maximum sustainable throughput** |
| Part A ramp | 1 node: 50 rps, ×1.5 per step until a step fails, then 4 evenly spaced steps between the last pass and the first failure. N nodes: N × (1-node capacity) × 0.5, 0.75, 0.9, 1.0, 1.1, 1.25, 1.5, stopping at the first failure. Redis is emptied and the gateways restarted before each node count |
| CPU | CloudWatch `AWS/ECS CPUUtilization`, 1-minute points: the average over the service's tasks and the busiest single task |
| Code | Part A ran the gateway as of Dec 5 (image `4c16171`) |

Every setting is also in `results/aws/partA_config.txt`.

Reproduce: deploy (`docs/aws.md`), then `experiments/07-scaling/run.sh partA` (~45 min, ~1.3 M requests), then
`python3 experiments/07-scaling/analyze.py`. `DRY_RUN=1` runs the same script against local processes.
Per-request rows are in `results/aws/raw/` (gzipped CSV), every step in `results/aws/partA_steps.csv`.

## Results — Part A: fixed node counts

| Gateway nodes | Max sustainable | vs N × 1 node | p50 / p99 at that load | First failing step (its p99) | Gateway CPU: average / busiest task | Redis CPU | Mock CPU |
|---|---|---|---|---|---|---|---|
| 1 | **529 rps** | 100% | 312 / 586 ms | 567 rps (1.8 s) | 82% / 100% | 4% | 13% |
| 2 | **1,058 rps** | **100%** | 347 / 875 ms | 1,164 rps (4.0 s) | 75% / 100% | 7% | 24% |
| 4 | **1,587 rps** | 75% | 171 / 615 ms | 1,904 rps (1.6 s) | 52% / 100% | 6% | 35% |
| 8 | **≥ 2,116 rps** | ≥ 50% | 97 / 216 ms | 3,174 rps (5.7 s) | 55% / 99% | 20% | 45% |

Every request in every step succeeded (no errors, no timeouts): steps failed on p99 only.
With 8 nodes the steps were coarse (2,116 passed easily, 3,174 failed), so the true maximum is between them.

![Throughput vs gateway nodes](results/aws/scaling.png)
![p99 as load rises](results/aws/partA_p99.png)

## What Part A shows
1. **Two nodes do exactly twice the work of one.** 529 → 1,058 rps, 100% of linear. Nothing a node knows
   locally matters, so a second node simply adds its capacity: the stateless design works as intended.
2. **The shared parts are not the bottleneck.** Every request makes 2 Redis round trips (rate limit and
   spend), yet with 8 nodes serving over 2,000 rps Redis used at most 20% of one vCPU and
   the single mock 45%. The limit was always a gateway task: the busiest one was at 99–100% CPU in every run.
3. **Beyond 2 nodes it scales sub-linearly, because the load is uneven.** At 4 and 8 nodes the busiest task
   still hit 100% CPU while the average over all tasks was only 52–55%. p99 is set by the slowest node, so
   one hot task decides when the cluster "fails". We did not record per-task request counts, so the cause
   is not pinned down; likely candidates are uneven CPU on 0.25 vCPU Fargate tasks (Go sees the host's
   CPUs, not the 0.25 vCPU quota, and gets throttled in bursts) and the ALB not spreading requests evenly.
   More, larger tasks would show which.
4. **Latency stays flat until about 70% of capacity, then climbs fast.** One node: p50 82–86 ms from 50 to
   252 rps (50 ms mock + ~30 ms network), 145 ms at 378 rps, 630 ms at 567 rps. A node should run well
   below its maximum if tail latency matters.

## Caveats
- One run per step and 30 s steps, so there are no confidence intervals; small differences (a few %) between steps are not meaningful.
- Load came from one laptop over the internet. At up to ~2,100 rps with fast answers it kept up (the
  load generator always sent the full rate), but it could not drive the 8-node cluster much harder.
- CPU comes from 1-minute CloudWatch averages, so short peaks inside a minute are smoothed out.
