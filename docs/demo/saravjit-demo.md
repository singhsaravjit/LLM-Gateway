# Demo: rate limits, budgets and the overflow queue

Owner: Saravjit · Issue #20 · Tested locally with the AWS stack's default settings (Dec 1) · About **3 minutes** of the live demo, on the AWS stack ([docs/aws.md](../aws.md)).
Slides: the "Rate Limits, Budgets and Queue" deck (cover, design, Exp 3, Exp 5, Exp 4).

Three short segments, each one command with a result the audience can read:

| # | Shows | Time | Fallback if it misbehaves |
|---|---|---|---|
| A | One API key is rate limited: about 20 requests pass, then 429s | 40 s | Slide 3 (Exp 3) |
| B | A team runs out of budget: new prompts get 402, a cached answer is still served | 50 s | Slide 2 (design) |
| C | A burst at 3× the provider's limit: every request succeeds thanks to the queue | 60 s | Slide 4 (Exp 5) |

Exp 4 (Redis failure) is **not** shown live: scaling Redis on ECS takes a minute or more. Use slide 5.

## Before the demo (once, ~15 minutes, with the rest of the team's setup)

1. Deploy the stack as in `docs/aws.md`. Add the demo team's tiny budget to
   `deploy/terraform/terraform.tfvars` and apply:
   ```hcl
   gateway_env = { TEAM_BUDGETS = "team-1=5,team-2=5,team-3=5,demo=0.0005" }
   ```
   $0.0005 is about 5 cheap-model requests (one costs $0.00003–0.00015 with the mock's pricing).
   Keep every other setting at the stack's defaults: per-key limit 100/min with a burst of 20,
   queue on, pacer 45 rps, mock limited to 50 rps with 800 ms latency.
2. Build the load generator and set the address, in the terminal you'll present from:
   ```bash
   go build -o /tmp/loadgen ./experiments/tools/loadgen
   export ALB=$(terraform -chdir=deploy/terraform output -raw alb_url)
   ulimit -n 16384
   ```
3. Rehearse A, B and C once.
4. **Right before presenting:** `deploy/aws.sh reset`, then wait the 60 s it asks for. This empties
   Redis, so the demo team's budget and the rate-limit buckets start fresh. (A, B and C each use their
   own key or team, so they don't interfere with each other or with the team's other demo parts.)
5. Make the terminal font big. Keep the slides open in another window.

## A · One key gets rate limited (40 s)

> “Every API key has a limit, and it has to hold across all the gateway nodes, not per node.
> This key may make 100 requests a minute, with a burst of 20. I’ll send 30 as fast as I can.”

```bash
for i in $(seq 1 30); do
  curl -s -o /dev/null -w '%{http_code} ' "$ALB/v1/chat/completions" \
    -H 'Authorization: Bearer demo-key-a' -H 'Content-Type: application/json' \
    -d '{"messages":[{"role":"user","content":"What is a token bucket?"}]}'
done; echo
```

**Expect:** about 20 × `200`, then `429`s. (The first request takes ~1 s for the provider call;
the rest are cache hits, which are still counted by the limiter.) A few extra `200`s can appear
because the bucket refills at 100/min while the loop runs.

Then show what a limited client actually gets:

```bash
curl -s -i "$ALB/v1/chat/completions" -H 'Authorization: Bearer demo-key-a' \
  -H 'Content-Type: application/json' -d '{"messages":[{"role":"user","content":"What is a token bucket?"}]}' \
  | grep -iE '^HTTP|^retry-after|rate_limited'
```

**Expect:** `HTTP/1.1 429`, a `Retry-After` header and `"type":"rate_limited"`.

> “The ALB spread those requests over both gateway tasks, and the limit still held, because the
> bucket lives in Redis. With a counter on each node, 8 nodes would let this key through at 8×
> its limit. That’s Experiment 3.”

## B · A team runs out of budget (50 s)

> “Each team also has a monthly spending cap, shared by every node. This demo team’s cap is
> half a tenth of a cent, about 5 requests.”

```bash
for i in $(seq 1 10); do
  curl -s -o /dev/null -w '%{http_code} ' "$ALB/v1/chat/completions" \
    -H 'Authorization: Bearer demo-key-b' -H 'X-Team-ID: demo' -H 'Content-Type: application/json' \
    -d "{\"messages\":[{\"role\":\"user\",\"content\":\"Budget demo question $i\"}]}"
done; echo
```

**Expect:** a few `200`s (about 5, depending on the mock's random answer lengths), then `402`s.
Takes ~1 s per successful request.

> “But an answer we already have costs nothing, so the team still gets it.”

```bash
curl -s -i "$ALB/v1/chat/completions" -H 'Authorization: Bearer demo-key-b' -H 'X-Team-ID: demo' \
  -H 'Content-Type: application/json' -d '{"messages":[{"role":"user","content":"Budget demo question 1"}]}' \
  | grep -iE '^HTTP|^x-cache|^x-cost'
curl -s "$ALB/v1/chat/completions" -H 'Authorization: Bearer demo-key-b' -H 'X-Team-ID: demo' \
  -H 'Content-Type: application/json' -d '{"messages":[{"role":"user","content":"A brand new question"}]}'; echo
```

**Expect:** the first is `HTTP/1.1 200` with `X-Cache: HIT` and `X-Cost-USD: 0.000000`; the second
is `{"error":{"type":"budget_exceeded",...}}`.

## C · A burst at 3× the provider's limit (60 s)

> “The provider allows 50 requests a second. I’ll send 150 a second for 5 seconds, then calm
> traffic. Without a queue, about a fifth of these fail. Watch the result.”

```bash
/tmp/loadgen -nodes "$ALB" -shape 150:5s,25:25s -keys 50 -timeout 60s
```

**Expect** (after ~30 s): about 1,375 requests sent, `"codes":{"200":...}` with **no** `429`, success
near 100%, p99 around 20–25 s. 50 keys keep the per-key limit out of the way (15 requests per key
in the burst, under its burst of 20).

While it runs, talk over it:

> “Requests above the provider’s limit wait in a Redis queue that every node shares. One pacer
> keeps all the nodes together at 45 a second, just under the provider’s 50, so the provider
> never says no. The price is waiting: the last requests wait 20-odd seconds. And a queue can’t fix
> overload that doesn’t stop; it only changes how requests fail. That’s Experiment 5.”

Optional second terminal (needs your IP in `metrics_allowed_cidrs`), to show the backlog rise and drain:

```bash
M=$(deploy/aws.sh metrics-urls | cut -d, -f1)
watch -n 1 "curl -s $M | grep -E 'queue_depth|upstream_429_total'"
```

## If something goes wrong

| Symptom | Likely cause | Do |
|---|---|---|
| A: all `200` | rate-limit bucket not empty yet, or a different key | Run the loop once more, or skip to slide 3 |
| A or B: requests take 3–9 s | the internal NLB's first minute after a reset | Wait a minute; next time reset earlier |
| B: all `402` from the start | the demo team already spent its budget in the rehearsal | `deploy/aws.sh reset` before presenting; or show slide 2 |
| C: `0` codes / client errors | laptop open-file limit | `ulimit -n 16384`; or show slide 4 |
| C: some `504` | burst too big for the 30 s wait (should not happen at 5 s) | Say so: that’s the overload case of Exp 5 |
| Anything else | | Move on to the slides; the numbers are on them |

## After the demo

`terraform -chdir=deploy/terraform destroy` (part of the team's teardown).
