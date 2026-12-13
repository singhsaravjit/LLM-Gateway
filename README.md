# LLM Request Gateway

**CS 6650 Building Scalable Distributed Systems, Fall 2026 · Final project**

Team: Dinesh Bachchani · Kanad Motiwale · Preshit Ravindra Pimple · Saravjit Singh

## Graded components (where to find each one)

| Component | Where |
|---|---|
| **1. Code** | This repository. Commit history, [34 pull requests](https://github.com/singhsaravjit/LLM-Gateway/pulls?q=is%3Apr) and [30 issues](https://github.com/singhsaravjit/LLM-Gateway/issues?q=is%3Aissue) show how it was built. Code map below. |
| **2. Project management** | [`docs/PROJECT_MANAGEMENT.md`](docs/PROJECT_MANAGEMENT.md): how we split the work, who did what, plan vs actual, design changes and problems we hit. [Milestones](https://github.com/singhsaravjit/LLM-Gateway/milestones?state=closed) |
| **3. Experiments report (PDF, 4 pages)** | [`docs/report/EXPERIMENTS.pdf`](docs/report/EXPERIMENTS.pdf) (source: [`EXPERIMENTS.md`](docs/report/EXPERIMENTS.md)). Experiment code, raw data and a write-up per experiment: [`experiments/`](experiments/). Full report with design details: [`docs/report/REPORT.md`](docs/report/REPORT.md) |
| **4. Community engagement** | [`docs/COMMUNITY.md`](docs/COMMUNITY.md): our Piazza post and the three projects we compared with |
| **5. Presentation slides (PDF)** | [`docs/presentation/slides.pdf`](docs/presentation/slides.pdf) (source: [`slides.html`](docs/presentation/slides.html)). Live demo scripts per member: [`docs/demo/`](docs/demo/) |

## What it is and why we built it

Applications that call large language models repeat a lot of work. The same question is asked again
and again, each call costs money, and every provider limits requests per second. When many app servers
call the provider directly, nobody coordinates: they pay twice for the same answer, go over the
provider's limit and get 429 errors, and no one can cap one team's spend.

This gateway sits between applications and the provider. It runs as several identical, **stateless
nodes behind a load balancer** (ECS Fargate and an ALB on AWS) and keeps all shared state in **Redis**:

- a **shared response cache** with **request coalescing**, so an answer is paid for once across the cluster,
- **distributed rate limiting** per API key that holds the limit exactly on any number of nodes,
- **per-team monthly budgets**,
- an **overflow queue** with a shared pacer that keeps all nodes together under the provider's limit,
- **cheap/strong model routing** with **retries, a circuit breaker and fallback**.

Every Redis call has a 50 ms budget and a chosen behavior when Redis is slow or down. We built it to
answer a distributed-systems question with measurements: which state must be shared for the cluster to
be correct, what does sharing cost, and what happens when the shared store fails?

```
client ──► ALB ──► gateway nodes (stateless, ECS autoscaled)
                    │ 1. rate limit per API key ──────┐
                    │ 2. route (cheap/strong), cache ─┼──► Redis: cache, counters,
                    │ 3. team budget check ───────────┤          budgets, locks, queue
                    │ 4. coalescing → pacer/queue ────┘
                    │      └─► provider client (retries, breaker, fallback) ─► LLM / mock
                    └──► /metrics ──► Prometheus ──► Grafana
```

## Results (details in the experiments report)

| Experiment | Result |
|---|---|
| 1. Shared cache (AWS) | 83% hits on 2 and 4 nodes, 71% lower cost; a per-node cache fell from 75% to 66% |
| 2. Request coalescing (AWS) | 200 identical requests: 200 → **1 provider call** on 1, 2 and 4 nodes |
| 3. Rate limiter (local and AWS) | Per-node counters: +698% on 8 nodes; shared Redis counter exact, about 1 ms per request on AWS |
| 4. Redis failure (local and AWS) | Fail open: 5× the limit; fail closed: every request refused; both switch within 1 s |
| 5. Overflow queue (local and AWS) | 5 s burst at 3× the limit: 79% → 100% success; no help under sustained overload |
| 6. Routing and failover (local) | All-cheap 94% cheaper; 15 s model outage with fallback: 0 failed requests |
| 7. Scaling (AWS) | 1 → 2 nodes: exactly 2× throughput; Redis under 20% CPU; autoscaling reacts in about 6 minutes |

## Quick start

**No Docker** (two terminals):
```bash
make run-mock      # mock LLM on :9000
make run-gateway   # gateway on :8080
make smoke         # first call X-Cache: MISS, second: HIT
```

**Full stack** (gateway, mock, Redis, Prometheus, Grafana):
```bash
make up            # Grafana :3000 (admin/admin), Prometheus :9090
make load          # Locust UI on :8089
make down
```

**AWS** (ECS Fargate + ALB, Terraform): see [docs/aws.md](docs/aws.md).

## Repo layout

| Path | What | Owner |
|---|---|---|
| `cmd/gateway` | HTTP gateway, request pipeline | Preshit |
| `cmd/mockllm` | Mock provider (latency, 429s, errors, tokens) | Kanad |
| `internal/api` | Shared request/response types (**the contract**) | all |
| `internal/router`, `internal/provider` | Model routing, provider client, retries, circuit breaker | Preshit |
| `internal/cache` | Shared cache, request coalescing, cache metrics | Dinesh |
| `internal/ratelimit`, `internal/budget`, `internal/queue` | Token bucket, spend counters, overflow queue | Saravjit |
| `internal/redisx` | Shared Redis client (deadlines on, retries off) and test helpers | Dinesh |
| `internal/metrics`, `deploy/`, `loadtest/` | Metrics, Terraform, Prometheus/Grafana, Locust | Kanad |
| `docs/api.md` | API, error codes, Redis key formats, log schema | all |
| `experiments/` | Scripts, raw data, charts and `RESULTS.md` for all 7 experiments | each owner |
| `docs/` | API, AWS runbook, design notes, report, slides, demo scripts, project management | all |

## Status

Finished (Dec 13, 2026). Every component has a Redis-backed version and an in-memory one (`*_BACKEND`),
all 30 issues are closed, and all seven experiments have results. How the plan below played out is in
[`docs/PROJECT_MANAGEMENT.md`](docs/PROJECT_MANAGEMENT.md).

## Plan (3.5 weeks, done by Sat Dec 12)

Tracked as [GitHub milestones](https://github.com/singhsaravjit/LLM-Gateway/milestones); every member owns 6 issues.

| Milestone | Dates | Goal |
|---|---|---|
| Week 1 · Foundations | Nov 18 to 24 | Contract in `docs/api.md` agreed, local stack running, first Redis-backed cache and limiter, mock calibrated |
| Week 2 · Distributed features + AWS | Nov 25 to Dec 1 | Coalescing, queue, budgets, retries/fallback, Terraform up; **all components integrated in Compose by Sun Nov 29** |
| Week 3 · Experiments | Dec 2 to 8 | First full AWS deploy (Dec 2), then all MVP experiments, stretch ones if time allows |
| Final · Report + demo | Dec 9 to 12 | Report draft Dec 10, demo rehearsal Dec 11, submit Dec 12 |

| Member | Week 1 | Week 2 | Week 3 | Final |
|---|---|---|---|---|
| Preshit | Gateway hardening, request middleware | Retries / circuit breaker / fallback, router + real provider | Exp. 6 | Report + demo section |
| Dinesh | Redis cache, shared Redis client | Coalescing, cache metrics + cost saved | Exp. 1, 2 | Report + demo section |
| Saravjit | Redis rate limiter, queue + budget design | Overflow queue, Redis budgets | Exp. 3, 5 (4) | Report + demo section |
| Kanad | Compose stack + dashboard, mock calibration | Terraform, image publishing + autoscaling | Exp. 7 | Report + demo section |

Thanksgiving (Nov 26) falls in Week 2, the heaviest week, so we planned to get ahead in Week 1. If time runs short, drop stretch items first.

**MVP:** exact-match cache, Redis rate limiting per key, rule-based router, mock LLM, ECS + Terraform, dashboards, Experiments 1, 3, 5, 7.
**Stretch:** semantic cache, monthly budgets with alerts, priority queues, streaming, Experiments 2, 4, 6.

See [CONTRIBUTING.md](CONTRIBUTING.md) for the branch/PR workflow.
