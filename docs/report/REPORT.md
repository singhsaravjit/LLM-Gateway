# LLM Request Gateway: Final Report

CS 6650 Building Scalable Distributed Systems · Fall 2026

Team: Dinesh Bachchani · Kanad Motiwale · Preshit Ravindra Pimple · Saravjit Singh

Repository: https://github.com/singhsaravjit/LLM-Gateway

> **Status: final (Dec 13, 2026).** Numbers come from the scripts and raw data in `experiments/`.
> Experiments 1 to 5 were run both locally and on AWS, Experiment 6 locally, and Experiment 7 on AWS.
> Each result says where it was measured.

---

## 1. Summary

Applications that call large language models (LLMs) repeat a lot of work. The same question is
asked again and again, each call costs money, and every provider limits how many requests per
second a customer may send. When many application servers call the provider directly, nobody
coordinates: they pay twice for the same answer, go over the provider's rate limit and get 429
errors, and no one can stop one team from spending the whole budget.

We built a **gateway** that sits between applications and the LLM provider. It runs as several
identical, stateless nodes behind a load balancer and shares its state through Redis. It adds:

- a **shared response cache** with **request coalescing**, so an answer is paid for once,
- **distributed rate limiting** per API key that holds the limit exactly across nodes,
- **per-team monthly budgets**,
- an **overflow queue** with a shared pacer that keeps all nodes under the provider's limit,
- **model routing** (cheap or strong model) with **retries, a circuit breaker and fallback**.

Every Redis-backed feature has a defined behavior when Redis is slow or down, and we measured
those behaviors.

Main results (where each was measured is in brackets):

| Feature | Result |
|---|---|
| Shared cache (Exp. 1, AWS) | 83% hit rate on 2 and 4 nodes, **69 to 71% lower cost per request**; a cache in each node's memory falls to 66% hits on 4 nodes |
| Request coalescing (Exp. 2, AWS) | 200 identical requests: **200 → 1 provider call** on 1, 2 and 4 nodes |
| Distributed rate limit (Exp. 3, local and AWS) | Per-node counters over-admit by **(N − 1) × 100%** (8 nodes: +697% local, +698% AWS); the shared Redis counter holds the limit exactly on 1 to 8 nodes, for about 0.2 ms per request locally and about 1 ms on AWS |
| Redis failure (Exp. 4, local and AWS) | Fail open keeps serving but lets through 5× the limit; fail closed holds the limit but rejects everything; both switch within 1 s, and recover within 1 s (local) |
| Overflow queue (Exp. 5, local and AWS) | A 5 s burst at 3× the provider limit: **79% → 100% success** in both; zero provider 429s with the queue on; a queue cannot fix sustained overload, and its pacer margin costs up to 10% of capacity |
| Routing and failover (Exp. 6) | Failover in about 3 s with 0 errors over a 15 s outage; all-cheap routing 94% cheaper (local) |
| Horizontal scaling (Exp. 7, AWS) | 1 → 2 gateway nodes: **529 → 1,058 rps, exactly 2×**; 4 and 8 nodes reach 75% and ≥ 50% of linear because load is uneven, not because of Redis (≤ 20% CPU). Autoscaling needs **about 6 minutes** to add nodes after a surge; 78% of requests failed in between |

---

## 2. Architecture

```
client ──► ALB ──► gateway nodes (stateless, ECS autoscaled)
                    │ 1. rate limit per API key ──────────┐
                    │ 2. route (cheap/strong), cache ─────┼──► Redis: cache, counters,
                    │ 3. team budget check ───────────────┤          budgets, locks, queue
                    │ 4. coalescing → pacer/queue ────────┘
                    │      └──► provider client (retries, breaker, fallback) ──► LLM / mock
                    └──► /metrics ──► Prometheus ──► Grafana
```

**Request path.** Each request goes through the same steps in one gateway node
(`cmd/gateway/server.go`):

1. **Rate limit** by API key (token bucket in Redis). Over the limit: `429`.
2. **Route** to the cheap or strong model (by prompt length), then **cache lookup**. A hit is
   answered from Redis for $0. The model is part of the cache key, so routing comes first.
3. **Budget check** for the team. Only requests that will cost money are checked, so a team over
   its budget still gets cached answers. Over budget: `402`.
4. **Provider call.** Identical misses in flight are **coalesced** into one call. The call goes
   straight to the provider if the shared **pacer** has a token, otherwise into the **overflow
   queue**. The provider client **retries**, has a **circuit breaker** per model and **falls
   back** to the other model. Then the spend is recorded and the answer is cached.

**Why stateless nodes plus Redis.** The load balancer can send any request to any node, and
nodes can be added or removed at any time (autoscaling, deploys). So nothing a node knows only
locally can be correct for the cluster: a per-node cache misses answers other nodes paid for, and
a per-node rate limit lets a key through once per node. All shared state lives in one Redis, and
every Redis call has a 50 ms budget so a slow Redis cannot stall requests.

**Redis keys** (full table in `docs/api.md`):

| Key | Use | Owner |
|---|---|---|
| `rl:<api-key>` | token bucket per key | Saravjit |
| `rl:provider:<model>` | shared provider pacer | Saravjit |
| `budget:<team>:<yyyy-mm>` | spend in micro-dollars | Saravjit |
| `queue:provider`, `reply:<node>` | overflow queue and replies (Redis Streams) | Saravjit |
| `cache:<sha256(model, messages, max_tokens)>` | cached response, with TTL | Dinesh |
| `lock:<cache-key>` | coalescing lock (lease) | Dinesh |

---

## 3. Components

### 3.1 Gateway core, routing and resilience (Preshit)

**Pipeline** (`cmd/gateway`). `config.go` reads and validates every setting once, `wiring.go`
builds the components from it (each owner's in-memory or Redis version, picked by `*_BACKEND`),
`server.go` is the request handler and `middleware.go` wraps it. The split (#30) lets tests build
the handler with fakes. One request:

```
client ─► middleware: request ID (X-Request-ID kept or generated), panic → 500
           └─► handler
                1. API key, team, JSON body       ─ bad ──► 400 / 401
                2. rate limit per API key         ─ over ─► 429
                3. route: cheap | strong
                4. cache lookup (key has model)   ─ hit ──► answer for $0
                5. team budget check              ─ over ─► 402
                6. coalescer ─► pacer token? ─ yes ─► provider.Resilient ─► LLM / mock
                                             ─ no ──► overflow queue ─► worker ─► provider.Resilient
                7. charge the team, cache the answer, headers, one JSON log line
```

Every answer carries `X-Cache`, `X-Model-Used` and `X-Cost-USD`. Each served request writes one
JSON log line with the request ID, masked key, team, model, cache result, tokens, cost, cost saved,
latency and queue wait; Experiment 1's analysis reads these lines. A bad setting (a typo such as
`PROVIDER_TIMEOUT_MS=3o000`, or `CACHE_BACKEND=redis` without `REDIS_ADDR`) stops the gateway at
startup with one error listing every problem, instead of silently using a default (#43, #30).
Direct provider calls have a per-request timeout (`REQUEST_TIMEOUT_MS`), and on SIGTERM the
gateway drains the requests in flight.

**Routing** (`internal/router`). Routing comes before the cache lookup because the model is part
of the cache key.
- *Explicit:* `"model": "cheap"` or `"strong"` forces that model; any other name is sent to the
  provider as is. `""` or `"auto"` lets the gateway decide.
- *Length rule* (default): prompts with at most `ROUTER_MAX_CHEAP_CHARS` (500) characters go to
  cheap, longer ones to strong. Length is a cheap stand-in for difficulty.
- *Cheap share* (`ROUTER_CHEAP_SHARE`, for Experiment 6): about that fraction goes to cheap, chosen
  by a sha256 hash of the messages, so the same prompt always gets the same model and cache entry.

**Provider resilience** (`internal/provider`, #47). One `Resilient` client is shared by the direct
path and the queue workers.
- *Retries:* up to 3 attempts per model on 5xx, timeouts and connection errors, with exponential
  backoff and full jitter (`rand[0, min(2 s, 100 ms × 2^n)]`), never past the request deadline.
  4xx is not retried. A provider 429 is returned unchanged and does not count against the breaker:
  the overflow queue waits for the pacer instead of hammering a provider that is already saying no.
- *Circuit breaker per model:* `closed ─(5 failures in a row)─► open ─(10 s)─► half-open: one probe`;
  the probe's result closes or reopens it. While open, calls fail at once without reaching the provider.
- *Fallback:* when cheap or strong fails (retries used up or breaker open), the other model
  answers. `X-Model-Used` and `X-Cost-USD` show the model that answered, and a fallback answer is
  not cached under the routed model's key, so a cheap answer is never served later as strong.
  `FALLBACK_ENABLED=false` turns it off for the baseline.

**Real provider** (`PROVIDER=real`). An adapter for any OpenAI-compatible API maps cheap and strong
to `MODEL_CHEAP` / `MODEL_STRONG` and prices them from `PRICE_*_PER_M` (USD per 1M tokens). It sends
only `model`, `messages` and `max_tokens`; the API key comes only from the environment, is never
logged and is removed from provider error messages. Verified against Groq (gpt-oss-20b as cheap,
gpt-oss-120b as strong) with five calls covering auto routing, a cache hit, an explicit strong
request and `no_cache`: every `X-Cost-USD` matched Groq's prices, e.g. 78 input and 95 output tokens
on cheap = 78 × $0.075 + 95 × $0.30 per 1M = $0.000034 (`docs/demo/preshit-demo.md`).

**Limitations.**
- Retries skip the pacer (#9): it is checked once per request, so one token can become up to 6
  provider calls (3 attempts × 2 models).
- Panic recovery covers the request's own goroutine. With coalescing on, the provider is called in
  the coalescer's goroutine (singleflight re-panics there), and queued requests in the queue workers;
  a panic in either still crashes the process (ECS restarts the task).
- Breakers are per node: with N nodes each needs its own 5 failures to open and sends its own probes.

### 3.2 Shared cache and request coalescing (Dinesh)

**Shared cache** (`internal/cache`). Responses are stored in Redis under
`cache:<sha256 of model, messages and max_tokens>` with a TTL (`CACHE_TTL_SECONDS`, default
300 s), so an answer paid for through one node is a hit on every other node. `max_tokens` is in
the key so a reply cut short at a small limit is never served to a request that allows more; it
is left out when not set, so those keys did not change when it was added.

The cache is an optimization, so it **fails open**: every Redis call has a 50 ms budget, and a
slow or unreachable Redis, or an entry that cannot be decoded, is served as a miss from the
provider and counted in `cache_errors_total`. Two go-redis defaults had to change to make that
budget real, in the shared client (`internal/redisx`) that every component uses:

- `ContextTimeoutEnabled`: without it go-redis ignores the request deadline on reads and waits
  for its own 3 s read timeout.
- Retries off by default (#44): go-redis retries a failed command 3 times, so with Redis down
  every call used the full 50 ms. With Redis down and a 20 ms mock provider, a request took
  275 ms before the fix and 25 ms after. Saravjit found this in Experiment 4.

Controls and visibility: `CACHE_ENABLED`, per-request `no_cache`, `X-Cache: HIT | MISS | BYPASS |
COALESCED`, metrics for hits, misses, errors and lookup latency, `cost_saved_usd_total` (what the
provider would have charged for each hit), and a Grafana dashboard with hit rate, dollars saved vs
spent and lookup p50/p95/p99.

**Staleness.** A cached answer can be older than what the model would say now. The TTL bounds
how old: this is eventual consistency with a time bound, and Experiment 1 measures the trade
between freshness and cost.

**Cache stampede and coalescing** (#41). The cache only helps once the first answer is stored.
When many identical prompts arrive before that, all of them miss and all call the provider.
`CACHE_COALESCE` fixes this at two levels:

- `local`: Go `singleflight` groups identical requests in flight inside one node; one calls the
  provider, the others wait for its answer.
- `redis`: the one request per node that would call the provider first takes
  `SET lock:<key> <token> NX PX <REQUEST_TIMEOUT_MS + 1 s>`. The holder calls the provider,
  stores the answer, then releases the lock. Other nodes poll the cache every 50 ms for up to 5 s.

Design choices: the lock is a **lease** (it expires, so a crashed holder cannot block a key);
it is **released only by its owner** (a Lua compare-and-delete, so a slow node whose lease
expired cannot delete another node's lock); the answer is stored **before** the lock is released;
waiters that time out, or a Redis error, mean the request calls the provider itself, so
coalescing can add latency but never fails a request. Only the request that called the provider
pays, in dollars and in its team budget. Coalescing sits in front of the queue, so a burst of
identical requests puts one job in the queue, not N.

### 3.3 Rate limiting, budgets and the overflow queue (Saravjit)

- **Rate limiter** (#32): a token bucket per API key, run as one atomic Lua script in Redis using
  Redis's clock, so concurrent nodes cannot spend the same token and clock skew between nodes
  does not matter. `RATELIMIT_FAIL_MODE=open|closed` picks the behavior when Redis is down.
- **Budgets** (#39): monthly spend per team in `budget:<team>:<yyyy-mm>` as integer micro-dollars
  (`INCRBY`), which avoids floating-point drift. Checked before the provider call, charged after
  it. Alerts at 80% of the cap. Check and spend are separate steps, so concurrent requests can
  pass the check together: the over-spend is at most (requests in flight) × (cost of one
  request), which `max_tokens` bounds. We accept this and report it.
- **Overflow queue** (#40): Redis Streams with a consumer group, so workers on any node can serve
  any job, plus a shared provider pacer (`rl:provider:<model>`, default 45 rps, just under the
  mock's 50). A request takes a pacer token and calls the provider directly; without a token it
  goes into the queue. Results go back to the waiting node through a per-node reply stream.
  Jobs carry their deadline so workers never pay for a request whose client gave up. A full
  queue answers `503 queue_full` at once (backpressure); a request waiting too long gets
  `504 queue_timeout`. If Redis is unavailable, requests wait in a local in-process queue
  instead (#51), so a provider 429 still never reaches the client; only the queue bound and the
  pacing become per node.

### 3.4 Infrastructure, mock provider and observability (Kanad)

- **Mock LLM** (`cmd/mockllm`): configurable latency (800 ± 300 ms by default, the strong model
  2.5 times slower), a provider rate limit that answers 429, an error rate (per model since Exp. 6),
  and token usage, so every load test costs $0.
- **Local stack** (`docker-compose.yml`): gateway, mock, Redis, Prometheus (discovers every
  gateway replica by DNS) and Grafana with a provisioned cache dashboard.
- **Load tests**: Locust with a Zipf-like prompt mix (a few prompts repeat a lot, like real
  traffic), and an open-loop load generator for experiments that need a fixed arrival rate.
- These three came from the project scaffold (Saravjit) and were extended by Dinesh (cache dashboard,
  Locust settings) and Preshit (per-model errors).
- **AWS** (#21, #22, #49): Terraform for a VPC with public subnets and no NAT gateway, ECR, ECS
  Fargate gateways behind a public ALB (health check on `/healthz`), and exactly one mock task and one
  Redis task behind an internal NLB. Learner Lab blocks Cloud Map service discovery, so the NLB gives
  them a fixed address; its idle timeout is raised to 1 hour so Redis connections in the gateway's
  pool are not dropped. Security groups allow only ALB → gateway → NLB → mock and Redis. ElastiCache
  is a Terraform option (not used in our runs), autoscaling tracks ALB requests per task, and every
  service logs to CloudWatch. Experiment settings are passed as one map of the gateway's own
  environment variables, so no experiment needed Terraform changes.
- **Image publishing**: `deploy/push-images.sh` builds `linux/amd64` images and pushes them to ECR; the
  Dockerfile cross-compiles, because Go crashed when built under amd64 emulation on Apple Silicon.
  `deploy/aws.sh` resets Redis and the gateways and lists each gateway's `/metrics`; every AWS
  experiment script uses it. Runbook in `docs/aws.md`.
- **Cost**: about $0.12 per hour with 2 gateways, and $0 after `terraform destroy`, which we ran after
  every session. We estimate all of Experiment 7 at about $2 of Learner Lab credit.

---

## 4. Experiments

**Method.** Each experiment changes one setting at a time against a baseline. Scripts, raw data
and a `RESULTS.md` per experiment are in `experiments/0N-*/`, so every number here can be
reproduced. Local runs use real gateway processes, a real Redis and the mock provider on one
machine; the AWS runs use the Terraform stack in `deploy/terraform` (ECS Fargate behind an ALB,
`docs/aws.md`). Experiments 1 to 5 have local and AWS runs, Experiment 6 is local only, and
Experiment 7 runs on AWS only.

### Experiment 1: Caching (Dinesh)

*Question:* how much does the shared cache cut provider calls, cost and latency, how does the TTL
change that, and what does sharing the cache across nodes buy?

*Setup (AWS):* gateways on ECS Fargate behind the ALB, Redis and the mock as ECS tasks, Locust on
a laptop with 20 users for 2 minutes per run, 1,000 prompts with a Zipf-like skew, mock at
800 ± 300 ms, rate limits, queue and budgets off, Redis emptied and gateways restarted before
each run. One setting changed per run.

| Run | Nodes | Hit rate | Cost per 1,000 requests | p50 | p95 | Requests/s |
|---|---|---|---|---|---|---|
| Cache off | 2 | n/a | $0.308 | 860 ms | 2,000 ms | 15.7 |
| **Shared Redis**, TTL 300 s | 2 | **83.2%** | **$0.090 (71% less)** | 25 ms | 1,100 ms | 38.9 |
| Per-node memory cache, TTL 300 s | 2 | 74.9% | $0.122 (60% less) | 25 ms | 1,100 ms | 33.7 |
| Shared Redis, TTL 30 s | 2 | 68.5% | $0.142 (54% less) | 26 ms | 1,400 ms | 30.4 |
| Every prompt unique | 2 | 0% | $0.295 | 860 ms | 2,000 ms | 15.8 |
| **Shared Redis**, TTL 300 s | 4 | **82.6%** | **$0.095 (69% less)** | 26 ms | 1,100 ms | 38.6 |
| Per-node memory cache, TTL 300 s | 4 | 66.1% | $0.159 (48% less) | 25 ms | 1,500 ms | 29.6 |

0 failed requests and 0 cache errors in every run.

*What it shows:*
- **Sharing is what keeps the hit rate up as the cluster grows.** With a cache in each node's
  memory, a prompt must be seen once per node before it hits, and the load balancer spreads repeats
  across nodes: 74.9% hits on 2 nodes, 66.1% on 4. The shared Redis cache stayed at about 83% on
  both, so adding nodes did not cost hits.
- **TTL is freshness against cost:** 30 s instead of 300 s gave 68.5% hits instead of 83.2%.
- **The cache helps the median, not the tail.** A hit took 2 ms on the laptop (25 ms on AWS, which
  is the network between the laptop and the ALB) against about 900 ms for a miss, so the same users
  sent 2.5 times more requests. p95 stays above 1 s because the slowest requests are misses.
- **The worst case costs nothing in latency:** with no repeats, latency matched cache off. The real
  cost is Redis memory filled with entries nobody reads again (about 450 bytes each).
- The laptop runs (1 node) gave the same picture: 82.5% hits and 67% lower cost at TTL 300 s.

### Experiment 2: Request coalescing (Dinesh)

*Question:* when identical requests arrive at the same moment on a cold key, how many reach the
provider?

*Setup (AWS):* bursts of N identical requests sent at the same instant to the ALB, coalescing
`off`, `local`, `redis`, on 1, 2 and 4 gateway nodes, default settings (queue on, pacer 45 rps).

| Mode | 1 node: N = 10 / 50 / 200 | 2 nodes | 4 nodes |
|---|---|---|---|
| off | 10 / 50 / 195 calls | 10 / 50 / 200 | 10 / 50 / 200 |
| local | **1 / 1 / 1** | 2 / 2 / 2 | 4 / 4 / 4 |
| redis | **1 / 1 / 1** | **1 / 1 / 1** | **1 / 1 / 1** |

*What it shows:* `local` gives one call per node; `redis` gives one per cluster at every size.
With coalescing every request in a 200-request burst finished at about one provider call's latency
(0.8 to 1.2 s). Without it, the burst is more than the provider allows per second, so it waited in
the overflow queue: p50 about 3 s, slowest 13 s on 1 node and 4.9 s on 4 nodes (each node's 8 queue
workers set how fast the backlog drains). In the 1-node `off` burst, 5 of 200 requests got a 429
from the provider; with coalescing there is one call, so this cannot happen. The laptop runs gave
the same call counts.

### Experiment 3: Rate limiter accuracy across nodes (Saravjit)

*Question:* with N nodes, does a key limited to L requests get L, or up to N × L?

*Setup:* 1, 2, 4 and 8 gateway processes, one key limited to 10 rps with a burst of 10 (310
allowed in 30 s), 100 rps offered for 30 s, open loop, 3 repeats.

| Nodes | Per-node counters: admitted | Over-admission | Shared Redis: admitted | Over-admission |
|---|---|---|---|---|
| 1 | 309 | −0.3% | 309 | −0.3% |
| 2 | 618 | +99% | 309 | −0.3% |
| 4 | 1,236 | +299% | 309 | −0.3% |
| 8 | 2,472 | **+697%** | 309 | −0.3% |

*What it shows:* per-node counters let a key through N times; with 8 nodes a customer paying for
10 rps got 80 rps. The shared counter holds the limit exactly at every node count. The price is
one Redis round trip, 0.15 to 0.2 ms, under 1% of a 21 ms request and tiny next to a real LLM
call. ![Over-admission](../../experiments/03-ratelimit/results/over_admission.png)

*On AWS (Dec 4):* 1, 2, 4 and 8 Fargate tasks behind the ALB, 100 rps for 60 s (610 allowed),
3 repeats. The result is the same with a real load balancer:

| Nodes | Per-node counters: admitted | Over-admission | Shared Redis: admitted | Redis check time |
|---|---|---|---|---|
| 1 | 609 | −0.2% | 609 | 1.15 ms |
| 2 | 1,218 | +99.7% | 609 | 0.70 ms |
| 4 | 2,435 | +299% | 609 | 0.97 ms |
| 8 | 4,866 | **+698%** | 609 | 0.95 ms |

A shared check costs about 1 ms on AWS, because it crosses the network through the internal NLB
to the Redis task. It did not grow with node count, and end-to-end p50 (55 ms from the laptop)
was the same for both limiters. Details: `experiments/03-ratelimit/RESULTS.md`.

### Experiment 4: Redis failure, fail open vs fail closed (Saravjit)

*Question:* when Redis is unreachable, what does each fail mode cost, and how fast does the
gateway recover?

*Setup:* 2 nodes, one key limited to 10 rps (410 allowed in 40 s), 50 rps for 40 s; Redis stopped
(down) or paused (hang) from t = 10 s to t = 25 s.

| Fault | Mode | Let through during the 15 s fault | Rejected with 503 | p99 |
|---|---|---|---|---|
| down | open | 750 of 750 (limit allows 150) | 0 | 27 ms |
| down | closed | 1 | 780 | 27 ms |
| hang | open | 750 of 750 | 0 | 77 ms |
| hang | closed | 1 | 753 | 31 ms |

*What it shows:* the CAP trade-off in numbers. Fail open stays available but lets a client
through at 5× its limit; fail closed never exceeds the limit but refuses even the requests the
client was entitled to. Both switch within the first second and recover within one second, with
no restart. The 50 ms budget contains a hung Redis (worst request 79 ms instead of a 3 s
timeout). This experiment also found the go-redis retry problem fixed in #44. Our default: fail
open for rate limits (an outage of the limiter should not become an outage of the product),
consider fail closed for hard budget caps. The table is the re-run after #44 (local, Nov 27).

*On AWS (Dec 4):* 2 Fargate nodes, 50 rps for 180 s, Redis service scaled to 0. The outage
confirmed the same trade-off. In the last 26 s, fail open admitted all 1,300 requests (the limit
allows about 260) and fail closed returned 503 for 1,269 of them. Both switched within one second, and p99 stayed
about 80 ms. ECS cut Redis off about 2 minutes later than planned, so the run ended before Redis came back
and recovery was only measured locally. Details: `experiments/04-redis-failure/RESULTS.md`.

### Experiment 5: Queueing under provider rate limits (Saravjit)

*Question:* when load is above the provider's limit, how much does the queue help and what does
it cost?

*Setup:* 2 nodes, mock limited to 50 rps, pacer 45 rps, wait timeout 30 s; queue off, on with
max 1,000, on with max 100; steady load 0.5× to 3× the limit, and bursts at 3×.

| Case | Queue off | Queue on (max 1,000) |
|---|---|---|
| 5 s burst at 3× the limit | 78.7% success (452 × 429) | **100% success**, p99 24 s |
| 20 s burst at 3× | 51.2% | 60.2% |
| Steady 1.5× | 68.3% | 70.7%, p99 29.9 s |

*What it shows:* a queue turns a short burst into zero failures at the cost of waiting. It
cannot fix sustained overload: throughput is capped by the provider either way, and only how the
excess fails changes (an instant 429, an instant 503 from a small queue, or a 504 after 30 s in a
big one). A big queue under overload is the worst case: requests wait the full timeout and fail
anyway. The shared pacer kept all nodes together under the provider limit: zero upstream 429s in
every queued run. ![Success rate](../../experiments/05-queueing/results/success_rate.png)

*On AWS (Dec 4):* 2 Fargate nodes, the same settings, 60 s runs.

| Case | Queue off | Queue on (max 1,000) | Queue on (max 100) |
|---|---|---|---|
| 5 s burst at 3× the limit | 78.6% (455 × 429) | **100%**, p99 24.6 s | not run |
| 20 s burst at 3× | 51.2% | 60.0% | not run |
| Steady 1× | 100%, p99 1.1 s | 100%, p99 13.5 s | 94.2%, p99 5.6 s |
| Steady 1.5× | **67.7%** | 58.4%, p99 29.9 s | 62.9%, p99 5.6 s |

The burst result holds on AWS, and there were again zero provider 429s with the queue on. With
longer runs, the cost of the pacer margin shows more clearly. Without a queue the provider serves
up to its 50 rps (67.7% of 75 rps). With the queue, all nodes together are held to the pacer's
45 rps (at most 60%), and the big queue also loses requests that time out after 30 s. At exactly
1× the margin builds a backlog (p99 13.5 s). Use the queue for bursts, keep it small, and set the
pacer from the provider's measured limit. Details: `experiments/05-queueing/RESULTS.md`.

### Experiment 6: Routing and failover (Preshit)

*Question:* how much does routing to the cheap model save, and when the strong model fails, how
much do retries, the breaker and fallback hide from clients, and how fast does traffic move to
cheap and back?

*Setup (local, Dec 4):* 1 gateway, cache and queue off, mock without a rate limit, cheap 800 ± 300 ms,
strong 2.5× slower; mock prices with strong about 16.7× cheap per token (the gpt-4o to gpt-4o-mini
ratio); open loop at 20 rps. Routing: `ROUTER_CHEAP_SHARE` from 0 to 1, 3 repeats. Failover: all
traffic to strong, strong failing 10% or 50% of calls (600 requests per run), or fully down from
t = 10 s to 25 s; fallback on and off, 1 run per case.

| Cheap share | Cost per 1,000 requests | Saving | p50 | p99 |
|---|---|---|---|---|
| 0 | $1.51 | n/a | 2.03 s | 2.73 s |
| 0.5 | $0.76 | 50% | 1.06 s | 2.70 s |
| 1 | **$0.09** | **94%** | 0.83 s | 1.09 s |

| Strong failing | Fallback | Client errors | Served by cheap | p99 | Cost per 1,000 answers |
|---|---|---|---|---|---|
| 10% | on | **0** | 0 | 5.5 s | $1.47 |
| 10% | off | 3 (0.5%) | n/a | 4.7 s | $1.49 |
| 50% | on | **0** | 79% | 5.4 s | **$0.37** |
| 50% | off | **526 (88%)** | n/a | 4.7 s | $1.51 |

| Strong down for 15 s | Fallback on | Fallback off |
|---|---|---|
| Requests sent during the outage that failed | **0 of 300** | 300 of 300 |
| Failover: first answer via cheap after the outage started | **3.2 s** | n/a |
| Back on strong after strong recovered | 11.2 s | 11.5 s |
| Errors after strong had recovered | 0 | **229** |

![Failover timeline](../../experiments/06-routing-failover/results/timeline.png)

*What it shows:*
- **Routing saves money almost in line with the share sent to cheap**: all cheap costs 94% less.
  The median gets faster at every step, but p99 stays at strong's latency until no traffic goes
  to strong. The real price is answer quality, which the mock cannot show.
- **Retries absorb sporadic errors at the cost of the tail:** at 10% errors, about 10% extra provider
  calls kept client errors at 0 with fallback (0.5% without), but p99 doubled (2.7 s → 5.5 s).
- **A breaker without fallback makes partial failures worse.** At 50% strong errors, 5 failures in a
  row come quickly, the breaker opens and rejects every request for 10 s, including the half that
  would have worked: 88% errors, where retries alone would fail about 12.5% (0.5³). With fallback the
  same breaker sends traffic straight to cheap: 0 errors and 75% lower cost per answer.
- **Failover took about 3 s and no client saw an error.** Detection is slower than "5 failures"
  suggests because each failed strong call takes a full strong latency (about 2 s) to come back.
- **Recovery is set by the breaker, not the provider.** The worst case is about `BREAKER_OPEN_MS` plus
  one strong call (about 12 s), because a probe can fail just before the provider recovers. With
  fallback that time is served by cheap; without it, it is 229 extra errors after the provider was
  already healthy. A shorter open period recovers sooner but probes a dead provider more often.

*Limits:* one local node and one run per failover case; the mock's failures are slow 500s (a refused
connection would open the breaker sooner). Details: `experiments/06-routing-failover/RESULTS.md`.

### Experiment 7: Horizontal scaling and autoscaling (Kanad)

*Question:* how does throughput grow as gateway nodes are added, does the shared state become the
limit, and how fast does ECS autoscaling add and remove nodes when the load changes?

*Setup (AWS, Dec 5 and 12):* gateway tasks of 0.25 vCPU behind the ALB; one mock (1 vCPU, no provider
limit, 50 ± 10 ms) and one Redis (1 vCPU). Cache and queue off, per-key limit out of the way, so each
request is the gateway's own work plus 2 Redis round trips (rate limit, spend). Open-loop load from a
laptop, a unique prompt per request. **Part A:** 1, 2, 4 and 8 nodes; the load rises in 30 s steps
until more than 1% fail or p99 passes 1 s. **Part B:** autoscaling between 1 and 8 tasks on ALB requests
per task (target 132 rps); 106 rps for 3 minutes, then 794 rps for 10, then 106 rps for 20.

| Gateway nodes | Max sustainable | vs N × 1 node | p99 at that load | CPU: busiest gateway / Redis / mock |
|---|---|---|---|---|
| 1 | 529 rps | 100% | 586 ms | 100% / 4% / 13% |
| 2 | **1,058 rps** | **100%** | 875 ms | 100% / 7% / 24% |
| 4 | 1,587 rps | 75% | 615 ms | 100% / 6% / 35% |
| 8 | ≥ 2,116 rps | ≥ 50% | 216 ms | 99% / 20% / 45% |

![Throughput vs gateway nodes](../../experiments/07-scaling/results/aws/scaling.png)

| Autoscaling after the step to 794 rps | Time |
|---|---|
| Desired count raised (1 → 4) | 5.6 min |
| New tasks healthy, errors gone | 6.1 min |
| Peak of 8 tasks (6 needed) | 9.6 min |
| Scale-in starts after the load drops | 17.7 min, one task at a time |

![Autoscaling timeline](../../experiments/07-scaling/results/aws/partB_timeline.png)

*What it shows:*
- **Stateless nodes scale.** Two nodes did exactly twice the work of one. Redis, shared by every node and
  touched twice per request, used at most 20% of one vCPU at over 2,000 rps, so shared state was not the limit.
- **Beyond 2 nodes the load was uneven.** At 4 and 8 nodes the busiest gateway was at 100% CPU while the
  average was 52–55%, and the slowest node sets p99. We did not pin down why (per-task counts were not
  recorded); likely the small 0.25 vCPU tasks and how the ALB spreads requests.
- **Autoscaling is too slow for a sudden surge.** New nodes arrived after about 6 minutes, almost all of it
  waiting for the alarm (a task starts in about 30 s). Meanwhile the one overloaded node served only 172
  rps, a third of its normal capacity, and 78% of requests timed out. Surges need headroom (a higher
  minimum or lower target) or early rejection (the queue's backpressure, Exp. 5).
- **Request-count scaling can be blind.** In a first attempt with a bigger step, clients timed out before
  their requests reached the ALB, the per-task count stayed under the target and nothing scaled for 10
  minutes. CPU or latency would not have that blind spot.
- **It overshoots and scales in slowly:** 8 tasks instead of 6, kept for 18 minutes after the load dropped.
  Slow scale-in is deliberate on AWS's side, but it is capacity paid for and not used.

*Limits:* one run per step; load from one laptop over the internet, which could not push 8 nodes much
harder; Part B was run once. Details: `experiments/07-scaling/RESULTS.md`.

---

## 5. Course concepts and trade-offs

| Concept | Where it shows up |
|---|---|
| **Consistency models** | Exp. 3: per-node counters (each node sees only its own traffic) vs one strongly consistent counter. The cache is eventually consistent with a time bound (TTL). |
| **CAP / availability vs consistency** | Exp. 4: fail open (available, limit broken) vs fail closed (limit held, requests refused). The cache, the coalescing lock and the queue all fail open. |
| **Coordination and mutual exclusion** | The coalescing lock is a lease with an owner check; the token bucket is one atomic Lua script. |
| **Asynchronous messaging and backpressure** | The overflow queue (Redis Streams, consumer group, per-node replies) and `503 queue_full` (Exp. 5). |
| **Tail latency** | The cache improves the median by over 30 times but barely changes p95 (Exp. 1); a big queue moves failures into the tail (Exp. 5). |
| **Fault tolerance** | Retries with jitter, circuit breaker, fallback model, 50 ms Redis budgets, graceful shutdown. |
| **Horizontal scaling** | Stateless nodes with shared state in Redis. Exp. 1 on AWS: a per-node cache loses hits as nodes are added (75% → 66%), the shared one does not (83%). Exp. 7 on ECS: 2 nodes do exactly twice the work of 1, Redis stays under 20% CPU at 8 nodes, and beyond 2 nodes uneven load, not shared state, limits throughput. |
| **Elasticity** | Exp. 7: ECS target tracking adds nodes about 6 minutes after a surge and removes them about 18 minutes after it ends; an overloaded node serves a third of its capacity in between, so reactive autoscaling needs headroom or backpressure in front of it. |

---

## 6. Limitations and future work

- Local numbers come from one machine and short runs. The AWS runs used Redis as one Fargate task (the
  ElastiCache option was not tested), small 0.25 vCPU gateways, mostly one run per setting (Exp. 3 had
  three), and load from a
  laptop over the internet, which also limited how hard we could push 8 nodes (Exp. 7).
- On AWS, scaling the Redis service to 0 took effect about 2 minutes late, so Exp. 4 measured recovery
  only locally.
- Autoscaling reacts in minutes (Exp. 7). A predictive or scheduled policy, or scaling on CPU or latency
  instead of request count, was not tried.
- Hit rates depend on how often prompts repeat; real traffic may repeat less than our Zipf mix.
- Budgets can be overspent by concurrent requests (bounded, see 3.3); an atomic reserve-and-settle
  script would bound it by the cost estimate instead.
- Retries are not paced, and fallback answers are not cached, so duplicate requests on other nodes
  wait out the coalescing timeout during a provider outage.
- Not built: a semantic cache (matching prompts that mean the same thing with different words),
  priority queues and streaming responses.

---

## 7. Team contributions

| Member | Built | Experiments |
|---|---|---|
| Preshit | Gateway core, config and shutdown, router, retries, circuit breaker, fallback | Exp. 6 |
| Dinesh | Shared Redis client and test helpers, shared cache, cache metrics and dashboard, request coalescing, cache key fix, Redis fail-fast fix (#44); first report draft | Exp. 1, 2; ran Exp. 3 to 5 on AWS |
| Saravjit | Rate limiter, budgets, overflow queue and pacer, queue and budget design | Exp. 3, 4, 5 |
| Kanad | AWS deployment: Terraform (VPC, ECR, ECS Fargate, ALB, internal NLB, Redis, autoscaling, CloudWatch), image publishing (cross-compiling Dockerfile, push script), the runbook and `deploy/aws.sh` used by every AWS experiment; Experiment 7 tooling and AWS runs | Exp. 7 |

We designed and built the system ourselves, with help from an AI coding assistant (Claude) for
parts of the code, tests and writing. We reviewed every change step by step, and changes went
in through pull requests with CI (`gofmt`, `go vet`, `go test -race`).

---

## Appendix: reproducing the results

```bash
docker compose up -d redis
experiments/01-caching/run.sh cache_on_ttl300 CACHE_TTL_SECONDS=300
experiments/02-coalescing/run.sh
REDIS_ADDR=localhost:6379 ./experiments/03-ratelimit/run.sh
REDIS_ADDR=localhost:6379 ./experiments/04-redis-failure/run.sh   # restarts the Redis it points at
REDIS_ADDR=localhost:6379 ./experiments/05-queueing/run.sh
./experiments/06-routing-failover/run.sh                          # no Redis needed
```

On AWS (`docs/aws.md`), after `terraform apply`: `experiments/aws/run-exp1-2.sh all` runs every
setting of Experiments 1 and 2, and `experiments/aws/run-exp3-4-5.sh all` runs Experiments 3, 4 and 5
(about 2.5 hours; charts with `python3 experiments/tools/charts.py 3 4 5 --aws`). Then
`terraform -chdir=deploy/terraform destroy`. For Experiment 7,
`experiments/07-scaling/run.sh all` changes the node count and autoscaling itself (about 80 minutes),
then `python3 experiments/07-scaling/analyze.py` prints the tables and draws the charts.
