# Community engagement (Piazza)

**Our post:** _add the Piazza link here after posting_

We posted our experiments report (`docs/report/EXPERIMENTS.pdf`) in the project folder on Piazza and
linked three other final projects that are most like ours. The text of the post is below.

---

**Title:** LLM Request Gateway: shared cache, distributed rate limits and failover (experiments report)

Hi everyone! Our team (Dinesh Bachchani, Kanad Motiwale, Preshit Ravindra Pimple, Saravjit Singh) built a
gateway that sits between applications and an LLM provider. Several stateless Go nodes run behind an ALB
on ECS Fargate and share state through Redis: a response cache with request coalescing, per-key rate
limits, team budgets, an overflow queue with a shared provider pacer, and cheap/strong model routing with
retries, a circuit breaker and fallback.

Experiments report (4 pages): attached. Code: https://github.com/singhsaravjit/LLM-Gateway

Main results:
- A shared Redis cache kept 83% hits on 2 and 4 nodes (71% lower cost); a per-node cache fell from 75% to 66%.
- 200 identical requests at once: 1 provider call with a Redis lease lock, on any number of nodes.
- Per-node rate limits gave a key 8× its limit on 8 nodes; one Redis counter was exact for about 1 ms per request.
- Fail open vs fail closed when Redis dies: 5× the limit vs every request refused.
- A queue turns a short burst into 100% success but cannot fix sustained overload.
- Fallback hid a 15 s model outage completely; a breaker without fallback made a partial failure worse.
- 2 nodes did exactly 2× the work of 1; ECS autoscaling took about 6 minutes to react to a surge.

**Three projects most like ours:**

1. **Cairn** (Ritik Pankaj Mahyavanshi, Kaustubh Suresh Gharat, Harshita Jogi) https://piazza.com/class/mtjky38bxxi60o/post/880
   - **Similar:** Both projects sit in front of LLM serving and are about caching. Both choose availability over consistency on the hot path: if the cache is stale or down, the request still works and only costs more. Cairn uses a shared Redis store as one of its baselines, and that shared Redis is our main design.
   - **Different:** Cairn is a sharded index of where prefix caches live, using consistent hashing and etcd for membership. We cache whole responses in one shared Redis and use Redis itself for coordination (a lease lock), with no separate membership service.
   - **What we learned:** Cairn measures how stale replicas get and how fast they recover after a crash or split. We measured hit rate and cost but not staleness. Next time we would measure how long a node keeps serving old entries after a change.

2. **Distributed MUD** (James Hicks, Timothy Fowler, Soham Bopardikar) https://piazza.com/class/mtjky38bxxi60o/post/882
   - **Similar:** Almost the same stack: stateless Go nodes on ECS behind a load balancer, Terraform and Redis. Both teams kill parts of the system under load and check what users see.
   - **Different:** Each area of their world has exactly one owner, agreed through etcd/Raft, so they pick consistency for ownership. Our only lock is a lease used to save money, so it can be "mostly right": if it fails, two provider calls go out instead of one, and no request fails.
   - **What we learned:** Their invariant checker counts every item after each failure and runs on its own. We checked our results by hand (for example "cache off must give 0 hits"). We would turn those checks into an automatic step at the end of every experiment.

3. **GeoJSON conversion service** (Anton Menchaca, Samuel Duddy, Ikwo Ndiomu)
   - **Similar:** Both projects deal with overload using a queue, admission control and 429s, and both test autoscaling on ECS Fargate. They also use heartbeat leases so a crashed worker's job is picked up again, close to our lease lock for coalescing.
   - **Different:** Their jobs vary hugely in size, so they work on scheduling (small jobs first, split pools). Our requests are all about the same size; our limit is the provider's rate limit, so we pace every node together under it.
   - **What we learned:** Their queue-backlog signal reacted 1 to 2 minutes before CPU. Our autoscaling used ALB requests per task. It took about 6 minutes to add nodes, mostly the alarm waiting for several one-minute data points, and 78% of requests failed in that time. In an earlier try, requests that never reached the ALB were not counted at all, so nothing scaled. A signal that grows when the system falls behind, like their backlog, is what we would try next.

---

How we chose the three: Cairn for LLM caching, the MUD for the same stack and failure testing, and the
GeoJSON service for queues, backpressure and autoscaling.
