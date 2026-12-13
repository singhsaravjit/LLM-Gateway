# LLM Request Gateway: Experiments Report

CS 6650 Fall 2026 · Dinesh Bachchani, Kanad Motiwale, Preshit Ravindra Pimple, Saravjit Singh ·
https://github.com/singhsaravjit/LLM-Gateway

**The system.** A gateway between applications and an LLM provider. Several identical, stateless Go
nodes run behind a load balancer (ECS Fargate and an ALB on AWS) and share state through Redis: a
response cache with request coalescing, a per-key rate limiter, team budgets, an overflow queue with
a shared provider pacer, and cheap/strong model routing with retries, a circuit breaker and
fallback. Every Redis call has a 50 ms budget and a defined behavior when Redis is down.

**Method.** A mock provider (`cmd/mockllm`) imitates latency (800 ± 300 ms), a 50 rps rate limit,
errors and token prices, so load tests cost nothing. Each experiment changes one setting against a
baseline. Load came from Locust or our open-loop generator on a laptop. Scripts, raw data and a
longer write-up per experiment are in `experiments/0N-*/`. The full report with design details is
`docs/report/REPORT.md`.

## 1. Shared cache (Dinesh)

**Purpose and trade-off.** How much does a cache in Redis, shared by every node, save compared to a
cache in each node's memory? It trades a network hop and Redis memory for hits that any node can
use, and the TTL trades freshness against cost.

**Setup (AWS).** 2 or 4 nodes, Locust with 20 users for 2 minutes per run, 1,000 prompts with a
Zipf-like skew, Redis emptied before each run.

![Exp 1](../../experiments/01-caching/results/aws_hit_rate_cost.png)

**Analysis.**
- **Sharing keeps the hit rate as nodes are added.** A per-node cache must see a prompt once on
  every node, and the ALB spreads repeats across nodes: 74.9% hits on 2 nodes, 66.1% on 4. The
  shared cache stayed at 83% on both, for **71% lower cost** ($0.308 → $0.090 per 1,000 requests).
- **TTL 30 s instead of 300 s** dropped hits to 68.5%. Fresher answers cost 58% more per request.
- **The cache helps the median, not the tail:** p50 fell from 860 ms to 25 ms (the laptop-to-ALB
  network), but p95 stayed above 1 s because the slowest requests are misses. With every prompt
  unique (the worst case), latency and cost matched cache off.

**Limitations.** One 2-minute run per setting; real traffic may repeat less than our Zipf mix.

## 2. Request coalescing (Dinesh)

**Purpose and trade-off.** A popular prompt that is not cached yet arrives many times at once (a
cache stampede). Coalescing makes duplicates wait for one provider call: it trades a short wait and
a Redis lock for paying once. `local` groups requests on one node (Go `singleflight`). `redis` adds
a lease lock (`SET NX PX`, released by compare-and-delete) so one node in the cluster calls the
provider and the others poll the cache.

<img src="../../experiments/02-coalescing/results/aws_provider_calls.png" class="right" alt="Exp 2">

**Setup (AWS).** Bursts of 200 identical requests at the same instant on a cold key, on 1, 2 and 4
nodes, default settings (queue on).

**Analysis.**
- `off` made 195 to 200 provider calls (on 1 node, 5 more got a provider 429), `local` one per
  node (1, 2, 4), and **`redis` exactly one at every cluster size**. The 199 others returned `COALESCED` and paid $0.
- Every coalesced request finished in about one provider call (0.8 to 1.2 s). Without coalescing
  the burst exceeded the provider's limit and waited in the queue: **slowest 13 s** on 1 node.
- If the lock holder dies, the lease expires (request timeout + 1 s); waiters give up after 5 s and
  call the provider, so coalescing never fails a request.

**Limitations.** Bursts were run once per setting; we did not inject a lock-holder crash on AWS.

## 3. Rate limiter accuracy across nodes (Saravjit)

**Purpose and trade-off.** With N nodes, does a key limited to L get L, or N × L? Per-node counters
are free but each node only sees its own traffic (weak consistency). One counter in Redis (an
atomic Lua token bucket using Redis's clock) is exact but costs a round trip per request.

**Setup (AWS).** 1 to 8 nodes, one key at 10 rps with burst 10 (610 allowed in 60 s), 100 rps
offered for 60 s, 3 repeats.

<img src="../../experiments/03-ratelimit/results/aws/over_admission.png" class="right" alt="Exp 3">

| Nodes | Per-node: admitted | Redis: admitted | Redis check |
|---|---|---|---|
| 1 | 609 | 609 | 1.15 ms |
| 2 | 1,218 (+99.7%) | 609 | 0.70 ms |
| 4 | 2,435 (+299%) | 609 | 0.97 ms |
| 8 | **4,866 (+698%)** | 609 | 0.95 ms |

**Analysis.** Per-node counters over-admit by exactly (N − 1) × 100%: with 8 nodes a customer paying
for 10 rps got 80. The Redis counter held 609 of 610 at every size, identical across repeats. The
price is about 1 ms on AWS (0.2 ms locally), flat with node count and invisible next to a 1 s LLM
call; end-to-end p50 was the same for both.

**Limitations.** One hot key; we did not test many keys or a Redis cluster.

## 4. Redis failure: fail open vs fail closed (Saravjit)

**Purpose and trade-off.** When the limiter's Redis is unreachable, the gateway must choose
availability (fail open: serve, limit not enforced) or consistency (fail closed: refuse with 503).
This is the CAP trade-off for one component.

**Setup (local, re-run after fix #44).** 2 nodes, one key at 10 rps, 50 rps for 40 s, Redis stopped
(or paused, so it hangs) from t = 10 to 25 s. Repeated on AWS by scaling the Redis service to 0.

![Exp 4](../../experiments/04-redis-failure/results/timeline.png)

**Analysis.**
- **Fail open** let through **750 of 750** requests during the outage, 5 times the 150 the limit
  allows. **Fail closed** never exceeded the limit but rejected 780 requests, including the ones
  the key was entitled to. Both switched within one second and recovered within one second,
  without a restart. We chose fail open for rate limits and fail closed is available for budgets.
- The 50 ms budget contained a hung Redis (worst request 79 ms instead of a 3 s timeout). This
  experiment found that go-redis retries made a refused connection cost 50 ms; turning them off
  (#44) brought down-case p99 from 77 ms to 27 ms.
- On AWS the same trade-off appeared (1,300 of 1,300 admitted vs 1,269 × 503).

**Limitations.** On AWS, ECS cut Redis off about 2 minutes late, so recovery was only measured locally.

## 5. Overflow queue under provider rate limits (Saravjit)

**Purpose and trade-off.** Above the provider's 50 rps, should excess requests fail fast (429) or
wait in a queue? A queue trades latency for success. All nodes share one pacer at 45 rps (a safety
margin under 50) through Redis, with a bounded queue (`503` when full, `504` after 30 s).

**Setup (AWS).** 2 nodes, queue off / max 1,000 / max 100, steady 0.5× to 3× the provider limit for
60 s, and bursts of 150 rps.

<img src="../../experiments/05-queueing/results/aws/success_rate.png" class="right" alt="Exp 5">

| Case | Queue off | Queue 1,000 | Queue 100 |
|---|---|---|---|
| 5 s burst at 3× | 78.6% | **100%**, p99 24.6 s | not run |
| Steady 1× | 100%, p99 1.1 s | 100%, p99 13.5 s | 94.2%, p99 5.6 s |
| Steady 1.5× | **67.7%** | 58.4%, p99 29.9 s | 62.9%, p99 5.6 s |

**Analysis.**
- **A queue turns a short burst into zero failures** (78.6% → 100%), and the shared pacer gave zero
  provider 429s in every queued run across nodes.
- **It cannot fix sustained overload; it only changes how requests fail.** At 1.5× the queue did
  worse than none: the provider serves up to 50 rps without it (67.7% of 75), but the pacer holds
  the cluster to 45 (at most 60%), and a big queue makes requests wait 30 s before failing anyway.
- Keep the queue small (fast 503s, p99 5.6 s) and set the pacer from the provider's measured limit.

**Limitations.** One run per setting; the mock's per-second limit is gentler than real providers'.

## 6. Routing and failover (Preshit)

**Purpose and trade-off.** Routing sends some traffic to a cheap model (cost vs answer quality).
When the strong model fails, retries, a circuit breaker and fallback to cheap trade a slower tail
and some cheaper answers for fewer errors.

**Setup (local).** 1 node, 20 rps, strong 2.5× slower and about 16.7× pricier than cheap. Strong
failing 10% or 50% of calls, or fully down for 15 s; fallback on and off.

<img src="../../experiments/06-routing-failover/results/timeline.png" class="right" alt="Exp 6">

**Analysis.**
- All-cheap routing cost **94% less** ($1.51 → $0.09 per 1,000 requests). p99 stayed at strong's
  latency until no traffic went to strong.
- **Strong down for 15 s:** with fallback, **0 of 300** requests failed and traffic moved to cheap in
  3.2 s. Without fallback, 300 of 300 failed, plus 229 errors after strong had recovered, because
  the breaker stays open for 10 s.
- **A breaker without fallback makes partial failure worse:** at 50% strong errors it opened and
  rejected everything (88% errors, where retries alone would fail about 12.5%). With fallback: 0 errors.

**Limitations.** One local node; the mock's failures are slow 500s, not refused connections.

## 7. Horizontal scaling and autoscaling (Kanad)

**Purpose and trade-off.** Stateless nodes should scale linearly, unless shared state (Redis)
becomes the bottleneck. Autoscaling trades paying for idle capacity against reacting late.

**Setup (AWS).** 0.25 vCPU gateway tasks, cache and queue off (2 Redis calls per request), load
rising in steps until more than 1% failed or p99 passed 1 s. Then ECS target tracking (1 to 8
tasks) with a step from 106 to 794 rps.

<img src="../../experiments/07-scaling/results/aws/scaling.png" class="right" alt="Exp 7">

| Nodes | Max rps | vs linear | Redis CPU |
|---|---|---|---|
| 1 | 529 | 100% | 4% |
| 2 | **1,058** | **100%** | 7% |
| 4 | 1,587 | 75% | 6% |
| 8 | ≥ 2,116 | ≥ 50% | 20% |

**Analysis.**
- **Two nodes did exactly twice the work of one.** Redis stayed under 20% of a vCPU at over
  2,000 rps, so shared state was not the limit. Beyond 2 nodes the busiest gateway hit 100% CPU while
  the average was about 55%: uneven load, not Redis, capped throughput.
- **Autoscaling is too slow for a surge:** new tasks arrived after about 6 minutes, mostly waiting
  for the CloudWatch alarm, and 78% of requests timed out meanwhile. It overshot to 8 tasks and
  kept them for 18 minutes. Surges need headroom or early rejection (Exp. 5's backpressure).

![Exp 7 autoscaling](../../experiments/07-scaling/results/aws/partB_timeline.png)

**Limitations.** Load from one laptop could not push 8 nodes harder; Part B was run once.

## What the experiments show together

Shared state in Redis is what makes a stateless cluster correct (Exp. 1, 3) and coordinated (Exp. 2,
5), and it was never the bottleneck (Exp. 7: 20% CPU at 2,000 rps). Its cost is a network round trip
(about 1 ms on AWS) and a new failure mode, so every Redis-backed feature needs a time budget and a
chosen fallback: fail open for optimizations (cache, coalescing, queue), and a deliberate choice for
limits (Exp. 4). Queues, breakers and autoscaling help with short trouble but not sustained overload,
which needs headroom or fast rejection (Exp. 5, 6, 7).
