# Experiment 6 (stretch) — Routing cost savings and failover under injected errors

Owner: Preshit · Issue #11 · Course concept: **fault tolerance** (retries, circuit breakers, graceful degradation)
Status: **preliminary, local** (Dec 4). 6a: 3 repeats; 6b: 1 run per case.

## Question
Two trade-offs of having a cheap and a strong model behind one gateway:

- **6a, routing:** how much does sending a share of traffic to the cheap model save, and what does it do to latency?
- **6b, failover:** when the strong model starts failing, how much do retries, the circuit breaker and
  fallback to cheap hide from clients, how fast does traffic move to cheap and back, and what does that cost?
  Fallback trades answer quality (a cheap answer instead of a strong one) for availability.

## Setup (as run)
| | |
|---|---|
| Machine | one Windows 11 laptop (8 logical CPUs); every process on localhost |
| Provider | mock LLM, **no rate limit**; cheap **800 ± 300 ms**, strong **2.5× slower (2.0 ± 0.75 s)**; 50–250 completion tokens per answer (random, same for both models) |
| Prices | mock table (`internal/provider/provider.go`): cheap $0.00015 / $0.0006, strong $0.0025 / $0.01 per 1K in / out tokens, the same ratio as gpt-4o-mini vs gpt-4o (≈ 16.7×) |
| Gateway | 1 `cmd/gateway` process, no Redis (in-memory limiter and budget), **cache off**, **queue off**, per-key limit out of the way |
| Resilience | defaults: 3 attempts per model, backoff 100 ms base (full jitter, max 2 s), breaker opens after **5 consecutive failures** for **10 s**, then 1 half-open probe |
| Load | open loop (`experiments/tools/loadgen`) at **20 rps**, 50 API keys, client timeout 60 s. Prompts `req-0`, `req-1`, … so every run sends the same request mix |
| 6a | `ROUTER_CHEAP_SHARE` = 0, 0.25, 0.5, 0.75, 1; 10 s per run (200 requests); **3 repeats** |
| 6b sweep | `ROUTER_CHEAP_SHARE=0` (all to strong); mock `STRONG_ERROR_RATE` = 0, 0.1, 0.5, 1 (500s, cheap never fails); `FALLBACK_ENABLED` true / false; 30 s per run (600 requests, so the 10 s breaker cycles a few times) |
| 6b timeline | all to strong; strong healthy, then **down from t = 10 s to t = 25 s** (`STRONG_DOWN_AT` / `STRONG_UP_AT`, every strong call returns 500), then healthy; 45 s run; fallback on / off; strong breaker state sampled every 200 ms |

The mock decides on arrival whether a call fails, then still waits its normal latency, so a failed
strong call costs ~2 s before the gateway sees the 500 (a slow failure, not a refused connection).

Reproduce: `./experiments/06-routing-failover/run.sh` (no Redis needed, ~10 min; `PARTS=cost|failover|timeline` runs one part),
then `python3 experiments/tools/charts.py 6`. Raw per-request CSVs (with the model that answered and its cost) are in `results/raw/`.

## Results — 6a: cost vs cheap share
Mean of 3 repeats (range of cost in brackets); every request succeeded.

| `ROUTER_CHEAP_SHARE` | Actually to cheap | Cost per 1,000 requests | Saving vs all strong | p50 | p95 | p99 |
|---|---|---|---|---|---|---|
| 0 | 0% | **$1.51** (1.50–1.54) | – | 2.03 s | 2.67 s | 2.73 s |
| 0.25 | 26% | $1.16 (1.12–1.21) | 23% | 1.73 s | 2.65 s | 2.72 s |
| 0.5 | 53% | $0.76 (0.70–0.81) | 50% | 1.06 s | 2.55 s | 2.70 s |
| 0.75 | 71% | $0.49 (0.48–0.51) | 68% | 0.94 s | 2.50 s | 2.71 s |
| 1 | 100% | **$0.09** (0.086–0.090) | **94%** | 0.83 s | 1.07 s | 1.09 s |

![Cost vs cheap share](results/routing_cost.png)
![Latency vs cheap share](results/routing_latency.png)

## Results — 6b: injected strong errors, fallback on vs off
All traffic routed to strong, 600 requests per run. Retries, fallbacks and breaker opens are the gateway's
counters (`provider_retries_total`, `provider_fallbacks_total`, `breaker_opens_total`).

| Strong errors | Fallback | Client errors (502) | Served by cheap | Retries | Breaker opens | p50 | p99 | Cost per 1,000 answers |
|---|---|---|---|---|---|---|---|---|
| 0% | on | 0 | 0 | 0 | 0 | 2.01 s | 2.7 s | $1.47 |
| | off | 0 | – | 0 | 0 | 1.97 s | 2.7 s | $1.51 |
| 10% | on | **0** | 0 | 61 | 0 | 2.04 s | **5.5 s** | $1.47 |
| | off | 3 (0.5%) | – | 55 | 0 | 2.13 s | 4.7 s | $1.49 |
| 50% | on | **0** | 476 (79%) | 57 | 2 | 0.93 s | 5.4 s | **$0.37** |
| | off | **526 (87.7%)** | – | 30 | 2 | 2.30 s | 4.7 s | $1.51 |
| 100% | on | **0** | 600 (100%) | 4 | 3 | 0.84 s | 3.6 s | $0.09 |
| | off | 600 (100%) | – | 4 | 3 | – | – | – |

p50 / p99 are over successful requests. A fallback answer is charged at cheap's price.

![Failover sweep](results/failover.png)

## Results — 6b: failover time (strong down from t = 10 s to 25 s)
Times are from the outage start (or from strong coming back), measured on the client's clock
(send time + latency). The mock's clock and loadgen's differ by ~0.14 s; the window is shifted to match.

| | Fallback on | Fallback off |
|---|---|---|
| Requests sent during the 15 s outage | 300 | 300 |
| … that failed | **0** | **300** |
| … that succeeded but took > 3 s (caught mid-retry) | 25 (max 5.7 s) | – |
| First client error after outage start | – | 2.8 s |
| Strong breaker opens after outage start | 2.9 s | 3.3 s |
| **Failover time**: first answer via cheap after outage start | **3.2 s** | – |
| **Recovery**: first answer via strong after strong came back | **11.2 s** | **11.5 s** |
| Breaker closed after strong came back | 11.7 s | 12.1 s |
| Errors *after* strong came back | 0 | **229** (11.5 s × 20 rps) |
| Breaker opens in the run | 2 | 2 |

![Failover timeline](results/timeline.png)

## What it shows
1. **Routing to cheap saves money almost linearly; all-cheap costs 94% less.** Cost per 1,000 requests
   fell from $1.51 to $0.09, in line with the share actually routed (26 / 53 / 71% for 0.25 / 0.5 / 0.75).
   The hash router's split is not exact on 200 prompts, but it is the same every run, so the repeats differ only
   by the mock's random token counts (cost range ±5%). The price is answer quality, which a mock cannot show.
2. **The median gets faster with every step, the tail does not.** p50 fell from 2.0 s to 0.8 s, but p95 and
   p99 stayed at ~2.5–2.7 s (strong's latency) until *no* traffic went to strong. As long as some requests go to
   the slow model, the tail belongs to it.
3. **Retries absorb sporadic errors, at the cost of tail latency.** At 10% strong errors, 61 retries (≈ 10% extra
   provider calls) kept errors at 0 with fallback and 0.5% without (a request fails only if all 3 attempts fail).
   But p99 doubled from 2.7 s to 5.5 s, because a retried request pays a second full strong latency plus backoff.
4. **Without fallback, the breaker turns a 50% error rate into 88% errors.** With half of strong's calls failing,
   five failures in a row happen within seconds, the breaker opens and *every* request is rejected for 10 s
   (fast 502s, the flat line at 0 s in the timeline), including the half that would have worked. Retries alone
   would have failed ~12.5% (0.5³). With fallback the same breaker is what makes things fast: an open breaker
   sends requests straight to cheap (p50 0.93 s), 0 errors, and cost per answer drops 75%.
5. **Failover takes about 3 s, and nobody saw an error.** After strong went down, the breaker opened 2.9 s later
   and the first cheap answer arrived at 3.2 s. Detection is slower than "5 failures" suggests because each failure
   takes a full strong latency (~2 s) to come back, and successes from requests sent before the outage keep
   resetting the failure count until they drain. 25 requests caught in that window waited up to 5.7 s
   (failed strong attempts, then cheap), but all 300 requests sent during the outage succeeded.
6. **Recovery is bounded by the breaker, not by the provider: 11 s of extra degraded time.** The breaker opened at
   12.8 s, so its first probe went out at 23.0 s, while strong was still down; it failed at 25.0 s (one strong
   latency later, just as strong came back) and reopened the breaker for another 10 s. The next probe (35.1 s)
   succeeded, the breaker closed at 36.6 s, and traffic was back on strong 11.2 s after strong had recovered. With
   fallback that time is only served by cheap (cheaper, lower quality); **without fallback it is 229 more client
   errors after the provider was already healthy.** The worst case is about `BREAKER_OPEN_MS` + one strong
   latency (≈ 12 s); a shorter open period recovers faster but probes a dead provider more often.

## Worst case and base case
- **Base case:** sporadic strong errors (10%) with fallback on: 0 errors, ~10% more provider calls, p99 doubles.
- **Worst case:** strong partly failing (50%) with fallback off: the breaker rejects 88% of requests, more than the
  provider itself fails. With fallback on, the worst case is that a whole outage is served by the cheap model.

## Limitations
- **Retries skip the pacer (#9).** The provider pacer (`PROVIDER_RPS`) is checked once per request, before
  `provider.Resilient`. Its retries and the fallback call are not paced, so one pacer token can lead to up to
  **6 provider calls** (3 attempts × 2 models). This experiment ran with the queue (and so the pacer) off; with it on,
  the provider would see ~10% more calls than the pacer allows at a 10% error rate, and could see up to 6× in the
  window before the breaker opens.
- **One gateway node.** Breakers are per node, so with N nodes each one needs its own 5 failures to open and sends
  its own probe; failover and recovery times would vary between nodes.
- **Mock failures are slow 500s** (full latency, then error). A refused connection or a fast 503 would open the breaker
  much sooner; a hanging provider would be bounded by `PROVIDER_TIMEOUT_MS` (30 s) instead.
- **Quality is not measured.** The mock answers the same for both models, so "cheaper" here is free; with a real
  provider the cheap model's answers can be worse, which is the actual cost of routing and fallback.
- **Short runs, local, 1 run per case** for 6b (6a has 3 repeats). The 10% / fallback-off run had 3 errors (all three
  attempts failed) where 0.1³ × 600 ≈ 0.6 is expected; with one run that may be chance, so treat it as "rare", not 0.5%.
- Token counts are random per answer, so cost per request varies ±5% between repeats.

## Left to do
- [ ] Repeat on ECS with 2+ gateway nodes to see per-node breakers.
- [ ] Re-run 6b with the queue on, to measure how far retries push the provider above the pacer (#9).
- [ ] Sweep `BREAKER_OPEN_MS` (2 / 5 / 10 s) to show the recovery-time vs probe-load trade-off.
