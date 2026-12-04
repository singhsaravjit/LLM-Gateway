# Experiment 4 (stretch) — Redis failure: fail open vs fail closed

Owner: Saravjit · Issue #19 · Course concept: **CAP and partitions**, **failure models**
Status: **preliminary, local**, 1 run per case. First run Nov 25; re-run Nov 27
after #44 (go-redis retries off) to confirm finding 4's fix. Tables below are the
re-run; the first run is kept in `results/before-44/`.

## Question
When the shared rate-limit state (Redis) becomes unreachable, the limiter must
choose: **fail open** (keep serving, limits not enforced: available) or **fail
closed** (reject, limits never exceeded: consistent). What does each choice cost,
and how fast does the gateway recover?

## Setup (as run)
| | |
|---|---|
| Machine | one 4-vCPU Linux container; every process on localhost |
| Gateway | 2 `cmd/gateway` processes, round-robin; limiter `RATELIMIT_BACKEND=redis`, 50 ms per-call budget |
| Limit | one API key, 10 rps (600/min), burst 10 → **410 allowed** in 40 s |
| Load | **50 rps for 40 s** (2,000 requests), open loop |
| Isolation | only the limiter uses Redis: cache off, queue off, budgets in memory; mock provider 20 ± 5 ms |
| Faults | **down:** Redis process stopped at t = 10 s, restarted at t = 25 s (connections refused) |
| | **hang:** `CLIENT PAUSE 15000` at t = 10 s (Redis accepts but never answers until t = 25 s) |

Reproduce (local only; it restarts the Redis it points at):
`REDIS_ADDR=localhost:6379 ./experiments/04-redis-failure/run.sh`, then `python3 experiments/tools/charts.py 4`.

## Results
| Fault | Fail mode | Admitted (of 2,000) | Allowed by the limit | Let through during the 15 s fault | 503 | 429 | p99 | Max latency |
|---|---|---|---|---|---|---|---|---|
| down | **open** | 1,043 | 410 | **750 of 750** | 0 | 957 | 27 ms | 143 ms¹ |
| down | **closed** | 263 | 410 | 1 | **780** | 957 | 27 ms | 46 ms |
| hang | **open** | 1,019 | 410 | **750 of 750** | 0 | 981 | 77 ms | 81 ms |
| hang | **closed** | 268 | 410 | 1 | **753** | 979 | 31 ms | 55 ms |

¹ One request at t = 14.3 s; the next slowest took 64 ms, and p99 during the fault was 29 ms.

Per second, at the edges of the fault, first run (admitted / 429 / 503; the re-run matched within a few requests):

| t (s) | down · open | down · closed | hang · open | hang · closed |
|---|---|---|---|---|
| 9 (before) | 10 / 40 / 0 | 10 / 40 / 0 | 10 / 40 / 0 | 10 / 40 / 0 |
| 10 (fault starts) | 49 / 1 / 0 | 0 / 1 / 49 | 50 / 0 / 0 | 1 / 0 / 49 |
| 25 (Redis back) | 42 / 8 / 0 | 13 / 8 / 29 | 20 / 30 / 0 | 18 / 29 / 3 |
| 26 (after) | 10 / 40 / 0 | 10 / 40 / 0 | 10 / 40 / 0 | 10 / 40 / 0 |

![Timeline of each run](results/timeline.png)

## What it shows
1. **The CAP trade-off, in numbers.** Over a 15 s Redis outage:
   - **Fail open** stayed fully available and let through **all 750 requests**,
     **5× the 150 the limit allows** in that window. A client that was being
     limited to 10 rps got 50 rps.
   - **Fail closed** never exceeded the limit, but rejected **every** request with
     503, including the ~150 the client was entitled to. Over the whole run it
     admitted only 262 of the 410 allowed.
2. **Both modes react within one second and recover within one second.** The
   switch happened in the first second of the fault, and the second after Redis
   returned was back to exactly 10 admitted / 40 limited. No restart needed:
   the go-redis client reconnects on its own.
3. **A hung Redis is contained by the 50 ms deadline.** With `CLIENT PAUSE`
   (Redis accepts connections but never replies, the nastiest case) the worst
   request took 79 ms. Without the context deadlines from the shared client (#35)
   a call would block for go-redis's 3 s read timeout. Fail-open p99 rose from
   ~26 ms to 77 ms because each request spends up to the 50 ms budget before giving up.
4. **Found and fixed: a refused connection was not "fast".** In the first run,
   requests in the *down* case also waited ~50 ms (p99 77 ms) even though the
   connection was refused at once, because go-redis retried failed commands
   (default 3 retries with backoff) until the deadline. Dinesh turned retries off
   in the shared client (#44). Re-run on the same setup:

   | Down, fail open | p99 (whole run) | Max |
   |---|---|---|
   | Before #44 | 77 ms | 84 ms |
   | **After #44** | **27 ms** (same as with Redis healthy) | 143 ms (one outlier; next 64 ms) |

   A refused connection now fails at once. A *hung* Redis is unchanged (p99 77 ms)
   because there is nothing to refuse: each request still waits out the 50 ms
   budget. A circuit breaker that skips Redis briefly after repeated timeouts
   would fix that case too.

## AWS run (Dec 4, 2026)

Run with `experiments/aws/run-exp3-4-5.sh exp4`. Raw data and chart are in `results/aws/`.

| | |
|---|---|
| Gateway | 2 ECS Fargate tasks behind the ALB; limiter `RATELIMIT_BACKEND=redis` |
| Redis | an ECS service behind an internal NLB |
| Limit | one API key, 10 rps (600/min), burst 10 |
| Load | 50 rps for 180 s from a laptop, open loop (9,000 requests) |
| Fault | the Redis service scaled to 0 at t = 30 s and back to 1 at t = 90 s (the command times) |

**The outage did not happen when the command ran.** ECS stopped the Redis task on time
(about 40 s into the fail-closed run, and the NLB target was deregistered 10 s later), but
the gateways could still reach Redis until **t = 153 s**. The new Redis task only
started after the run ended. So the run shows about **26 s of outage at the end** and
**no recovery**. The `let_through_during_fault` and `recovered_s_after_up` columns in
`results/aws/summary.csv` use the planned 30 to 90 s window, so they don't describe
the outage. Use the table below instead. We did not find out why ECS took so long to
cut Redis off.

Per second, from the raw CSVs (admitted / 429 / 503):

| t (s) | fail open | fail closed |
|---|---|---|
| 0 to 152 (Redis up) | 10 / 40 / 0 | 10 / 40 / 0 (plus 8 single 503s between 77 and 130 s) |
| 153 | 44 / 6 / 0 | 10 / 40 / 0 |
| 154 | 50 / 0 / 0 | 6 / 25 / 19 |
| 155 to 179 (Redis gone) | 50 / 0 / 0 | 0 / 0 / 50 |

During the outage (t ≥ 154 s, 1,300 requests; the limit allows about 260):

| Mode | Admitted | 503 | 429 | p99 |
|---|---|---|---|---|
| open | **1,300 of 1,300** | 0 | 0 | 81 ms |
| closed | 6 | **1,269** | 25 | 80 ms |

What it confirms on AWS:
1. **The same trade-off as the local run.** Fail open let the key through at 5x its limit
   and stayed fully available. Fail closed held the limit by refusing everything, including
   the requests the key was entitled to.
2. **The switch takes one second** in both modes, like the local run.
3. **Latency stays low.** p99 during the outage was about 80 ms in both modes, against
   about 60 ms with Redis up. One fail-closed request took 5.06 s at t = 155.2 s, when
   Redis dropped. A local check shows a new Redis connection gives up after 51 ms with
   the limiter's 50 ms budget, so this one is not the Redis client waiting out its
   5 s dial timeout. We did not find the cause.
4. **The 8 single 503s before the outage** (fail closed, t = 77 to 130 s) line up with
   the time ECS was stopping the old task, so a few Redis calls already failed then.
   Fail open hid the same blips (its slowest request, 284 ms at t = 91 s, is in that window).

**Why we did not re-run it.** The local run already answers the question, with two
fault types and recovery within one second. A longer AWS run would mostly measure how
long ECS takes to stop and start a container, not the gateway. If someone re-runs it, use
a longer run (for example `EXP4_LEN=480 EXP4_UP_AT=210`) and find the outage window from the
data (the first 503s, or the jump in admitted requests), not from fixed seconds.

![AWS timeline](results/aws/timeline.png)

## Which mode should the gateway use?
It depends on what the limit protects:
- **Per-key rate limits → fail open (our default).** An outage of the limiter
  should not become an outage of the product; the provider's own limits and the
  queue's pacer still bound total traffic.
- **Budgets or hard cost caps → consider fail closed**, where overspending is worse
  than refusing requests. Both components expose the choice
  (`RATELIMIT_FAIL_MODE`, `BUDGET_FAIL_MODE`).

## Caveats
- Local and 1 run per case. Redis restart on localhost takes milliseconds; on AWS
  a failover of ElastiCache takes tens of seconds, which this doesn't model.
- On AWS, Redis can't be killed from the test; block the ElastiCache security group
  instead (closer to a network partition than a crash).

## Left to do
- [ ] 3 runs per case.
- [x] On AWS (Dec 4): the outage behavior is confirmed, but recovery was not measured (see "AWS run"). We decided not to re-run.
- [x] Re-measure the *down* case with go-redis retries off (#44): p99 77 → 27 ms.
- [ ] Optional: a short-circuit (breaker) for the *hang* case, then re-measure.
