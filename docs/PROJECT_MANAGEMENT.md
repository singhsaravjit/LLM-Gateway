# Project management: from proposal to final system

How we went from the HW9 proposal (Nov 23) to the final system (Dec 13): how we split the work,
how we tracked it, what changed along the way, and the problems we hit.

Everything here can be checked on GitHub:
[milestones](https://github.com/singhsaravjit/LLM-Gateway/milestones?state=closed),
[issues](https://github.com/singhsaravjit/LLM-Gateway/issues?q=is%3Aissue),
[pull requests](https://github.com/singhsaravjit/LLM-Gateway/pulls?q=is%3Apr) and the
[commit history](https://github.com/singhsaravjit/LLM-Gateway/commits/main).

## 1. How we broke the problem down

1. **Contract first.** Before anyone built a component, we agreed on the request/response types
   (`internal/api`), the error codes, the Redis key formats and the log schema (`docs/api.md`, issue #1).
   Every key has an owner, so two components never write the same key.
2. **One interface per component, with an in-memory version first.** The initial scaffold (Nov 18)
   ran end to end with in-memory implementations of every interface (`cache.Cache`, `ratelimit.Limiter`,
   `budget.Tracker`, `queue.Queue`, `provider.Provider`). Each owner then replaced their in-memory
   version with the distributed Redis version behind the same interface, so all four of us could work
   in parallel without waiting on each other.
3. **One owner per component, plus shared pieces.** Each member owned one area end to end (code,
   tests, metrics, experiments, report section and demo segment). Integration, the AWS run-through, the
   final report and the demo were shared issues.
4. **Experiments planned with the design.** Each component had an experiment that tests its main
   trade-off (`experiments/README.md`), so we built the metrics and the switches (`CACHE_ENABLED`,
   `RATELIMIT_BACKEND`, `CACHE_COALESCE`, ...) that the experiments needed as part of each feature.

| Member | Component | Experiments |
|---|---|---|
| Preshit | Gateway core, config and shutdown, middleware, router, real-provider adapter, retries, circuit breaker, fallback | Exp. 6 |
| Dinesh | Shared Redis client and test helpers, shared cache, cache metrics and dashboard, request coalescing | Exp. 1, 2 (and ran 3 to 5 on AWS) |
| Saravjit | Rate limiter, budgets, overflow queue and shared pacer; repo owner | Exp. 3, 4, 5 |
| Kanad | Mock provider, Compose stack, Prometheus and Grafana, Terraform for AWS, autoscaling | Exp. 7 |

## 2. How we tracked the work

- **4 milestones, 30 issues.** Each member owned about 6 issues, labelled by component and week.
  All 30 are closed.
- **Every change through a pull request with CI** (`gofmt`, `go vet`, `go test -race`, Docker build):
  34 merged PRs. PR descriptions record what changed, how it was tested and the numbers it produced.
- **Two 30-minute calls a week** (Monday and Thursday) for progress and blockers, plus Microsoft Teams
  chat for day-to-day questions (reply within 12 hours, PR reviews within 24). Scope was cut (stretch items first) instead of moving deadlines.
- **Design notes for the parts that needed agreement:** `docs/design/queue-and-budgets.md` and
  `docs/design/cache-coalescing.md`.

| Milestone | Planned | Issues | What actually happened |
|---|---|---|---|
| Week 1 · Foundations | Nov 18 to 24 | 14 | Contract, Compose stack, Redis rate limiter (#32), shared Redis client and test helpers (#35, #36), Redis cache (#37, #38), queue and budget design (#34) |
| Week 2 · Distributed features + AWS | Nov 25 to Dec 1 | 10 | Budgets (#39), overflow queue (#40), coalescing (#41), gateway hardening (#43), retries, breaker and fallback (#47), Terraform on AWS (#49, two days early) |
| Week 3 · Experiments | Dec 2 to 8 | 5 | Exp. 1 to 5 locally and on AWS (#46, #48, #50, #54, #55), router and real provider (#56), Exp. 6 (#57) |
| Final · Report + demo | Dec 9 to 12 | 6 | Middleware (#58), Exp. 7 (#60), report and demo docs (#53, #59, #62, #63, #64); finished Dec 13, one day after the plan |

Merged PRs per member: Dinesh 13, Saravjit 10, Preshit 6, Kanad 3 (Kanad's AWS and Exp. 7 PRs were
large, with about 20 commits on their branches).

## 3. How the design changed from the proposal

| Proposal (HW9) | Final | Why |
|---|---|---|
| Queue on SQS or Redis Streams | Redis Streams with a consumer group and per-node reply streams (#34, #40) | One less service, and the reply has to reach the node holding the client connection |
| ElastiCache for Redis | Redis as one ECS task behind an internal NLB (ElastiCache kept as an option) | Learner Lab limits; also lets Exp. 4 stop Redis on purpose |
| Service discovery for the mock and Redis | Internal NLB with a fixed DNS name | Learner Lab blocks Cloud Map |
| Cache only | Cache plus request coalescing with a Redis lease lock (#41) | Exp. 1 showed the cache does nothing for a burst on a cold key |
| Queue needs Redis | Local in-process queue when Redis is down (#51) | The Exp. 2 AWS run showed 5 provider 429s reaching clients while Redis was briefly unreachable |
| go-redis defaults | Context deadlines on, retries off (#35, #44) | Without them a slow or down Redis held requests for 3 s or 50 ms |
| Stretch: Exp. 2, 4, 6, budgets with alerts | All done | The MVP was ready by the end of week 2, which left time for them |
| Stretch: semantic cache, priority queues, streaming | Not built | Cut first, as planned, to protect the experiments |

## 4. Problems we hit and how we handled them

| Problem | How we found it | What we did |
|---|---|---|
| go-redis ignored request deadlines on reads, so a hung Redis could block a request for 3 s | Fault-proxy tests in `redistest` (#36) | `ContextTimeoutEnabled` in the shared client for every component (#35) |
| A down Redis still cost every request about 50 ms | Exp. 4, first run (Saravjit) | Retries off by default in the shared client (#44): p99 77 ms → 27 ms |
| A reply cut short at a small `max_tokens` could be served to a request that allowed more | Code review of the cache key | `max_tokens` added to the key (#45) |
| Coalescing, the queue and the gateway hardening all changed the request handler in the same week | Merge conflicts on #41 | Agreed one handler order (route before cache, since the model is in the key), rebased twice, kept both sets of tests |
| Provider 429s reached clients when the queue's Redis was briefly unreachable | 5 × 429 in the 1-node Exp. 2 burst on AWS (#50) | Reproduced locally, then a local fallback queue and pacer (#51) |
| An experiment script did not stop old gateways, so runs measured the wrong setting | Results that did not change between settings | Fixed the script (process list in bash arrays) and re-ran everything |
| The burst tool used one API key and hit our own rate limiter | 429s in the first coalescing demo | One key per simulated user |
| Learner Lab: credentials expire after about 4 hours, no IAM role creation | First AWS deploy | Use `LabRole`; one script per experiment group that resets Redis and counters, so a run can restart after new credentials |
| Scaling Redis to 0 on ECS took effect about 2 minutes late | Exp. 4 on AWS | Measured the real outage window from the data, kept recovery from the local run, documented it (#55) |
| Autoscaling on request count did not react when clients timed out before reaching the ALB | Exp. 7, first attempt | Smaller load step; noted that CPU or latency would not have this blind spot |
| A circuit breaker without fallback turned 50% errors into 88% | Exp. 6 | Fallback on by default; documented the trade-off |

## 5. What we would do differently

- **Deploy to AWS in week 1, not week 2.** The AWS runs found things local runs could not (ECS timing,
  the autoscaling blind spot, the 1 ms Redis round trip), and they took longer than planned because of
  Learner Lab credential limits.
- **Agree on the request handler's order earlier.** Most merge conflicts came from three features changing
  the same function in the same week.
- **Record more per run** (per-task request counts in Exp. 7, repeats for bursts) so every surprising
  result can be explained from data instead of re-running.
