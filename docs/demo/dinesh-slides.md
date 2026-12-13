# Slides: shared cache and request coalescing

Owner: Dinesh · Issue #16 · 3 slides that go with the live demo in [dinesh-demo.md](dinesh-demo.md).
All numbers are from Experiments 1 and 2 on AWS (ECS Fargate, Dec 1); details in
`experiments/01-caching/RESULTS.md`, `experiments/02-coalescing/RESULTS.md` and section 3.2 of
`docs/report/REPORT.md`.

---

## Slide 1: One Redis cache for every gateway node (Experiment 1)

- Key: `cache:<sha256(model, messages, max_tokens)>`, TTL 300 s. An answer paid for through node A is a hit on node B.
- If Redis is slow or down, the lookup gives up after 50 ms and the request goes to the provider: **the cache never fails a request**.
- **83% hits** on 2 and 4 nodes (Locust, 20 users, 1,000 prompts with a Zipf-like skew).
- **71% lower cost**: $0.308 → $0.090 per 1,000 requests.
- **Shared vs per-node:** a cache in each node's memory fell from 75% to **66%** hits on 4 nodes; the shared cache stayed at **83%**.
- TTL 30 s instead of 300 s: 68.5% hits. TTL trades freshness for cost.

| Run (AWS) | Nodes | Hit rate | Cost per 1,000 requests |
|---|---|---|---|
| Cache off | 2 | n/a | $0.308 |
| Shared Redis, TTL 300 s | 2 | 83.2% | $0.090 |
| Per-node memory, TTL 300 s | 2 | 74.9% | $0.122 |
| Shared Redis, TTL 30 s | 2 | 68.5% | $0.142 |
| Shared Redis, TTL 300 s | 4 | 82.6% | $0.095 |
| Per-node memory, TTL 300 s | 4 | 66.1% | $0.159 |

Speaker notes:
- Point at the last two rows: a per-node cache has to see each prompt once per node, so it gets worse as you scale out. The shared one does not.
- p95 stays above 1 s even with the cache, because the slowest requests are the misses. The cache helps the median far more than the tail.

---

## Slide 2: 200 identical requests, one provider call (Experiment 2)

1. **Group on each node:** identical requests in flight share one call (Go `singleflight`).
2. **Lock across nodes:** one node takes `lock:<key>` in Redis (`SET NX PX`) and calls the provider; the others poll the cache every 50 ms.
3. **Never fail a request:** if the lock holder dies or Redis is down, waiters call the provider themselves after 5 s.

Provider calls for a burst of 200 identical requests on a cold key, on AWS:

| Coalescing | 1 node | 2 nodes | 4 nodes |
|---|---|---|---|
| off | 195 | 200 | 200 |
| local | 1 | 2 | 4 |
| **redis** | **1** | **1** | **1** |

With coalescing off, the burst was more than the provider allows per second, so it waited in the overflow queue: **slowest 13 s** on 1 node. With coalescing it was one call, **about 1 s**.

Speaker notes:
- Requests that waited come back with `X-Cache: COALESCED` and cost $0.
- The lock is a lease: it expires after the request timeout plus 1 s, so a crashed node cannot block a key. It is released with a compare-and-delete Lua script, so a slow node cannot delete another node's lock.
- "local" is the middle row: one call per node, so it still grows with node count.

---

## Slide 3: What we learned

- **Share state to scale out.** A per-node cache lost hits as nodes were added (75% → 66%); the shared cache stayed at 83%.
- **TTL is freshness vs cost.** 300 s: 83% hits. 30 s: 68.5% hits, but answers are at most 30 s old.
- **Optional features fail open.** The cache, the lock and the Redis client all give up fast (50 ms budgets, go-redis retries off, #44), so a Redis outage costs savings, not requests.
- **Coordination needs a lease.** A lock with a timeout and an owner check: one node works, the rest wait, and a crash blocks no one.

Course concepts: eventual consistency with a time bound (TTL), distributed mutual exclusion with a lease, availability over consistency for optional features, tail latency.

Speaker notes:
- Close with the one-line takeaway: in a cluster of stateless nodes, anything a node knows only locally is wrong for the cluster, so shared state goes in Redis and every Redis call needs a time limit and a fallback.
