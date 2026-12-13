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

**Projects most like ours:**

1. _[Project name and link]_: **Similar:** _..._ **Different:** _..._ **What we learned:** _..._
2. _[Project name and link]_: **Similar:** _..._ **Different:** _..._ **What we learned:** _..._
3. _[Project name and link]_: **Similar:** _..._ **Different:** _..._ **What we learned:** _..._

---

How we chose the three: projects with shared state across stateless nodes (a distributed cache, rate
limiter or session store), a queue or backpressure under load, or failover experiments on AWS.
