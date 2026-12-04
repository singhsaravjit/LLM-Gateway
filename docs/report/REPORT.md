# LLM Request Gateway: Final Report

CS 6650 Building Scalable Distributed Systems · Fall 2026

Team: Dinesh Bachchani · Kanad Motiwale · Preshit Ravindra Pimple · Saravjit Singh

Repository: https://github.com/singhsaravjit/LLM-Gateway

> **Status: draft.** Sections marked *(owner to check)* were drafted from the code, PR descriptions
> and `experiments/*/RESULTS.md`; each owner should check and extend their own. All numbers are
> from local runs unless marked AWS; Experiments 1 and 2 also have AWS runs (Dec 1). Places still
> waiting for AWS numbers are marked **[AWS]**.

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

Main results so far (Experiments 1 and 2 on AWS, the others local):

| Feature | Result |
|---|---|
| Shared cache (Exp. 1, AWS) | 83% hit rate on 2 and 4 nodes, **69 to 71% lower cost per request**; a cache in each node's memory falls to 66% hits on 4 nodes |
| Request coalescing (Exp. 2, AWS) | 200 identical requests: **200 → 1 provider call** on 1, 2 and 4 nodes |
| Distributed rate limit (Exp. 3) | Per-node counters over-admit by **(N − 1) × 100%** (8 nodes: +697%); Redis holds the limit exactly for about 0.15 to 0.2 ms per request |
| Redis failure (Exp. 4) | Fail open keeps serving but lets through 5× the limit; fail closed holds the limit but rejects everything; both recover within 1 s |
| Overflow queue (Exp. 5) | A 5 s burst at 3× the provider limit: **79% → 100% success**; a queue cannot fix sustained overload |
| Routing and failover (Exp. 6) | **[AWS / to do]** |
| Horizontal scaling (Exp. 7) | **[AWS / to do]** |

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
(`cmd/gateway/main.go`):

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

### 3.1 Gateway core, routing and resilience (Preshit) *(owner to check)*

- **HTTP pipeline** (`cmd/gateway`): request IDs, API key and team headers, one structured JSON
  log line per request, and response headers `X-Cache`, `X-Model-Used`, `X-Cost-USD`.
- **Config and lifecycle** (#43): all core settings are read once and validated at startup, so a
  typo such as `PROVIDER_TIMEOUT_MS=3o000` stops the gateway with a clear error instead of
  silently using a default. Direct provider calls have a per-request timeout
  (`REQUEST_TIMEOUT_MS`). On SIGTERM (an ECS task being replaced) the gateway stops accepting
  requests and drains the ones in flight.
- **Router**: short prompts go to the cheap model, long ones to the strong model
  (`ROUTER_MAX_CHEAP_CHARS`).
- **Retries, circuit breaker, fallback** (#47): up to 3 attempts per model on 5xx, timeouts and
  connection errors, with exponential backoff and full jitter, never past the request deadline.
  A breaker per model opens after 5 consecutive failures, rejects calls for 10 s, then lets one
  probe through. If one model fails, the request falls back to the other. A fallback answer is
  charged at the model that answered and is not cached under the original model's key.
- Known limit: retries are not counted by the pacer, so one pacer token can become up to 6
  provider calls (3 attempts × 2 models).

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

### 3.3 Rate limiting, budgets and the overflow queue (Saravjit) *(owner to check)*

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
  `504 queue_timeout`.

### 3.4 Infrastructure, mock provider and observability (Kanad) *(owner to check)*

- **Mock LLM** (`cmd/mockllm`): configurable latency (800 ± 300 ms by default, the strong model
  2.5 times slower), provider rate limit with 429s, error rate, and token usage, so every load
  test costs $0.
- **Local stack** (`docker-compose.yml`): gateway, mock, Redis, Prometheus (discovers every
  gateway replica by DNS) and Grafana with provisioned dashboards.
- **Load tests**: Locust with a Zipf-like prompt mix (a few prompts repeat a lot, like real
  traffic), and an open-loop load generator for experiments that need a fixed arrival rate.
- **AWS** (#21, #22, #49): Terraform for the VPC, ECR, ECS Fargate gateways behind an ALB, the mock
  and Redis behind an internal NLB (Learner Lab blocks Cloud Map), ElastiCache as an option,
  autoscaling on ALB requests per task, and CloudWatch logs. `deploy/push-images.sh` builds and pushes
  the images; `deploy/aws.sh` resets Redis and lists each gateway's `/metrics` between experiment runs.
  Runs in Learner Lab for about $0.12 per hour with 2 gateways.

---

## 4. Experiments

**Method.** Each experiment changes one setting at a time against a baseline. Scripts, raw data
and a `RESULTS.md` per experiment are in `experiments/0N-*/`, so every number here can be
reproduced. Local runs use real gateway processes, a real Redis and the mock provider on one
machine; the AWS runs use the Terraform stack in `deploy/terraform` (ECS Fargate behind an ALB,
`docs/aws.md`). Experiments 1 and 2 have AWS runs; the others are local so far. **[AWS]**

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

### Experiment 3: Rate limiter accuracy across nodes (Saravjit) *(owner to check)*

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

### Experiment 4: Redis failure, fail open vs fail closed (Saravjit) *(owner to check)*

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

### Experiment 5: Queueing under provider rate limits (Saravjit) *(owner to check)*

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

### Experiment 6: Routing and failover (Preshit) **[to do]**

*Plan:* vary the share of requests sent to the cheap model and inject errors into the strong
model; measure cost per 1,000 requests, failover time and error rate with `FALLBACK_ENABLED` on
and off.

### Experiment 7: Horizontal scaling (Kanad) **[to do, AWS]**

*Plan:* raise the load step by step on ECS; measure maximum throughput and how long autoscaling
takes to add and remove nodes.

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
| **Horizontal scaling** | Stateless nodes with shared state in Redis. Exp. 1 on AWS: a per-node cache loses hits as nodes are added (75% → 66%), the shared one does not (83%). Exp. 7 on ECS. **[AWS]** |

---

## 6. Limitations and future work

- Local numbers come from one machine and short runs; the AWS runs will show network latency to
  ElastiCache and real autoscaling. **[AWS]**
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
| Dinesh | Shared Redis client and test helpers, shared cache, cache metrics and dashboard, request coalescing, cache key fix | Exp. 1, 2 |
| Saravjit | Rate limiter, budgets, overflow queue and pacer, queue and budget design | Exp. 3, 4, 5 |
| Kanad | Mock LLM, Compose stack, Prometheus and Grafana, load tests, Terraform and AWS | Exp. 7 |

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
REDIS_ADDR=localhost:6379 ./experiments/05-queueing/run.sh
```

On AWS (`docs/aws.md`), after `terraform apply`: `experiments/aws/run-exp1-2.sh all` runs every
setting of Experiments 1 and 2, then `terraform -chdir=deploy/terraform destroy`.
