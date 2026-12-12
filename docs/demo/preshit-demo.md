# Demo: real provider and live failover

Owner: Preshit · Issue #12 · Segment A verified against Groq (Dec 12), Segment B rehearsed locally against the mock (Dec 12) · About **2.5 minutes** of the live demo, on a laptop (no AWS needed).
Slides: [preshit-slides.md](preshit-slides.md) (pipeline and resilience, Exp 6 results, takeaway).

Two segments, each with a result the audience can read:

| # | Shows | Time | Fallback if it misbehaves |
|---|---|---|---|
| A | The gateway in front of a real provider (Groq): routing, cache hit, real cost in `X-Cost-USD` | 60 s | "Verified" table below |
| B | Strong model goes down mid-demo: requests move to cheap with no errors, then back to strong | 70 s | Slide 2 (Exp 6 timeline) |

Everything is PowerShell (Windows PowerShell 5.1 or PowerShell 7). Three terminals:

| Terminal | Runs |
|---|---|
| 1 | Gateway against Groq, port 8080 (Segment A) |
| 2 | Gateway against the mock, port 8081 (Segment B) |
| 3 | The commands you present from |

## Before the demo (once, ~5 minutes)

1. Build both binaries outside the repo (terminal 3):
   ```powershell
   cd E:\CS6650\LLM-Gateway
   New-Item -ItemType Directory -Force "$env:TEMP\llmgw" | Out-Null
   go build -o "$env:TEMP\llmgw\gateway.exe" ./cmd/gateway
   go build -o "$env:TEMP\llmgw\mockllm.exe" ./cmd/mockllm
   ```
2. **Terminal 1**, gateway against Groq. The key is typed at a hidden prompt and only lives in this
   terminal's environment; it is never written to a file and the gateway never logs it.
   ```powershell
   cd E:\CS6650\LLM-Gateway
   $k = Read-Host "Groq API key" -AsSecureString
   $env:PROVIDER_API_KEY = [Runtime.InteropServices.Marshal]::PtrToStringBSTR([Runtime.InteropServices.Marshal]::SecureStringToBSTR($k))
   Remove-Variable k
   $env:PROVIDER = "real"
   $env:PROVIDER_URL = "https://api.groq.com/openai/v1"
   $env:MODEL_CHEAP = "openai/gpt-oss-20b"
   $env:MODEL_STRONG = "openai/gpt-oss-120b"
   $env:PRICE_CHEAP_IN_PER_M = "0.075"; $env:PRICE_CHEAP_OUT_PER_M = "0.30"
   $env:PRICE_STRONG_IN_PER_M = "0.15"; $env:PRICE_STRONG_OUT_PER_M = "0.60"
   $env:REDIS_ADDR = ""; $env:PORT = "8080"
   & "$env:TEMP\llmgw\gateway.exe"
   ```
   **Expect:** a `"msg":"provider","type":"real"` line with the URL and both model names (no key),
   then `gateway listening` on `:8080`. Prices are USD per 1M input / output tokens from Groq's
   pricing page.
3. **Terminal 2**, gateway against the mock. Cache and queue off so every request reaches the
   provider and the failover is easy to see; no Redis needed.
   ```powershell
   cd E:\CS6650\LLM-Gateway
   $env:PROVIDER = "mock"; $env:PROVIDER_URL = "http://localhost:9000"; $env:PORT = "8081"
   $env:REDIS_ADDR = ""; $env:CACHE_ENABLED = "false"; $env:QUEUE_ENABLED = "false"; $env:RATE_LIMIT_PER_MIN = "6000"
   & "$env:TEMP\llmgw\gateway.exe"
   ```
   Keep this terminal visible during Segment B: it prints a `served by fallback model` line for
   each fallback. The mock itself is started by the Segment B command, not here.
4. **Terminal 3**, define the helper for Segment A:
   ```powershell
   $ProgressPreference = 'SilentlyContinue'
   function Send-Chat($Json) {
     $r = Invoke-WebRequest -UseBasicParsing -Method Post -Uri http://localhost:8080/v1/chat/completions `
       -ContentType 'application/json' -Headers @{ Authorization = 'Bearer demo-key-a' } -Body $Json -TimeoutSec 60
     $b = $r.Content | ConvertFrom-Json
     '{0}  X-Model-Used: {1}  X-Cache: {2}  X-Cost-USD: {3}  tokens in/out: {4}/{5}  answer: {6}' -f $r.StatusCode,
       "$($r.Headers['X-Model-Used'])", "$($r.Headers['X-Cache'])", "$($r.Headers['X-Cost-USD'])",
       $b.usage.prompt_tokens, $b.usage.completion_tokens, $b.choices[0].message.content
   }
   ```
5. Rehearse A and B once. Then **restart terminal 2's gateway** (Ctrl+C, run the last line again)
   so its circuit breakers start closed, and make the terminal font big.

## A · A real provider behind the gateway (60 s)

> “So far everything ran against our mock. The same gateway also talks to any OpenAI-compatible
> API. This one is Groq: cheap is gpt-oss-20b, strong is gpt-oss-120b, and the gateway knows each
> model's price per token.”

gw1, sent twice (no `model` field, so the gateway routes it):

```powershell
Send-Chat '{"messages":[{"role":"user","content":"Name one planet. One word."}],"max_tokens":300}'
Send-Chat '{"messages":[{"role":"user","content":"Name one planet. One word."}],"max_tokens":300}'
```

**Expect:** `200`, `X-Model-Used: cheap`, `X-Cache: MISS` and a small cost (around $0.00003), then
the same answer with `X-Cache: HIT` and `X-Cost-USD: 0.000000`. The model's answer and token
counts can differ from the Verified run; the headers should not.

> “A short prompt goes to the cheap model. The second time, the answer comes from the cache and
> costs nothing, the same cache as in Experiment 1.”

gw2 (asks for strong), then gw3 sent twice (asks for cheap and skips the cache):

```powershell
Send-Chat '{"model":"strong","messages":[{"role":"user","content":"Name one ocean. One word."}],"max_tokens":300}'
Send-Chat '{"model":"cheap","messages":[{"role":"user","content":"Name one color. One word."}],"max_tokens":300,"no_cache":true}'
Send-Chat '{"model":"cheap","messages":[{"role":"user","content":"Name one color. One word."}],"max_tokens":300,"no_cache":true}'
```

**Expect:** `X-Model-Used: strong` with `X-Cache: MISS`; then twice `X-Model-Used: cheap` with
`X-Cache: BYPASS`, each with its own cost, because both calls went to the provider.

> “A client can ask for a model by name, or skip the cache. The cost header is computed from the
> tokens the provider reports: input tokens times the input price plus output tokens times the
> output price. And the provider's key never leaves this machine's environment: it is not in any
> file, log or error message.”

### Verified (Dec 12, Groq)

Five calls through the gateway with the settings above (raw output kept outside the repo; it has
no key in it). Three requests, all with `max_tokens` 300:

- `gw1`: no `model` field (auto routing), "Name one planet. One word.", sent twice (MISS, then HIT)
- `gw2`: `model` "strong", "Name one ocean. One word."
- `gw3`: `model` "cheap" with `no_cache` true, "Name one color. One word.", sent twice (both BYPASS)

| # | Request | Status | `X-Model-Used` | `X-Cache` | Tokens in / out | `X-Cost-USD` | Answer |
|---|---|---|---|---|---|---|---|
| 1 | gw1 | 200 | cheap | MISS | 78 / 95 | 0.000034 | Mars |
| 2 | gw1 | 200 | cheap | HIT | 78 / 95 | 0.000000 | Mars |
| 3 | gw2 | 200 | strong | MISS | 78 / 36 | 0.000033 | Pacific |
| 4 | gw3 | 200 | cheap | BYPASS | 78 / 48 | 0.000020 | Blue |
| 5 | gw3 | 200 | cheap | BYPASS | 78 / 66 | 0.000026 | Blue |

How a cost matches the pricing, call 1 (cheap, $0.075 in and $0.30 out per 1M tokens):
78 × 0.075 + 95 × 0.30 = 34.35 micro-dollars = **$0.00003435**, shown as `0.000034`.
Call 3 (strong, $0.15 / $0.60): 78 × 0.15 + 36 × 0.60 = 33.3 micro-dollars = `0.000033`.

The gateway's metrics after the five calls agree:
`cost_usd_total{model="cheap"}` = 8.025e-05 (calls 1, 4 and 5),
`cost_usd_total{model="strong"}` = 3.33e-05 (call 3), and
`cost_saved_usd_total{model="cheap"}` = 3.435e-05 (the cache hit saved the price of call 1).

Two things worth saying if asked:
- **The strong answer cost less than the first cheap one.** Strong is twice the price per token,
  but call 3 produced 36 output tokens against 95. Cost is per token, so routing only saves money
  on average, not on every request.
- **One-word answers still used 36 to 95 output tokens.** gpt-oss models reason before they
  answer, and those tokens are billed as output.

## B · The strong model goes down (70 s)

> “Now the failure case. Every request in this loop asks for the strong model, one per second.
> The mock will make strong fail every call from second 15 to second 35. Watch the model column.”

```powershell
$ProgressPreference = 'SilentlyContinue'
Get-Process mockllm -ErrorAction SilentlyContinue | Stop-Process    # a mock left over from a rehearsal
$env:LATENCY_MS_MEAN = "300"; $env:LATENCY_MS_JITTER = "100"; $env:RATE_LIMIT_RPS = "0"
$env:STRONG_DOWN_AT = "15"; $env:STRONG_UP_AT = "35"; $env:PORT = "9000"
$mock = Start-Process "$env:TEMP\llmgw\mockllm.exe" -PassThru -WindowStyle Hidden
$t0 = Get-Date
while ($true) {
  try { Invoke-WebRequest -UseBasicParsing http://localhost:9000/healthz -TimeoutSec 1 | Out-Null; break }
  catch { if (((Get-Date) - $t0).TotalSeconds -gt 10) { throw "mock did not start on port 9000" }; Start-Sleep -Milliseconds 100 }
}
$body = '{"model":"strong","messages":[{"role":"user","content":"Explain a circuit breaker in one line."}]}'
for ($i = 0; $i -lt 50; $i++) {
  $sent = ((Get-Date) - $t0).TotalSeconds
  try {
    $r = Invoke-WebRequest -UseBasicParsing -Method Post -Uri http://localhost:8081/v1/chat/completions `
      -ContentType 'application/json' -Headers @{ Authorization = 'Bearer demo-key-b' } -Body $body -TimeoutSec 30
    $code = [int]$r.StatusCode; $model = "$($r.Headers['X-Model-Used'])"
  } catch {
    $code = [int]$_.Exception.Response.StatusCode; $model = 'error'
  }
  $took = ((Get-Date) - $t0).TotalSeconds - $sent
  $color = @{ strong = 'Cyan'; cheap = 'Yellow' }[$model]; if (-not $color) { $color = 'Red' }
  Write-Host ('{0,5:N1} s   {1}   {2,-6}  took {3:N1} s' -f $sent, $code, $model, $took) -ForegroundColor $color
  if ($took -lt 1) { Start-Sleep -Milliseconds ([int]((1 - $took) * 1000)) }
}
Stop-Process -Id $mock.Id
```

The clock starts when the mock starts, so "second 15" on screen is when strong goes down. The mock
runs faster than in Experiment 6 (cheap about 0.3 s, strong about 0.75 s instead of 0.8 s and 2 s) so a
simple loop can send one request per second.

**Expect** (from the rehearsal; times vary by about a second):

| Seconds | Output | What to say |
|---|---|---|
| 0 to 15 | `200 strong`, ~0.7 s each, cyan | “Strong is healthy. Every request is answered by the model it asked for.” |
| ~15.7 | `200 cheap`, took ~2.8 s, yellow | “Strong just went down. This request tried strong 3 times with backoff, every attempt failed, so the gateway answered with cheap. The client got a 200.” |
| ~18.5 | `200 cheap`, took ~2.0 s | “Two more failures: that is 5 in a row, so strong's circuit breaker opened.” |
| ~20 to 35 | `200 cheap`, ~0.3 s each | “With the breaker open the gateway doesn't even try strong. Requests go straight to cheap, fast, and nobody sees an error.” |
| ~30.5 | `200 cheap`, took ~1.0 s | “After 10 s the breaker let one probe through to strong. Strong was still down, so it opened again for another 10 s.” |
| 35 to ~41 | still `cheap` | “Strong is back now, but we keep using cheap until the next probe. Recovery is set by the breaker, not the provider.” |
| ~41.6 on | `200 strong`, cyan | “The probe worked, the breaker closed, traffic is back on strong.” |

In the rehearsal: 50 requests, **0 errors**, 23 served by cheap, failover at the first request
after the outage started, back on strong 6.6 s after strong recovered.

> “This is Experiment 6 in miniature. There, at 20 requests a second, failover took 3.2 s and
> none of the 300 requests sent during the outage failed. Recovery took 11.2 s after the provider came
> back: about one breaker period plus one strong call, which is the worst case. Here it was shorter
> because the probe happened to come soon after strong recovered. With fallback turned off, the same
> outage gave 300 errors, plus 229 more after strong was already healthy, because the breaker was
> still open.”

### Optional: the same outage with fallback off (+60 s, only if there is time)

In terminal 2, press Ctrl+C and restart the gateway without fallback, then run the Segment B block again:

```powershell
$env:FALLBACK_ENABLED = "false"
& "$env:TEMP\llmgw\gateway.exe"
```

**Expect** (rehearsal): `200 strong` until 15 s, then red `502 error` lines: two slow ones (the
retries), then instant ones while the breaker is open, and still `502` for about 5 s after strong
came back at 35 s. Back to `200 strong` at about 40 s. 23 of 50 requests failed.

> “Same outage, no fallback. Now every request in the window fails, and some fail after the provider
> is already healthy, because the breaker is still open. Fallback is what turns the breaker from
> 'fail fast' into 'serve something else fast'.”

Afterwards: Ctrl+C, `Remove-Item Env:FALLBACK_ENABLED`, and start the gateway again.

## If something goes wrong

| Symptom | Likely cause | Do |
|---|---|---|
| A: `502` | Groq rejected the key or the model name | Show the "Verified" table instead |
| A: `429` or very slow | Groq free-tier limit | Wait a few seconds and run once more, or show the table |
| A: first call `X-Cache: HIT` | rehearsal answer still cached | Fine: say so, or restart terminal 1's gateway to empty the cache |
| B: `mock did not start on port 9000` | another program on port 9000 | `Get-NetTCPConnection -LocalPort 9000` to find it; or show slide 2 |
| B: `0 error` lines from the start | terminal 2's gateway is not running | Start it (step 3) and run the block again |
| B: no `cheap` at 15 s | old mock with an old clock | The block stops a leftover mock first; run it again |
| Anything else | | Move on to the slides; the numbers are on them |

## After the demo

```powershell
# Terminal 1: Ctrl+C, then drop the key from the session and close the terminal
Remove-Item Env:PROVIDER_API_KEY
# Terminal 2: Ctrl+C. Then remove the binaries:
Remove-Item -Recurse -Force "$env:TEMP\llmgw"
```
