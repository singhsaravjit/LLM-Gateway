#!/usr/bin/env bash
# Experiments 3, 4 and 5 on the AWS stack (docs/aws.md). Owner: Saravjit (#19).
#
#   experiments/aws/run-exp3-4-5.sh exp3    limiter accuracy: 1/2/4/8 nodes x local/redis, 3 repeats  (~70 min)
#   experiments/aws/run-exp3-4-5.sh exp5    queueing: off / on 1000 / on 100 x 0.5-3x load, + bursts (~60 min)
#   experiments/aws/run-exp3-4-5.sh exp4    Redis down (service scaled to 0 and back), fail open / closed (~20 min)
#   experiments/aws/run-exp3-4-5.sh all
#
# Needs: the stack deployed (terraform apply done), fresh Learner Lab credentials,
# your IP in metrics_allowed_cidrs (deploy/terraform/terraform.tfvars), Go (builds
# the load generator), python3. Results go to experiments/0N-*/results/aws/.
# Charts: python3 experiments/tools/charts.py 3 4 5 --aws
# Shorter runs for a quick check: EXP3_DUR, EXP3_REPS, EXP3_NODES, EXP5_DUR, EXP5_LOADS,
# EXP5_BURSTS=0, EXP4_LEN, EXP4_DOWN_AT, EXP4_UP_AT.
# When done: terraform -chdir=deploy/terraform destroy
#
# DRY_RUN=1 runs the same measurement code against local processes instead
# (needs a local throwaway redis-server at REDIS_ADDR, default localhost:6379):
# terraform/aws calls are replaced by restarting local gateways, and scaling
# Redis to 0 by stopping the local redis-server. Use it to check the script.
set -euo pipefail
cd "$(dirname "$0")/../.."
ROOT=$PWD
TF=deploy/terraform
BIN=experiments/.bin
DRY=${DRY_RUN:-0}
mkdir -p "$BIN"
go build -o "$BIN/" ./experiments/tools/loadgen

# Open-loop load keeps thousands of requests in flight while the queue holds
# them (150 rps x up to 30 s); macOS defaults to 256 open files.
ulimit -n 16384 2>/dev/null || ulimit -n "$(ulimit -Hn)" 2>/dev/null || true
if [ "$(ulimit -n)" != unlimited ] && [ "$(ulimit -n)" -lt 8192 ]; then
  echo "warning: only $(ulimit -n) open files allowed; Exp 5 at 3x load may report client errors (status 0)" >&2
fi

# ---------- infrastructure: real (terraform/aws) or DRY_RUN (local processes) ----------
LOCAL_PIDS=()
SUFFIX=aws
REDIS_FAULT_ACTIVE=0
cleanup() {
  if [ "$REDIS_FAULT_ACTIVE" = 1 ]; then redis_scale 1 || true; fi # never leave Redis at 0
  if [ "$DRY" = 1 ]; then stop_local; fi
}
trap cleanup EXIT
if [ "$DRY" = 1 ]; then
  SUFFIX=aws-dryrun # never mixed up with real AWS results (git-ignored)
  REDIS_ADDR=${REDIS_ADDR:-localhost:6379}
  RPORT=${REDIS_ADDR##*:}
  go build -o "$BIN/" ./cmd/gateway ./cmd/mockllm
  LOGDIR=$(mktemp -d)
fi
stop_local() { for p in "${LOCAL_PIDS[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null || true; done; LOCAL_PIDS=(); sleep 0.5; }

hcl_env() { # '{A="1",B="x"}' -> A=1 B=x
  python3 -c 'import re,sys; print(" ".join(f"{k}={v}" for k,v in re.findall(r"(\w+)\s*=\s*\"([^\"]*)\"", sys.argv[1])))' "$1"
}

# apply <nodes> <gateway_env HCL map> <mock_env HCL map>
apply() {
  echo "== apply: $1 gateway node(s), gateway_env=$2, mock_env=$3"
  if [ "$DRY" = 1 ]; then
    stop_local
    redis-cli -p "$RPORT" ping >/dev/null 2>&1 || redis-server --port "$RPORT" --save '' --daemonize yes >/dev/null
    redis-cli -p "$RPORT" flushall >/dev/null
    # shellcheck disable=SC2046
    env PORT=9300 $(hcl_env "$3") "$BIN/mockllm" >"$LOGDIR/mock.log" 2>&1 & LOCAL_PIDS+=($!)
    TARGET="" METRICS_URLS=""
    for ((i = 1; i <= $1; i++)); do
      # shellcheck disable=SC2046
      env PORT=$((8300 + i)) NODE_ID=dry$i REDIS_ADDR="$REDIS_ADDR" PROVIDER_URL=http://localhost:9300 $(hcl_env "$2") \
        "$BIN/gateway" >"$LOGDIR/gw$i.log" 2>&1 & LOCAL_PIDS+=($!)
      TARGET+="${TARGET:+,}http://localhost:$((8300 + i))"
      METRICS_URLS+="${METRICS_URLS:+,}http://localhost:$((8300 + i))/metrics"
    done
    for u in ${METRICS_URLS//,/ }; do curl -s --retry 50 --retry-connrefused --retry-delay 0 -o /dev/null "${u%/metrics}/healthz"; done
    return
  fi
  terraform -chdir="$TF" apply -auto-approve -input=false \
    -var "gateway_desired_count=$1" -var "gateway_env=$2" -var "mock_env=$3" >/dev/null
  for attempt in 1 2 3; do # a short network drop should not end the whole run
    deploy/aws.sh reset && break
    [ "$attempt" = 3 ] && exit 1
    echo "reset failed, retrying ($attempt/3)"; sleep 20
  done
  sleep 60 # the internal NLB needs about a minute for the new Redis (docs/aws.md)
  TARGET=$(terraform -chdir="$TF" output -raw alb_url)
  METRICS_URLS=$(deploy/aws.sh metrics-urls)
  local n; n=$(echo "$METRICS_URLS" | tr ',' '\n' | grep -c .)
  [ "$n" = "$1" ] || { echo "expected $1 gateway tasks, found $n metrics URLs" >&2; exit 1; }
  curl -s -o /dev/null --max-time 20 "$TARGET/healthz" || true # warm-up
}

# redis_scale <0|1>: the fault for Exp 4
redis_scale() {
  if [ "$DRY" = 1 ]; then
    if [ "$1" = 0 ]; then redis-cli -p "$RPORT" shutdown nosave >/dev/null 2>&1 || true
    else redis-server --port "$RPORT" --save '' --daemonize yes >/dev/null; fi
    return
  fi
  local cluster region
  cluster=$(terraform -chdir="$TF" output -raw cluster_name); region=$(terraform -chdir="$TF" output -raw region)
  AWS_PAGER="" aws ecs update-service --region "$region" --cluster "$cluster" --service redis --desired-count "$1" \
    --query 'service.desiredCount' --output text >/dev/null
}

# ---------- measurement helpers ----------
# snapshot FILE: every metric line from every gateway, summed by name
snapshot() {
  for u in ${METRICS_URLS//,/ }; do curl -s --max-time 5 "$u" || true; done |
    awk '/^llmgw_/ {a[$1]+=$2} END {for (k in a) print k, a[k]}' | sort >"$1"
}
# delta BEFORE AFTER NAME: change of one summed metric
delta() {
  python3 - "$1" "$2" "llmgw_$3" <<'PY'
import sys
def load(p):
    d = {}
    for line in open(p):
        k, v = line.rsplit(" ", 1); d[k] = float(v)
    return d
b, a, k = load(sys.argv[1]), load(sys.argv[2]), sys.argv[3]
print(f"{a.get(k, 0) - b.get(k, 0):.9g}")
PY
}
gauge_max() { # NAME: max of a gauge over the gateways (queue_depth is global, every node reports it)
  for u in ${METRICS_URLS//,/ }; do curl -s --max-time 5 "$u" || true; done |
    awk -v k="llmgw_$1" '$1==k && $2>m {m=$2} END {print m+0}'
}
loadgen() { "$BIN/loadgen" -nodes "$TARGET" "$@"; }
jget() { python3 -c 'import json,sys; v=json.loads(sys.argv[1]); [v:=v[k] for k in sys.argv[2:]]; print(v)' "$@" 2>/dev/null || echo 0; }

# ---------- Experiment 3 ----------
exp3() {
  local out=experiments/03-ratelimit/results/$SUFFIX; mkdir -p "$out/raw"
  local dur=${EXP3_DUR:-60}; local reps=${EXP3_REPS:-3}; local nodes_list=${EXP3_NODES:-1 2 4 8}
  local allowed=$((10 + 10 * dur))
  echo "backend,nodes,rep,offered_rps,duration_s,sent,admitted,allowed,over_admission_pct,limiter_check_us,p50_ms,p99_ms" >"$out/summary.csv"
  local mock='{RATE_LIMIT_RPS="0",LATENCY_MS_MEAN="20",LATENCY_MS_JITTER="5"}'
  for backend in local redis; do
    for n in $nodes_list; do
      apply "$n" "{RATELIMIT_BACKEND=\"$backend\",RATE_LIMIT_PER_MIN=\"600\",RATE_LIMIT_BURST=\"10\",QUEUE_ENABLED=\"false\",CACHE_ENABLED=\"false\",TEAM_BUDGETS=\"\",TEAM_BUDGET_USD=\"0\"}" "$mock"
      for rep in $(seq 1 "$reps"); do
        sleep 3 # buckets refill to their burst between repeats
        snapshot /tmp/exp3.before
        local s; s=$(loadgen -shape "100:${dur}s" -keys 1 -out "$out/raw/${backend}-n${n}-r${rep}")
        snapshot /tmp/exp3.after
        local adm sum cnt; adm=$(jget "$s" codes 200)
        sum=$(delta /tmp/exp3.before /tmp/exp3.after ratelimit_check_seconds_sum)
        cnt=$(delta /tmp/exp3.before /tmp/exp3.after ratelimit_check_seconds_count)
        python3 -c "
a=$adm; al=$allowed; s=$sum; c=$cnt
print(f'$backend,$n,$rep,100,$dur,$(jget "$s" sent),{a},{al},{(a-al)/al*100:.1f},{(s/c*1e6 if c else 0):.1f},$(jget "$s" p50_ms),$(jget "$s" p99_ms)')" | tee -a "$out/summary.csv"
      done
    done
  done
}

# ---------- Experiment 5 ----------
exp5() {
  local out=experiments/05-queueing/results/$SUFFIX; mkdir -p "$out/raw" "$out/timeline"
  local dur=${EXP5_DUR:-60}; local loads=${EXP5_LOADS:-25 50 75 100 150}
  echo "run,config,shape,rep,sent,success_pct,client_429,client_503_full,client_504_timeout,other_errors,p50_ms,p95_ms,p99_ms,upstream_429,max_queue_depth" >"$out/summary.csv"
  local mock='{RATE_LIMIT_RPS="50",LATENCY_MS_MEAN="800",LATENCY_MS_JITTER="300"}'
  local base='PROVIDER_RPS="45",QUEUE_WAIT_TIMEOUT_MS="30000",RATE_LIMIT_PER_MIN="600000",RATE_LIMIT_BURST="100000",CACHE_ENABLED="false",TEAM_BUDGETS="",TEAM_BUDGET_USD="0"'
  run5() { # name cfg shape
    local name=$1 cfg=$2 shape=$3
    for _ in $(seq 1 45); do [ "$(gauge_max queue_depth)" = 0 ] && break; sleep 2; done # previous backlog drained
    snapshot /tmp/exp5.before
    ( t=0; echo "t_s,queue_depth"; while true; do echo "$t,$(gauge_max queue_depth)"; sleep 2; t=$((t + 2)); done ) \
      >"$out/timeline/$name-depth.csv" & local sampler=$!
    local s; s=$(loadgen -shape "$shape" -keys 50 -timeout 60s -out "$out/raw/$name")
    kill $sampler 2>/dev/null; wait $sampler 2>/dev/null || true
    snapshot /tmp/exp5.after
    local up depth; up=$(delta /tmp/exp5.before /tmp/exp5.after upstream_429_total)
    depth=$(tail -n +2 "$out/timeline/$name-depth.csv" | cut -d, -f2 | sort -n | tail -1)
    python3 - "$s" "$name" "$cfg" "$shape" "$up" "${depth:-0}" <<'PY' | tee -a "$out/summary.csv"
import json, sys
s = json.loads(sys.argv[1]); name, cfg, shape, up, depth = sys.argv[2:]
c = s["codes"]
print(",".join(map(str, [name, cfg, shape.replace(",", "+"), 1, s["sent"], f'{s["success_pct"]:.1f}', c.get("429", 0),
      c.get("503", 0), c.get("504", 0), c.get("502", 0) + c.get("0", 0), round(s["p50_ms"]), round(s["p95_ms"]),
      round(s["p99_ms"]), int(float(up)), int(float(depth))])))
PY
  }
  for cfg in off on1000 on100; do
    case $cfg in
      off) q='QUEUE_ENABLED="false"' ;;
      on1000) q='QUEUE_ENABLED="true",QUEUE_MAX="1000"' ;;
      on100) q='QUEUE_ENABLED="true",QUEUE_MAX="100"' ;;
    esac
    apply 2 "{$base,$q}" "$mock"
    for rps in $loads; do run5 "$cfg-${rps}rps" "$cfg" "$rps:${dur}s"; done
    if [ "$cfg" != on100 ] && [ "${EXP5_BURSTS:-1}" = 1 ]; then
      run5 "$cfg-shortburst" "$cfg" "150:5s,25:55s"
      run5 "$cfg-burst" "$cfg" "150:20s,25:40s"
    fi
  done
}

# ---------- Experiment 4 ----------
exp4() {
  local out=experiments/04-redis-failure/results/$SUFFIX; mkdir -p "$out/raw"
  local len=${EXP4_LEN:-180} down_at=${EXP4_DOWN_AT:-30} up_at=${EXP4_UP_AT:-90}
  echo "length_s=$len down_at_s=$down_at up_at_s=$up_at" >"$out/fault.txt" # read by charts.py
  echo "fault,fail_mode,sent,admitted,allowed_by_limit,let_through_during_fault,rejected_503,rejected_429,p99_ms,max_latency_ms,recovered_s_after_up" >"$out/summary.csv"
  for mode in open closed; do
    apply 2 "{RATELIMIT_BACKEND=\"redis\",RATELIMIT_FAIL_MODE=\"$mode\",RATE_LIMIT_PER_MIN=\"600\",RATE_LIMIT_BURST=\"10\",QUEUE_ENABLED=\"false\",CACHE_ENABLED=\"false\",BUDGET_BACKEND=\"memory\"}" \
      '{RATE_LIMIT_RPS="0",LATENCY_MS_MEAN="20",LATENCY_MS_JITTER="5"}'
    local name="down-$mode"
    REDIS_FAULT_ACTIVE=1
    ( sleep "$down_at"; redis_scale 0; sleep $((up_at - down_at)); redis_scale 1 ) & local fault=$!
    local s; s=$(loadgen -shape "50:${len}s" -keys 1 -out "$out/raw/$name")
    wait $fault || true
    REDIS_FAULT_ACTIVE=0
    python3 - "$s" "$out/raw/$name.csv" "$mode" "$len" "$down_at" "$up_at" <<'PY' | tee -a "$out/summary.csv"
import csv, json, sys
s = json.loads(sys.argv[1]); rows = list(csv.DictReader(open(sys.argv[2])))
mode, length, down, up = sys.argv[3], *map(int, sys.argv[4:])
admitted = sum(r["status"] == "200" for r in rows)
during = sum(r["status"] == "200" and down * 1000 <= int(r["start_ms"]) < up * 1000 for r in rows)
per = {}
for r in rows:
    t = int(r["start_ms"]) // 1000
    d = per.setdefault(t, {"200": 0, "429": 0, "503": 0})
    if r["status"] in d: d[r["status"]] += 1
# recovered: first second after Redis is scaled back up where the limit holds again (429s, no 503, <= 15 admitted)
rec = next((t - up for t in range(up, length) if per.get(t, {}).get("429", 0) > 0 and per[t]["503"] == 0
            and per[t]["200"] <= 15), "")
c = s["codes"]
print(",".join(map(str, ["down", mode, s["sent"], admitted, 10 + 10 * length, during, c.get("503", 0), c.get("429", 0),
      round(s["p99_ms"]), round(max(float(r["latency_ms"]) for r in rows)), rec])))
PY
  done
}

case "${1:-}" in
  exp3) exp3 ;;
  exp4) exp4 ;;
  exp5) exp5 ;;
  all) exp3; exp5; exp4 ;;
  *) sed -n '2,20p' "$0"; exit 1 ;;
esac
[ "$DRY" = 1 ] || echo "== done. Remember: terraform -chdir=$TF destroy"
