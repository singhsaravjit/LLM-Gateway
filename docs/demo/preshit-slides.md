# Slides: gateway core, routing and resilience

Owner: Preshit · Issue #12 · 3 slides that go with the live demo in [preshit-demo.md](preshit-demo.md).
All numbers are from Experiment 6 (local, Dec 4) and the Groq check (Dec 12); details in
`experiments/06-routing-failover/RESULTS.md` and section 3.1 of `docs/report/REPORT.md`.

Image paths are relative to this file.

---

## Slide 1: The gateway pipeline and how it handles a failing model

- One fixed path per request: request ID, auth, rate limit, **route**, cache, budget, coalescing, pacer or queue, then the **resilient provider client**.
- **Routing:** an explicit `model` field wins; otherwise short prompts go to cheap (`ROUTER_MAX_CHEAP_CHARS`) or a fixed share goes to cheap (`ROUTER_CHEAP_SHARE`).
- **Retries:** 3 attempts per model with jittered backoff, only for 5xx, timeouts and connection errors; a 429 is passed back, not retried.
- **Breaker per model:** opens after 5 failures in a row, stays open 10 s, then lets one probe through. **Fallback** sends the request to the other model, and `X-Model-Used` says which model answered.
- Works against any OpenAI-compatible API: checked on Groq, where `X-Cost-USD` matched the token counts times the price exactly.

Chart: `../../experiments/06-routing-failover/results/routing_cost.png`

![Cost vs cheap-model share](../../experiments/06-routing-failover/results/routing_cost.png)

Speaker notes:
- Walk the path left to right; the last box is the part I own in most detail, so spend the time there.
- The chart is what routing buys: cost falls almost in line with the share sent to cheap, from $1.51 to $0.09 per 1,000 requests.
- Mention the Groq check in one sentence: same code, real provider, costs verified by hand.

---

## Slide 2: Experiment 6 results: cost and failover

- **Routing:** all cheap costs **94% less** than all strong ($0.09 vs $1.51 per 1,000 requests); the median gets faster, but p99 stays at strong's latency until no traffic goes to strong.
- **Strong down for 15 s, fallback on:** **0 of 300** requests failed; traffic moved to cheap in **3.2 s**.
- **Same outage, fallback off:** 300 of 300 failed, plus **229 more errors** after strong had already recovered.
- **Recovery takes about 11 s either way:** it is set by the breaker's 10 s open period, not by the provider.

Chart: `../../experiments/06-routing-failover/results/timeline.png`

![Failover timeline](../../experiments/06-routing-failover/results/timeline.png)

Speaker notes:
- Left half is fallback on: the blue line (strong) drops and the green line (cheap) takes over with no gap; the dark strip is the breaker open.
- Right half is fallback off: the same breaker turns the outage into 502s and keeps rejecting for about 11 s after strong is back.
- Failover takes 3 s, not instantly, because each failed strong call takes a full strong latency to come back.

---

## Slide 3: Key takeaway and what I would do next

- **A breaker needs a fallback.** At 50% strong errors, the breaker alone gave **88% errors** (retries alone would fail about 12.5%); with fallback, **0 errors** and 75% lower cost per answer.
- **Retries hide sporadic errors but cost tail latency:** at 10% errors, 0 client errors, but p99 doubled (2.7 s to 5.5 s).
- **Known gaps:** retries skip the pacer (up to 6 provider calls per request); panic recovery does not cover the coalescer or queue goroutines; breakers are per node.
- **Next:** rerun on ECS with several nodes, run with the queue on to measure retries above the pacer, and sweep `BREAKER_OPEN_MS` to trade recovery time against probing a dead provider.

Chart: `../../experiments/06-routing-failover/results/failover.png`

![Errors, p99 and cost vs injected strong errors](../../experiments/06-routing-failover/results/failover.png)

Speaker notes:
- Left panel is the takeaway: without fallback, errors jump to 88% at 50% injected errors; with fallback, the line stays at zero.
- Middle and right panels are the price and the bonus: a longer tail, but a cheaper answer, because fallbacks are billed as cheap.
- All Experiment 6 runs were local on one node, so the multi-node rerun is the first thing I would do.
