# Experiment 2: Request coalescing (local)

Owner: Dinesh · Issues #13, #15 · Run on Nov 26, 2026 on my laptop (Apple Silicon), on main
with the overflow queue (#40) and budgets (#39), plus coalescing (#13).

The baseline (no coalescing) was first run on Nov 22 (`results/baseline_no_coalescing_n*.json`).
This run adds coalescing (#13) and a second gateway node. Design notes:
`docs/design/cache-coalescing.md`.

## Question

When many identical requests arrive at the same moment and the answer is not cached
yet, how many of them reach the provider? How much does each coalescing mode cut that,
and what does it cost in latency?

## Setup

- Gateway built from the coalescing branch, Redis 7 in Docker, mock LLM with
  800 ms ± 300 ms latency. Rate limits set very high in the gateway and the mock, so
  every request is a cache result, not a 429.
- The overflow queue is on with its defaults (`PROVIDER_RPS=45`, shared by all nodes,
  8 workers per node), so provider calls above 45 per second wait in the queue.
- `burst.py` sends N identical requests at the same instant (threads wait on a barrier),
  with a new prompt each time so the key starts cold. With 2 nodes the requests are split
  round robin across both gateways.
- Coalescing modes (`CACHE_COALESCE`): `off`, `local` (singleflight inside each node),
  `redis` (singleflight plus a `lock:<key>` in Redis, so one node in the cluster calls
  the provider and the others poll the cache every 50 ms).

Reproduce (needs Redis: `docker compose up -d redis`):

```bash
experiments/02-coalescing/run.sh
```

## Results

Provider calls per burst (ideal is 1):

| Mode | Nodes | N = 10 | N = 50 | N = 200 |
|---|---|---|---|---|
| off | 1 | 10 | 50 | 200 |
| local | 1 | **1** | **1** | **1** |
| redis | 1 | **1** | **1** | **1** |
| off | 2 | 10 | 50 | 200 |
| local | 2 | 2 | 2 | 2 |
| redis | 2 | **1** | **1** | **1** |

Burst latency, p50 (min to max):

| Mode | Nodes | N = 10 | N = 50 | N = 200 |
|---|---|---|---|---|
| off | 1 | 797 ms (635 to 1,089) | 804 ms (565 to 1,191) | **5,570 ms (583 to 15,476)** |
| local | 1 | 1,095 ms (1,094 to 1,095) | 1,122 ms (1,121 to 1,123) | 602 ms (594 to 608) |
| redis | 1 | 676 ms (675 to 677) | 852 ms (851 to 854) | 997 ms (980 to 1,004) |
| off | 2 | 856 ms (631 to 1,094) | 811 ms (540 to 1,183) | **3,320 ms (555 to 8,401)** |
| local | 2 | 877 ms (781 to 974) | 1,087 ms (1,080 to 1,093) | 714 ms (587 to 839) |
| redis | 2 | 620 ms (616 to 624) | 704 ms (684 to 723) | 575 ms (554 to 607) |

All requests returned 200 in every run. Requests that waited are marked
`X-Cache: COALESCED` and paid $0. Raw output in `results/`.

## What I learned

- **Without coalescing, one answer costs N provider calls.** Every request in the burst
  missed the cache, because the answer did not exist yet. 200 identical requests meant
  200 calls and 200 slots of the provider's rate limit.
- **`local` fixes it on one node, but not across nodes.** On 1 node every burst became
  1 call. On 2 nodes it became 2 calls, one per node. With the 4 to 8 nodes we plan on
  AWS, that is still 4 to 8 calls per burst.
- **`redis` gives 1 call for the whole cluster.** On 2 nodes, the node that got the lock
  called the provider, and the other node waited for the answer in Redis.
- **Without coalescing, big bursts also wait in the queue.** 200 calls is more than the
  provider allows per second (45), so the overflow queue held the extra calls. The
  burst p50 went to 5.6 s and the slowest request took 15.5 s on 1 node. With
  coalescing the same burst is 1 call, never queues, and finishes in about 0.6 to 1 s.
  The two features work together: coalescing removes duplicate calls, and the queue
  handles the rest.
- **Waiting costs about one provider call, not more.** With coalescing, all requests in
  a burst finish at almost the same time (the min-to-max spread is a few ms to about
  250 ms), because they all wait for the same call. The p50 is about one provider call
  (575 to 1,122 ms, since the mock latency is random). On 2 nodes with `redis`, waiters on the other node
  pay up to one extra poll interval (50 ms) on top of that.
- **Redis traffic stays small.** Each node sends at most one lock attempt per key, then
  one cache read per 50 ms while it waits. A burst of 200 on 2 nodes meant about 2 lock
  calls, not 200.

## AWS results (Dec 1, 2026)

Same bursts on the AWS stack (`docs/aws.md`): gateways on ECS Fargate behind the ALB, Redis
and the mock as ECS tasks, default settings (queue on, provider limit 50 rps, pacer 45 rps).
`burst.py` on my laptop sent every burst to the ALB, which spread it across the nodes. Redis was
emptied and the gateways restarted before every setting. Reproduce:
`experiments/aws/run-exp1-2.sh exp2`.

Provider calls per burst (ideal is 1):

| Mode | 1 node: N = 10 / 50 / 200 | 2 nodes: N = 10 / 50 / 200 | 4 nodes: N = 10 / 50 / 200 |
|---|---|---|---|
| off | 10 / 50 / 195 | 10 / 50 / 200 | 10 / 50 / 200 |
| local | **1 / 1 / 1** | 2 / 2 / 2 | 4 / 4 / 4 |
| redis | **1 / 1 / 1** | **1 / 1 / 1** | **1 / 1 / 1** |

Latency for N = 200, p50 and slowest:

| Mode | 1 node | 2 nodes | 4 nodes |
|---|---|---|---|
| off | 3,079 ms, 13,213 ms | 2,994 ms, 7,832 ms | 2,324 ms, 4,941 ms |
| local | 820 ms, 856 ms | 774 ms, 918 ms | 927 ms, 1,191 ms |
| redis | 1,109 ms, 1,117 ms | 1,223 ms, 1,238 ms | 802 ms, 819 ms |

Every request returned 200, except 5 of the 200 in the 1-node `off` burst, which got 429 from
the provider (below).

### What AWS adds

- **`redis` gives one provider call for the cluster at every size.** On 4 nodes, 200 identical
  requests made 1 provider call. `local` made one call per node (4), which is the gap the Redis
  lock closes; with the 4 to 8 nodes we would run in production, that gap grows with the cluster.
- **Waiting costs about one provider call.** With coalescing, every request in a 200-request burst
  finished within a few tens of ms of the others, at about one provider call's latency (0.8 to
  1.2 s, since the mock's latency is random).
- **Without coalescing, the burst waits in the overflow queue.** 200 calls is more than the
  provider allows per second, so most of them queued: p50 about 3 s, slowest 13 s on 1 node. More
  nodes drained it faster (slowest 7.8 s on 2 nodes, 4.9 s on 4). Each node runs 8 queue workers
  and each call takes about 0.8 s, so 1 node drains about 10 calls per second, 2 nodes about 20
  and 4 nodes about 40, close to the shared 45 rps pacer. With few nodes the workers, not the
  provider limit, set how fast a burst drains.
- **5 requests got a 429 in the 1-node `off` burst.** The pacer (45 rps, burst 45) and the mock's
  limit (50 per second) are close, and a burst of 200 at one instant is the worst case for both;
  a few calls likely landed in the same second as earlier ones and were refused by the mock. With
  coalescing on there is one call, so it cannot happen. Worth a look with Saravjit (Exp. 5).

## Failure cases (covered by tests in `internal/cache/coalesce_test.go`)

- **Lock holder dies:** waiters poll until `CACHE_COALESCE_WAIT_MS` (default 5 s), then
  call the provider themselves and count `cache_coalesce_fallback_total`. The dead lock
  expires after `REQUEST_TIMEOUT_MS` + 1 s.
- **Redis down:** the lock is skipped (counted in `cache_errors_total{op="lock"}`) and
  local coalescing still applies.
- **Provider error:** all waiters get the same error, and the provider is called once.
- **A waiter's client disconnects:** only that request stops; the shared call continues
  for the others.

## Limits of these numbers

- One laptop, two nodes, one burst per setting. The provider latency is random
  (800 ± 300 ms), so the p50 values move by a few hundred ms from run to run. Provider
  call counts are exact and did not vary.
- Bursts arrive at exactly the same instant. In real traffic, identical requests arrive
  spread out over the provider latency. Coalescing still applies to everything that
  arrives while the first call is in flight.

## Still to do

- Kill the lock holder mid-call on AWS and measure the fallback latency (covered by unit tests
  so far).
- Steady load (Locust, Zipf prompts, short TTL) with coalescing `off` vs `redis`, to see how often
  stampedes happen when popular entries expire.
