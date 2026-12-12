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
| Part B load | 106 rps (0.2 × one node's capacity) for 3 min, then **794 rps (1.5×)** for 10 min, then 106 rps for 20 min; client timeout 5 s |
| Part B autoscaling | min 1, max 8 tasks, target tracking on **ALB requests per task: 7,935 per minute** (132 rps, 0.25 × one node's capacity), scale-out cooldown 60 s, scale-in cooldown 120 s. Desired, running and healthy task counts sampled every 10 s; AWS's own scaling log saved |
| Code | Part A ran the gateway as of Dec 5 (image `4c16171`); Part B the gateway after #58 (image `245b2a6`), which added request middleware but did not change the request path |

Every setting is also in `results/aws/partA_config.txt` and `results/aws/partB_config.txt`.

Reproduce: deploy (`docs/aws.md`), then `experiments/07-scaling/run.sh partA` (~45 min, ~1.3 M requests) and
`C1=529 experiments/07-scaling/run.sh partB` (~35 min, ~0.6 M requests), then `python3 experiments/07-scaling/analyze.py`. `DRY_RUN=1` runs the same script against local processes.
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

## Results — Part B: autoscaling after a load step

| Event | Time |
|---|---|
| Load steps up from 106 to 794 rps | t = 0 |
| AWS raises the desired count, 1 → 4 tasks | **+5.6 min** |
| First new task healthy in the ALB (serving traffic) | **+6.1 min** |
| Errors back under 1% | +6.2 min |
| Second step, 4 → 5 tasks | +6.6 min |
| Third step, 5 → **8 tasks (the maximum)** | +9.6 min, just before the load drops |
| Load drops back to 106 rps | +10 min |
| AWS lowers the desired count, 8 → 7 | **+17.7 min after the drop** |
| First task stopped | +17.9 min after the drop |
| Back to 1 task | not within the 20 min measured after the drop |

| | Before new tasks served (~6 min) | Once scaled out |
|---|---|---|
| Requests that failed | **229,924 of 293,773 (78%)**, all client timeouts (5 s) | 0 |
| Requests served per second | **172 on average**, a third of one node's 529 rps capacity | 794 (all of them) |
| p99 (worst / median 10 s window) | 5.0 s | 131 ms |

![Autoscaling timeline](results/aws/partB_timeline.png)

AWS's scaling log (`results/aws/partB_activities.json`) has the same decision times as the task counts we sampled.

**First attempt (kept in `results/aws/partB_attempt1/`).** With a bigger step (3× one node's capacity,
1,587 rps) and a higher target (264 rps per task), **nothing scaled in 10 minutes.** The one overloaded node
slowed down, the load generator's connections piled up, and most requests timed out on the client before they
reached AWS: the ALB received about 7,500–13,000 requests per minute instead of the ~95,000 sent
(`cloudwatch_per_minute.csv`). The ALB's request count per task therefore stayed under the target, so
autoscaling never saw the surge. The run in the tables above uses a smaller step and a lower target for that reason.

## What Part B shows
1. **Autoscaling works, but it takes about 6 minutes, and almost all of that is deciding.** Starting a Fargate task
   and passing the ALB health check took about 30 seconds; the other 5.6 minutes were the alarm waiting for
   several one-minute data points above the target. Target tracking reacts to minutes, not seconds.
2. **An overloaded node does not serve its capacity, it serves less.** Before help arrived, the single node
   served 172 requests/s, a third of the 529 it handles normally, because it spent most of its work on
   requests that timed out anyway. So 78% of requests failed. A sudden surge has to be absorbed by headroom
   (a higher minimum task count or a lower target) or turned away early (a queue or load shedding, as in
   Experiment 5), because autoscaling arrives too late for it.
3. **Scaling on request count can be blind to demand.** In the first attempt, requests that never reached the
   ALB were never counted, so the cluster stayed at 1 node while clients failed. A metric that grows when a
   node is overloaded (CPU or latency) would not have that blind spot.
4. **It overshoots and comes back slowly.** It went to 8 tasks (794 / 132 ≈ 6 needed), most likely because each
   decision uses minute data from a few minutes earlier, when fewer tasks were carrying the load. Scale-in only
   started 17.7 minutes after the drop and removes one task at a time, so we paid for up to 8 tasks for over
   20 minutes of load that 1 task could serve. AWS makes scale-in slow on purpose: removing capacity too early is
   worse than paying a little longer.

## Worst case and base case
- **Base case:** load that grows gradually, or a cluster kept above the peak: nodes are added before anyone
  notices, and each added node adds its full capacity (Part A, up to 2 nodes).
- **Worst case:** a sudden surge onto a cluster sized for the quiet period: about 6 minutes of mostly failed
  requests, with the overloaded node serving a third of its normal throughput.

## Caveats
- One run per step and 30 s steps, so there are no confidence intervals; small differences (a few %) between steps are not meaningful.
- Load came from one laptop over the internet. At up to ~2,100 rps with fast answers it kept up (the
  load generator always sent the full rate), but it could not drive the 8-node cluster much harder.
- CPU comes from 1-minute CloudWatch averages, so short peaks inside a minute are smoothed out.
- Part B was run once. The 20 minutes after the drop caught the start of scale-in, not its end.
- In Part B the failures are partly the load generator's: an open-loop client with a 5 s timeout keeps adding
  requests to an overloaded node. Real clients that back off would see fewer failures and slower answers.

## Left to do
- [ ] Per-task request counts and larger tasks (1 vCPU) to explain the uneven load at 4 and 8 nodes.
- [ ] Finer steps at 8 nodes (between 2,116 and 3,174 rps).
- [ ] Part B with a CPU target and with a minimum of 2 tasks, to compare against the request-count target.
