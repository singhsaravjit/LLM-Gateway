#!/usr/bin/env bash
# Experiment 6 — routing cost savings and failover under injected errors (#11).
#
#   ./experiments/06-routing-failover/run.sh
#
# No Redis needed: 1 gateway node with in-memory limiter and budget, cache off
# (every request reaches the provider), queue off (no pacer), 50 API keys with
# a high per-key limit. Mock: cheap 800 ± 300 ms, strong 2.5x slower, no
# provider rate limit. Open loop at RPS (20) for DUR (10s, FB_DUR 30s for the
# failover sweep); the prompts are
# "req-0", "req-1", ... so every run sends the same request mix.
# Gateway resilience is the default: 3 attempts per model, 100 ms base backoff,
# breaker opens after 5 consecutive failures for 10 s.
#
#   cost      6a: ROUTER_CHEAP_SHARE in SHARES, REPS times        -> results/summary.csv
#   failover  6b: all traffic to strong, STRONG_ERROR_RATE in ERROR_RATES,
#                 fallback on/off, FB_REPS times                  -> results/failover.csv
#   timeline  6b: strong healthy, down from DOWN_AT to UP_AT s, then healthy
#                 again (TL_LEN s), fallback on/off               -> results/timeline.csv
# Per-request CSVs go to results/raw/, breaker samples to results/timeline/.
# Env overrides: PARTS ("cost failover timeline"), RPS, DUR, REPS (3), SHARES,
# ERROR_RATES, FB_REPS (1), TL_LEN (45), DOWN_AT (10), UP_AT (25), OUT (results dir).
# Whole run takes about 10 minutes.
source "$(dirname "$0")/../tools/common.sh"
RESULTS="${OUT:-$ROOT/experiments/06-routing-failover/results}"
mkdir -p "$RESULTS/logs" "$RESULTS/raw" "$RESULTS/timeline"
PARTS="${PARTS:-cost failover timeline}"; RPS="${RPS:-20}"; DUR="${DUR:-10s}"; REPS="${REPS:-3}"
FB_DUR="${FB_DUR:-30s}" # a few 10 s breaker cycles, so a 50% error rate is not just "opened once"
SHARES="${SHARES:-0 0.25 0.5 0.75 1}"; ERROR_RATES="${ERROR_RATES:-0 0.1 0.5 1}"; FB_REPS="${FB_REPS:-1}"
TL_LEN="${TL_LEN:-45}"; DOWN_AT="${DOWN_AT:-10}"; UP_AT="${UP_AT:-25}"
MOCK_ENV="LATENCY_MS_MEAN=800 LATENCY_MS_JITTER=300 RATE_LIMIT_RPS=0"
GW_ENV="REDIS_ADDR= RATELIMIT_BACKEND=local BUDGET_BACKEND=memory CACHE_ENABLED=false QUEUE_ENABLED=false
  RATE_LIMIT_PER_MIN=600000 RATE_LIMIT_BURST=100000"
build

now_ms() { date +%s%3N; }

# sample_breaker FILE T0 — strong breaker state (0 closed, 1 open, 2 half-open) every 200 ms
sample_breaker() {
  local f=$1 t0=$2
  echo "t_ms,strong,cheap" >"$f"
  while true; do
    local m; m=$(curl -s "$NODES/metrics")
    echo "$(($(now_ms) - t0)),$(awk '$1=="llmgw_breaker_state{model=\"strong\"}" {print $2}' <<<"$m"),$(awk '$1=="llmgw_breaker_state{model=\"cheap\"}" {print $2}' <<<"$m")" >>"$f"
    sleep 0.2
  done
}

if [[ " $PARTS " == *" cost "* ]]; then
  SUMMARY="$RESULTS/summary.csv"
  echo "share,rep,sent,ok,success_pct,cheap_pct,cost_usd,cost_per_1k_usd,p50_ms,p95_ms,p99_ms" >"$SUMMARY"
  for rep in $(seq 1 "$REPS"); do
    for share in $SHARES; do
      # shellcheck disable=SC2086
      start_gateways 1 $GW_ENV ROUTER_CHEAP_SHARE=$share
      # shellcheck disable=SC2086
      start_mock $MOCK_ENV
      name="share$share-r$rep"
      out=$("$BIN/loadgen" -nodes "$NODES" -shape "$RPS:$DUR" -keys 50 -out "$RESULTS/raw/$name")
      python3 - "$out" "$RESULTS/raw/$name.csv" "$share" "$rep" <<'PY' | tee -a "$SUMMARY"
import csv, json, sys
s = json.loads(sys.argv[1]); rows = list(csv.DictReader(open(sys.argv[2]))); share, rep = sys.argv[3:]
ok = [r for r in rows if r["status"] == "200"]
cost = sum(float(r["cost_usd"] or 0) for r in ok)
cheap = 100 * sum(r["model"] == "cheap" for r in ok) / max(len(ok), 1)
print(",".join(map(str, [share, rep, s["sent"], len(ok), f'{s["success_pct"]:.1f}', f"{cheap:.1f}", f"{cost:.6f}",
      f'{1000 * cost / s["sent"]:.4f}', round(s["p50_ms"]), round(s["p95_ms"]), round(s["p99_ms"])])))
PY
      stop_all
    done
  done
fi

if [[ " $PARTS " == *" failover "* ]]; then
  SUMMARY="$RESULTS/failover.csv"
  echo "strong_error_rate,fallback,rep,sent,ok,error_pct,client_502,served_by_cheap,retries,fallbacks,breaker_opens,p50_ms,p99_ms,max_ms,cost_per_1k_sent_usd,cost_per_1k_ok_usd" >"$SUMMARY"
  for rep in $(seq 1 "$FB_REPS"); do
    for rate in $ERROR_RATES; do
      for fb in true false; do
        # shellcheck disable=SC2086
        start_gateways 1 $GW_ENV ROUTER_CHEAP_SHARE=0 FALLBACK_ENABLED=$fb
        # shellcheck disable=SC2086
        start_mock $MOCK_ENV STRONG_ERROR_RATE=$rate CHEAP_ERROR_RATE=0
        name="err$rate-fb$fb-r$rep"
        out=$("$BIN/loadgen" -nodes "$NODES" -shape "$RPS:$FB_DUR" -keys 50 -timeout 60s -out "$RESULTS/raw/$name")
        retries=$(awk -v a="$(metric 'provider_retries_total{model="strong"}')" -v b="$(metric 'provider_retries_total{model="cheap"}')" 'BEGIN{print a+b}')
        fbs=$(metric 'provider_fallbacks_total{from="strong",to="cheap"}')
        opens=$(metric 'breaker_opens_total{model="strong"}')
        python3 - "$out" "$RESULTS/raw/$name.csv" "$rate" "$fb" "$rep" "$retries" "$fbs" "$opens" <<'PY' | tee -a "$SUMMARY"
import csv, json, sys
s = json.loads(sys.argv[1]); rows = list(csv.DictReader(open(sys.argv[2]))); rate, fb, rep = sys.argv[3:6]
retries, fbs, opens = (int(float(x)) for x in sys.argv[6:])
ok = [r for r in rows if r["status"] == "200"]
cost = sum(float(r["cost_usd"] or 0) for r in ok)
c = s["codes"]
print(",".join(map(str, [rate, fb, rep, s["sent"], len(ok), f'{100 - s["success_pct"]:.1f}', c.get("502", 0),
      sum(r["model"] == "cheap" for r in ok), retries, fbs, opens, round(s["p50_ms"]), round(s["p99_ms"]),
      round(max(float(r["latency_ms"]) for r in rows)), f'{1000 * cost / s["sent"]:.4f}',
      f'{1000 * cost / len(ok):.4f}' if ok else ""])))
PY
        stop_all
      done
    done
  done
fi

if [[ " $PARTS " == *" timeline "* ]]; then
  SUMMARY="$RESULTS/timeline.csv"
  echo "fallback,sent,ok,errors_in_outage,first_error_s,breaker_open_s,failover_s,max_latency_in_outage_ms,recovery_s,breaker_closed_s,fallbacks,breaker_opens" >"$SUMMARY"
  for fb in true false; do
    # shellcheck disable=SC2086
    start_gateways 1 $GW_ENV ROUTER_CHEAP_SHARE=0 FALLBACK_ENABLED=$fb
    # The mock's outage clock starts when it starts, so start it last and
    # shift the window by the gap until loadgen starts (tens of ms).
    t_mock=$(now_ms)
    # shellcheck disable=SC2086
    start_mock $MOCK_ENV STRONG_ERROR_RATE=0 CHEAP_ERROR_RATE=0 STRONG_DOWN_AT=$DOWN_AT STRONG_UP_AT=$UP_AT
    name="timeline-fb$fb"
    t0=$(now_ms)
    sample_breaker "$RESULTS/timeline/$name-breaker.csv" "$t0" 2>/dev/null & sampler=$!
    "$BIN/loadgen" -nodes "$NODES" -shape "$RPS:${TL_LEN}s" -keys 50 -timeout 60s -out "$RESULTS/raw/$name" >/dev/null
    kill $sampler 2>/dev/null; wait $sampler 2>/dev/null || true
    off=$(awk -v a="$t0" -v b="$t_mock" 'BEGIN{print (a-b)/1000}')
    down=$(awk -v d="$DOWN_AT" -v o="$off" 'BEGIN{print d-o}'); up=$(awk -v u="$UP_AT" -v o="$off" 'BEGIN{print u-o}')
    echo "length_s=$TL_LEN down_at_s=$down up_at_s=$up" >"$RESULTS/timeline/$name-fault.txt"
    fbs=$(metric 'provider_fallbacks_total{from="strong",to="cheap"}')
    opens=$(metric 'breaker_opens_total{model="strong"}')
    python3 - "$RESULTS/raw/$name.csv" "$RESULTS/timeline/$name-breaker.csv" "$fb" "$down" "$up" "$fbs" "$opens" <<'PY' | tee -a "$SUMMARY"
import csv, sys
rows = list(csv.DictReader(open(sys.argv[1]))); br = list(csv.DictReader(open(sys.argv[2])))
fb = sys.argv[3]; down, up = float(sys.argv[4]) * 1000, float(sys.argv[5]) * 1000
fbs, opens = (int(float(x)) for x in sys.argv[6:])
done = lambda r: int(r["start_ms"]) + float(r["latency_ms"])  # when the client got its answer
ok = [r for r in rows if r["status"] == "200"]
outage = [r for r in rows if down <= int(r["start_ms"]) < up]
def first(xs, t0):
    xs = sorted(x for x in xs if x >= t0)
    return f"{(xs[0] - t0) / 1000:.2f}" if xs else ""
br_t = lambda st: [int(b["t_ms"]) for b in br if b["strong"] == st]
print(",".join(map(str, [fb, len(rows), len(ok), sum(r["status"] != "200" for r in outage),
      first([done(r) for r in rows if r["status"] != "200"], down), first(br_t("1"), down),
      first([done(r) for r in ok if r["model"] == "cheap"], down),
      round(max(float(r["latency_ms"]) for r in outage)) if outage else "",
      first([done(r) for r in ok if r["model"] == "strong"], up),
      first(br_t("0"), up), fbs, opens])))
PY
    stop_all
  done
fi
echo "done: $RESULTS"
