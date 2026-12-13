# Experiment 3 — Rate limiter accuracy across nodes

Owner: Saravjit · Issue #19 · Course concept: **consistency models**
Status: **done.** Local run Nov 25; AWS run Dec 4 (see "AWS run" below).

## Question
With N gateway nodes, does a key limited to L requests get L in total (one
strongly consistent counter in Redis) or up to N × L (a separate counter on each
node)? What does the shared check cost?

## Setup (as run)
| | |
|---|---|
| Machine | one 4-vCPU Linux container; every process on localhost |
| Gateway | 1, 2, 4, 8 real `cmd/gateway` processes, requests sent round-robin (stands in for the ALB) |
| Redis | Redis 7.0.15, local `redis-server` |
| Limit | one API key, **600/min (10 rps), burst 10** → allowed in 30 s = 10 + 10 × 30 = **310** |
| Load | **100 rps for 30 s**, open loop (`experiments/tools/loadgen`), 3,000 requests per run |
| Isolation | provider never limits (mock, 20 ± 5 ms), cache off, queue off, budgets unlimited: only the limiter decides |
| Repeats | 3 per configuration (24 runs) |

Reproduce: `REDIS_ADDR=localhost:6379 ./experiments/03-ratelimit/run.sh`, then `python3 experiments/tools/charts.py 3`.

## Results
Admitted requests were **identical in all 3 repeats** of every configuration.

| Nodes | Per-node counters: admitted | Over-admission | Shared Redis: admitted | Over-admission |
|---|---|---|---|---|
| 1 | 309 | −0.3% | 309 | −0.3% |
| 2 | 618 | **+99%** | 309 | −0.3% |
| 4 | 1,236 | **+299%** | 309 | −0.3% |
| 8 | 2,472 | **+697%** | 309 | −0.3% |

![Over-admission vs node count](results/over_admission.png)

| Nodes | Limiter check, per-node (mean) | Limiter check, Redis (mean, range over repeats) | End-to-end p50 / p99, Redis |
|---|---|---|---|
| 1 | 0.9 µs | 150 µs (147–156) | 21.7 / 26.3 ms |
| 2 | 0.7 µs | 156 µs (149–165) | 21.4 / 26.9 ms |
| 4 | 0.8 µs | 168 µs (149–197) | 21.4 / 26.5 ms |
| 8 | 0.9 µs | 197 µs (171–232) | 22.1 / 26.6 ms |

![Limiter check latency](results/limiter_latency.png)

(Per-node counters' end-to-end latency was 21.2–21.7 ms p50 and 26.4–26.5 ms p99: the same within noise.)

## What it shows
1. **Per-node counters over-admit by exactly (N − 1) × 100%.** Each node sees 1/N of
   the traffic and enforces the full limit on its share, so the key gets N × L.
   With 8 nodes a customer paying for 10 rps got 80 rps. This is the cost of the
   weaker consistency model: each node's view of "how much has this key used" is
   only its own.
2. **The shared Redis counter holds the limit exactly at every node count** (309
   of 310 allowed; the last request is sent at t = 29.99 s, just before the
   310th token refills at t = 30 s). The token bucket runs as one atomic Lua script using Redis's clock, so
   concurrent nodes can't double-spend a token and clock skew can't matter.
3. **The price is one Redis round trip per request: ~0.15–0.2 ms here**, about
   200× the in-process check but under 1% of the 21 ms end-to-end request, and
   tiny next to a real LLM call (~1 s). It grows with node count (150 → 197 µs) as
   more processes compete for one Redis and, here, for the same 4 CPUs.

## AWS run (Dec 4, 2026)

Run with `experiments/aws/run-exp3-4-5.sh exp3`. Raw data, summary and charts are in `results/aws/`.

| | |
|---|---|
| Gateway | 1, 2, 4, 8 ECS Fargate tasks behind the ALB (the ALB spreads requests, no client-side round robin) |
| Redis | one ECS task behind an internal NLB |
| Limit | one API key, 600/min (10 rps), burst 10, so **610 allowed** in 60 s |
| Load | **100 rps for 60 s** from a laptop, open loop, 6,000 requests per run |
| Isolation | as local: mock 20 ± 5 ms with no limit, cache off, queue off, budgets off |
| Repeats | 3 per configuration (24 runs) |

| Nodes | Per-node counters: admitted | Over-admission | Shared Redis: admitted | Over-admission | Redis check time |
|---|---|---|---|---|---|
| 1 | 609 | −0.2% | 609 | −0.2% | 1.15 ms |
| 2 | 1,218 | **+99.7%** | 609 | −0.2% | 0.70 ms |
| 4 | 2,433 to 2,435 | **+299%** | 609 | −0.2% | 0.97 ms |
| 8 | 4,865 to 4,866 | **+698%** | 609 | −0.2% | 0.95 ms |

The in-process check took 1.4 to 1.7 µs. End-to-end latency (measured from the laptop, so
it includes the internet round trip) was p50 53 to 55 ms and p99 84 to 96 ms in every
configuration, with no difference between the two limiters.

What the AWS run adds:
1. **Same result on real infrastructure, with a real load balancer.** Per-node counters
   gave the key N times its limit, to within 2 requests in every repeat. The shared counter
   gave exactly 609 of 610 on 1, 2, 4 and 8 nodes.
2. **The shared check costs about 1 ms on AWS**, 5 times the local 0.15 to 0.2 ms, because
   each check goes from the gateway task through the NLB to the Redis task. It did not grow
   with node count (0.7 to 1.15 ms, no trend), so 8 nodes did not overload one Redis at 100 rps.
   1 ms is invisible next to the 55 ms request here and the ~1 s of a real LLM call.

![Over-admission on AWS](results/aws/over_admission.png)
![Limiter check time on AWS](results/aws/limiter_latency.png)

## Caveats
- **Local run:** all processes shared 4 CPUs, so the latency growth with
  node count mixes Redis contention with CPU contention. On ECS (separate tasks,
  ElastiCache in the same AZ) expect a higher base (~0.5–1 ms network round trip)
  and a flatter curve.
- Round-robin across nodes is the best case for per-node counters being "fair";
  a skewed balancer would make their over-admission uneven per node but the total
  stays up to N × L.
- One hot key. The plan's hot-key vs 1,000-keys test (does a single Redis key
  become a bottleneck?) is not run yet.

## Left to do (Week 3)
- [x] Repeat on ECS with 1/2/4/8 tasks behind the ALB (Dec 4). Redis ran as an ECS task, not ElastiCache.
- [ ] Hot key vs 1,000 keys at the same total load.
- [ ] Optional: local counters synced periodically to Redis (the middle ground) to plot over-admission vs sync interval.
