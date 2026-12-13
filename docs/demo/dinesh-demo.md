# Demo: shared cache, request coalescing and a Redis outage

Owner: Dinesh · Issue #16 · Rehearsed locally on Dec 13 (macOS, zsh) · About **2.5 minutes** of the live demo, on a laptop (no AWS needed).
Slides: [dinesh-slides.md](dinesh-slides.md) (shared cache, cache stampede, what we learned).

Three segments, each with a result the audience can read:

| # | Shows | Time | Fallback if it misbehaves |
|---|---|---|---|
| A | An answer paid for through node A is a free hit on node B | 45 s | Slide 1 (Exp 1: 83% hits, 71% lower cost) |
| B | 200 identical requests at once across 2 nodes: 1 provider call with coalescing, 200 without | 60 s | Slide 2 (Exp 2 table) |
| C | Redis stops: requests still succeed, the cache just misses | 30 s | "Rehearsal output" below |

Three terminals:

| Terminal | Runs |
|---|---|
| 1 | Mock provider, port 9000 |
| 2 | Two gateway nodes, ports 8081 and 8082, sharing one Redis |
| 3 | The commands you present from |

## Before the demo (once, about 5 minutes)

1. Docker Desktop running, then Redis from the repo's compose file, and both binaries built
   outside the repo (terminal 3):
   ```bash
   cd ~/CS6650/Project-LLM-Gateway
   docker compose up -d redis
   mkdir -p /tmp/llmgw && go build -o /tmp/llmgw/ ./cmd/gateway ./cmd/mockllm
   ```
2. **Terminal 1**, the mock provider (default latency about 800 ms, limit 50 rps):
   ```bash
   PORT=9000 /tmp/llmgw/mockllm
   ```
3. **Terminal 2**, two gateway nodes with Redis coalescing on. `start_nodes` is reused in segment B.
   ```bash
   start_nodes() { pkill -f /tmp/llmgw/gateway; sleep 1
     for p in 8081 8082; do PORT=$p NODE_ID=node-$p PROVIDER_URL=http://localhost:9000 \
       REDIS_ADDR=localhost:6379 CACHE_COALESCE=$1 /tmp/llmgw/gateway & done; }
   start_nodes redis
   ```
   **Expect:** two `gateway listening` lines, on `:8081` and `:8082`.
4. **Terminal 3**, a helper that sends one question to a node and prints the headers that matter:
   ```bash
   cd ~/CS6650/Project-LLM-Gateway
   ask() { curl -s -D - -o /dev/null -w "time %{time_total}s\n" http://localhost:$1/v1/chat/completions \
     -H "Authorization: Bearer demo-key" -H "Content-Type: application/json" \
     -d '{"messages":[{"role":"user","content":"What is a distributed cache?"}]}' | grep -iE "^HTTP|x-cache|x-cost|time"; }
   ```
5. Rehearse A, B and C once. Then empty the cache so A starts cold, restart the nodes, and make
   the terminal font big:
   ```bash
   docker compose exec -T redis redis-cli flushall
   ```
   and in terminal 2: `start_nodes redis`.

## A · One cache for every node (45 s)

> "Every gateway node is stateless. The cache lives in Redis, so an answer that one node paid for
> is free on every other node."

```bash
ask 8081
ask 8082
curl -s localhost:8082/metrics | grep -E "cache_lookups_total|cost_saved"
```

**Expect:**
- **Node A (8081):** `X-Cache: MISS` and `X-Cost-Usd: 0.000092`, in about 0.8 s (the mock's latency).
- **Node B (8082):** `X-Cache: HIT` and `X-Cost-Usd: 0.000000`, in about 3 ms.
- **Node B's metrics:** `cache_lookups_total{result="hit"} 1` and `cost_saved_usd_total{model="cheap"} 9.24e-05`.

> "Same question, different node: no provider call, 3 ms instead of 800, and the gateway records
> what it saved. On AWS this gave 83% hits and 71% lower cost, and the shared cache kept its hit
> rate as nodes were added, while a per-node cache fell from 75% to 66%."

## B · Cache stampede: 200 identical requests at once (60 s)

> "The hard case for a cache is a popular question that is not cached yet. 200 users ask it at the
> same moment, spread over both nodes. Without coordination every one of them is a miss and pays."

```bash
python3 experiments/02-coalescing/burst.py --n 200 --host http://localhost:8081,http://localhost:8082
```

**Expect:** `"200 COALESCED": 199`, `"200 MISS": 1`, `"provider_calls": 1`, latency p50 about 960 ms, max under 1 s.

> "One node took a lock in Redis and called the provider once. The other 199 requests, on both
> nodes, waited for that answer and paid nothing. Now the same burst with coalescing off."

Terminal 2: `start_nodes off`, then terminal 3, the same command again (each run uses a new prompt, so the key is cold).

**Expect:** `"200 MISS": 200`, `"provider_calls": 200`, latency p50 about 3.5 s, max about 8.5 s.

> "200 provider calls for one answer, and because that is more than the provider allows per
> second, the overflow queue holds them: the slowest waited 8.5 seconds. With coalescing: one call,
> under a second."

Terminal 2: `start_nodes redis` to go back to the default for segment C.

## C · Redis goes down (30 s)

> "The cache is an optimization, so it must never cause a failure. Let's stop Redis."

```bash
docker compose stop redis
ask 8081
curl -s localhost:8081/metrics | grep -E 'cache_lookups_total\{result="error"|cache_errors_total\{op="get"'
docker compose start redis
```

**Expect:** `HTTP/1.1 200 OK` and `X-Cache: MISS` in about 1 s (the provider answered), and the
error counters going up. After `start`, `ask 8081` answers from the cache again (`HIT`, or `MISS`
the first time if the entry expired).

> "The lookup gives up after its 50 ms budget, so the request goes to the provider and succeeds.
> A Redis outage costs us savings, not requests. Rate limits and the queue have their own
> fallbacks, which Saravjit showed."

## Rehearsal output (Dec 13, local)

| Step | Result |
|---|---|
| A, node A | `200`, `MISS`, `$0.000092` |
| A, node B | `200`, `HIT`, `$0.000000`, 2 to 4 ms |
| B, coalescing on (redis) | 199 `COALESCED` + 1 `MISS` → **1 provider call**, latency 931 to 987 ms |
| B, coalescing off | 200 `MISS` → **200 provider calls**, p50 3.5 s, max 8.6 s |
| C, Redis stopped | `200`, `MISS` in 0.76 s and 1.05 s; `cache_errors_total{op="get"} 2` |

## If something goes wrong

| Problem | Do this |
|---|---|
| `connection refused` on 8081/8082 | Terminal 2: `start_nodes redis` |
| Segment A shows `HIT` on node A | The cache was not emptied: `docker compose exec -T redis redis-cli flushall`, then ask again |
| Burst shows 429s | Something else is using the rate limit; `burst.py` already gives each request its own key, so restart the nodes |
| Docker is not running | Open Docker Desktop, then `docker compose up -d redis` and `start_nodes redis` |
| Anything else | Move on to the slides; the numbers are on them |

## After the demo

```bash
pkill -f /tmp/llmgw/gateway; pkill -f /tmp/llmgw/mockllm
docker compose stop redis
```
