#!/usr/bin/env bash
# Experiment 7 — horizontal scaling and autoscaling on ECS (owner: Kanad, #23).
#
#   experiments/07-scaling/run.sh partA   fixed 1, 2, 4, 8 gateway tasks; raise the load until it breaks (~45 min)
#   experiments/07-scaling/run.sh partB   autoscaling 1-8 tasks: low load, step up, hold, drop (~40 min)
#   experiments/07-scaling/run.sh all     partA then partB (partB sizes its load from partA's 1-node capacity)
#
# Measures the gateway itself, not the provider, the cache or the limits:
#   mock     no provider limit, 50 ± 10 ms latency, 1 vCPU (one mock must never be the bottleneck)
#   gateway  queue off (no shared 45 rps pacer), cache off (the load generator sends no_cache and a
#            unique prompt per request), per-key limit far above the load over 50 keys, no budget caps.
#            The rate limiter and the budget still run against Redis on every request: the real
#            per-request Redis work. Gateway tasks keep the default 0.25 vCPU / 512 MB.
#   redis    1 vCPU
# Load: the open-loop generator (experiments/tools/loadgen) from this machine to the ALB.
#
# Needs: the stack deployed (docs/aws.md), fresh Learner Lab credentials, Go, python3.
# Results: experiments/07-scaling/results/aws/ (per-request rows gzipped in raw/).
# Tables and charts: python3 experiments/07-scaling/analyze.py
# A load step passes if at most ERR_MAX % of requests fail and p99 <= P99_MAX ms; the highest
# passing step is the "maximum sustainable throughput".
# Knobs (env): NODES ("1 2 4 8"), STEP_S (30 s per step), START1 / MAX1 (1-node ramp: 50 rps, x1.5 per
#   step up to 2000), FRACTIONS (multiples of N x one node's capacity tried for N > 1), ERR_MAX (1),
#   P99_MAX (1000), C1 (one node's capacity in rps: skips the 1-node ramp, or sizes partB without partA),
#   B_LOW_S / B_HIGH_S / B_DROP_S (partB phases: 180 / 600 / 1200 s).
# When done: terraform -chdir=deploy/terraform destroy
#
# DRY_RUN=1 runs the same code against local processes (needs Redis at localhost:6379, e.g.
# `docker compose up -d redis`): terraform/aws calls become local gateway restarts, and partB
# records a constant task count. Results go to the git-ignored results/aws-dryrun/.
set -euo pipefail
cd "$(dirname "$0")/../.."
TF=deploy/terraform
BIN=experiments/.bin
DRY=${DRY_RUN:-0}
SUFFIX=aws
[ "$DRY" = 1 ] && SUFFIX=aws-dryrun
OUT=experiments/07-scaling/results/$SUFFIX
mkdir -p "$BIN" "$OUT/raw"
go build -o "$BIN/" ./experiments/tools/loadgen
[ "$DRY" = 1 ] && go build -o "$BIN/" ./cmd/gateway ./cmd/mockllm

NODES=${NODES:-1 2 4 8}
STEP_S=${STEP_S:-30}
START1=${START1:-50}
MAX1=${MAX1:-2000}
FRACTIONS=${FRACTIONS:-0.5 0.75 0.9 1.0 1.1 1.25 1.5}
ERR_MAX=${ERR_MAX:-1}
P99_MAX=${P99_MAX:-1000}
TIMEOUT=${TIMEOUT:-10s}

# Open loop: every request in flight holds a socket. macOS defaults to 256.
ulimit -n 16384 2>/dev/null || ulimit -n "$(ulimit -Hn)" 2>/dev/null || true

# Settings that isolate the gateway (see the header). HCL maps for terraform -var.
MOCK_ENV='{RATE_LIMIT_RPS="0",LATENCY_MS_MEAN="50",LATENCY_MS_JITTER="10"}'
GW_ENV='{QUEUE_ENABLED="false",CACHE_ENABLED="false",RATE_LIMIT_PER_MIN="60000000",RATE_LIMIT_BURST="1000000",TEAM_BUDGETS="",TEAM_BUDGET_USD="0"}'
SIZES=(-var mock_cpu=1024 -var mock_memory=2048 -var redis_cpu=1024 -var redis_memory=2048)

now() { python3 -c 'import time; print(f"{time.time():.3f}")'; }

# ---------- infrastructure: real (terraform/aws) or DRY_RUN (local processes) ----------
LOCAL_PIDS=()
stop_local() {
  for p in "${LOCAL_PIDS[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null || true; done
  for p in "${LOCAL_PIDS[@]:-}"; do [ -n "$p" ] && wait "$p" 2>/dev/null || true; done
  LOCAL_PIDS=()
}
SAMPLER=""
stop_sampler() {
  [ -n "$SAMPLER" ] || return 0
  kill "$SAMPLER" 2>/dev/null || true
  wait "$SAMPLER" 2>/dev/null || true
  SAMPLER=""
}
cleanup() {
  stop_sampler
  [ "$DRY" = 1 ] && stop_local
  return 0
}
trap cleanup EXIT

hcl_env() { # '{A="1",B="x"}' -> A=1 B=x
  python3 -c 'import re,sys; print(" ".join(f"{k}={v}" for k,v in re.findall(r"(\w+)\s*=\s*\"([^\"]*)\"", sys.argv[1])))' "$1"
}

# apply <nodes> <autoscaling true|false> [extra terraform -var ...]
apply() {
  local n=$1 auto=$2; shift 2
  echo "== apply: $n gateway task(s), autoscaling=$auto"
  if [ "$DRY" = 1 ]; then
    stop_local
    docker compose exec -T redis redis-cli flushall >/dev/null
    # shellcheck disable=SC2046
    env PORT=9400 $(hcl_env "$MOCK_ENV") "$BIN/mockllm" >/dev/null 2>&1 &
    LOCAL_PIDS+=($!)
    TARGET=""
    for ((i = 1; i <= n; i++)); do
      # shellcheck disable=SC2046
      env PORT=$((8400 + i)) NODE_ID=dry$i REDIS_ADDR=localhost:6379 PROVIDER_URL=http://localhost:9400 $(hcl_env "$GW_ENV") \
        "$BIN/gateway" >/dev/null 2>&1 &
      LOCAL_PIDS+=($!)
      TARGET+="${TARGET:+,}http://localhost:$((8400 + i))"
    done
    for u in ${TARGET//,/ }; do curl -s --retry 50 --retry-connrefused --retry-delay 0 -o /dev/null "$u/healthz"; done
    return
  fi
  terraform -chdir="$TF" apply -auto-approve -input=false "${SIZES[@]}" \
    -var "gateway_desired_count=$n" -var "enable_autoscaling=$auto" \
    -var "gateway_env=$GW_ENV" -var "mock_env=$MOCK_ENV" "$@" >/dev/null
  CLUSTER=$(terraform -chdir="$TF" output -raw cluster_name)
  REGION=$(terraform -chdir="$TF" output -raw region)
  for attempt in 1 2 3; do # a short network drop should not end the whole run
    deploy/aws.sh reset >/dev/null && break
    [ "$attempt" = 3 ] && exit 1
    echo "reset failed, retrying ($attempt/3)"
    sleep 20
  done
  sleep 60 # the internal NLB needs about a minute for the new Redis (docs/aws.md)
  TARGET=$(terraform -chdir="$TF" output -raw alb_url)
  local running
  running=$(aws_q ecs describe-services --cluster "$CLUSTER" --services gateway --query 'services[0].runningCount')
  if [ "$auto" = true ]; then # the autoscaler may already have moved the count; Part B records it from here
    [ "$running" -ge 1 ] || { echo "no gateway task running" >&2; exit 1; }
  else
    [ "$running" = "$n" ] || { echo "expected $n gateway tasks, found $running" >&2; exit 1; }
  fi
  for _ in 1 2 3 4 5; do curl -s -o /dev/null --max-time 20 "$TARGET/healthz" || true; done # warm-up
}

# Set after the first apply (the stack may not exist before it).
CLUSTER=""
REGION=""
aws_q() { AWS_PAGER="" aws --region "$REGION" --output text "$@"; }

# cpu <service> <from epoch> <to epoch>: "avg,busiest" CPU % of an ECS service over the window
# (CloudWatch, 1-minute points): the highest average across the service's tasks, and the
# highest single task. CloudWatch publishes a few minutes late, so call it well after the window.
cpu() {
  [ "$DRY" = 1 ] && { echo ","; return; }
  local from to
  from=$(python3 -c "import datetime as d,sys; print(d.datetime.fromtimestamp(float(sys.argv[1])-45, d.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ'))" "$2")
  to=$(python3 -c "import datetime as d,sys; print(d.datetime.fromtimestamp(float(sys.argv[1]), d.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ'))" "$3")
  aws_q cloudwatch get-metric-statistics --namespace AWS/ECS --metric-name CPUUtilization \
    --dimensions Name=ClusterName,Value="$CLUSTER" Name=ServiceName,Value="$1" \
    --start-time "$from" --end-time "$to" --period 60 --statistics Average Maximum \
    --query '[max(Datapoints[].Average), max(Datapoints[].Maximum)]' 2>/dev/null |
    awk '{ for (i = 1; i <= 2; i++) v[i] = ($i == "None" || $i == "") ? "" : sprintf("%.0f", $i); print v[1] "," v[2] }'
}

# step <nodes> <rps>: one load step; appends to partA_steps.csv; returns 0 if it met ERR_MAX and P99_MAX
step() {
  local n=$1 rps=$2 s line
  s=$("$BIN/loadgen" -nodes "$TARGET" -shape "$rps:${STEP_S}s" -keys 50 -timeout "$TIMEOUT" -out "$OUT/raw/A-n$n-${rps}rps")
  gzip -9f "$OUT/raw/A-n$n-${rps}rps.csv" # per-request rows: ~5x smaller in git
  line=$(python3 - "$s" "$n" "$rps" "$STEP_S" "$ERR_MAX" "$P99_MAX" <<'PY'
import json, sys
s = json.loads(sys.argv[1]); n, rps, dur = int(sys.argv[2]), int(sys.argv[3]), float(sys.argv[4])
err_max, p99_max = float(sys.argv[5]), float(sys.argv[6])
c = s["codes"]; ok = c.get("200", 0); sent = s["sent"]
err_pct = 100 - s["success_pct"] if sent else 100
other = ";".join(f"{k}x{v}" for k, v in sorted(c.items()) if k != "200")
verdict = "pass" if err_pct <= err_max and s["p99_ms"] <= p99_max else "fail"
print(",".join(map(str, [n, rps, sent, f"{sent / dur:.1f}", f"{ok / dur:.1f}", f'{s["success_pct"]:.2f}',
      round(s["p50_ms"]), round(s["p95_ms"]), round(s["p99_ms"]), other or "-", verdict])))
PY
)
  echo "$line" | tee -a "$OUT/partA_steps.csv"
  [ "${line##*,}" = pass ]
}

# ---------- Part A: fixed node counts ----------
# ramp1: one node's capacity. Grow the load 1.5x per step until a step fails, then
# try 4 evenly spaced rates between the last pass and the first failure (~10% resolution).
# Sets best and fail (declared local in partA).
ramp1() {
  local r=$START1
  while [ "$r" -le "$MAX1" ]; do
    if step 1 "$r"; then best=$r; else fail=$r; break; fi
    sleep 10 # let requests still in flight finish
    r=$(python3 -c "print(round($r * 1.5))")
  done
  [ -n "$best" ] && [ -n "$fail" ] || return 0
  for r in $(python3 -c "b, f = $best, $fail; print(' '.join(str(round(b + (f - b) * k / 5)) for k in range(1, 5)))"); do
    sleep 10
    if step 1 "$r"; then best=$r; else fail=$r; break; fi
  done
}

# Every setting of the run, for RESULTS.md.
write_config() {
  printf '%s\n' "date=$(date -u +%Y-%m-%dT%H:%M:%SZ)" "where=$SUFFIX" "gateway_env=$GW_ENV" "mock_env=$MOCK_ENV" \
    "sizes=gateway 256 cpu/512 MB (default), ${SIZES[*]}" "step_s=$STEP_S" "err_max_pct=$ERR_MAX" \
    "p99_max_ms=$P99_MAX" "client_timeout=$TIMEOUT" "keys=50" "fractions=$FRACTIONS" "start1=$START1" "max1=$MAX1" >"$1"
}

partA() {
  write_config "$OUT/partA_config.txt"
  echo "nodes,offered_rps,sent,achieved_rps,ok_rps,success_pct,p50_ms,p95_ms,p99_ms,errors,verdict" >"$OUT/partA_steps.csv"
  local windows="" c1=${C1:-} # set C1 to skip the 1-node ramp
  for n in $NODES; do
    apply "$n" false
    local best="" fail="" t0 t1
    t0=$(now)
    if [ "$n" = 1 ] && [ -z "$c1" ]; then
      ramp1
      c1=${best:-$START1}
    else # around N x one node's capacity: linear scaling would pass 1.0
      [ -n "$c1" ] || { echo "start NODES with 1, or set C1=<one node's capacity in rps>" >&2; exit 1; }
      for f in $FRACTIONS; do
        local rps
        rps=$(python3 -c "print(max(1, round($n * $c1 * $f)))")
        if step "$n" "$rps"; then best=$rps; else fail=$rps; break; fi
        sleep 10
      done
    fi
    t1=$(now)
    windows+="$n,${best:-0},${fail:--},$t0,$t1 "
  done
  # CPU per node count, read once CloudWatch has published the last window.
  [ "$DRY" = 1 ] || { echo "== waiting 3 min for CloudWatch CPU data"; sleep 180; }
  echo "nodes,max_sustainable_rps,first_failing_rps,cpu_gateway_avg,cpu_gateway_busiest_task,cpu_redis_avg,cpu_redis_max,cpu_mock_avg,cpu_mock_max,t0_epoch,t1_epoch" \
    >"$OUT/partA_capacity.csv"
  for w in $windows; do
    local t0 t1
    t0=$(echo "$w" | cut -d, -f4)
    t1=$(echo "$w" | cut -d, -f5)
    echo "$(echo "$w" | cut -d, -f1-3),$(cpu gateway "$t0" "$t1"),$(cpu redis "$t0" "$t1"),$(cpu mockllm "$t0" "$t1"),$t0,$t1" |
      tee -a "$OUT/partA_capacity.csv"
  done
}

# ---------- Part B: autoscaling ----------
# sample <file> <t0>: every 10 s, desired/running/pending tasks and healthy ALB targets
sample() {
  local f=$1 t0=$2 tg=""
  echo "t_s,desired,running,pending,healthy_targets" >"$f"
  [ "$DRY" = 1 ] || tg=$(aws_q elbv2 describe-target-groups --names "$(terraform -chdir="$TF" output -raw cluster_name)-gw" \
    --query 'TargetGroups[0].TargetGroupArn')
  while true; do
    local t row healthy
    t=$(python3 -c "import time; print(round(time.time() - $t0))")
    if [ "$DRY" = 1 ]; then
      row="1,1,0"; healthy=1
    else
      row=$(aws_q ecs describe-services --cluster "$CLUSTER" --services gateway \
        --query 'services[0].[desiredCount,runningCount,pendingCount]' 2>/dev/null | tr '\t' ',') || row=",,"
      healthy=$(aws_q elbv2 describe-target-health --target-group-arn "$tg" \
        --query "length(TargetHealthDescriptions[?TargetHealth.State=='healthy'])" 2>/dev/null) || healthy=""
    fi
    echo "$t,$row,$healthy" >>"$f"
    sleep 10
  done
}

partB() {
  local c1=${C1:-}
  [ -z "$c1" ] && [ -f "$OUT/partA_capacity.csv" ] && c1=$(awk -F, '$1==1 {print $2}' "$OUT/partA_capacity.csv")
  [ -n "$c1" ] && [ "$c1" != 0 ] || { echo "partB needs one node's capacity: run partA first or set C1=<rps>" >&2; exit 1; }
  # Load and target as multiples of one task's capacity C1. The target is in requests per MINUTE
  # (the ALB metric's unit). The ALB only counts requests that reach it: in the first attempt
  # (surge 3x C1, target 0.5x C1) the overloaded task slowed down, client connections piled up
  # on the load generator, most requests never reached the ALB, the per-task count stayed under
  # the target and nothing scaled (results/aws/partB_attempt1/). So: a smaller surge, and a target
  # well under what even an overloaded task still serves. Expect ~1.5 / 0.25 = 6 tasks.
  local low high target
  low=$(python3 -c "print(max(1, round($c1 * ${B_LOW_X:-0.2})))")
  high=$(python3 -c "print(round($c1 * ${B_HIGH_X:-1.5}))")
  target=$(python3 -c "print(round($c1 * ${B_TARGET_X:-0.25} * 60))")
  local lo_s=${B_LOW_S:-180} hi_s=${B_HIGH_S:-600} dn_s=${B_DROP_S:-1200}
  apply 1 true -var autoscaling_min=1 -var autoscaling_max=8 -var scaling_metric=requests \
    -var "requests_per_target=$target" -var scale_out_cooldown=60 -var scale_in_cooldown=120
  write_config "$OUT/partB_config.txt"
  printf '%s\n' "c1_rps=$c1" "low_rps=$low" "high_rps=$high" "requests_per_target_per_min=$target" \
    "autoscaling=min 1, max 8, ALBRequestCountPerTarget, scale-out cooldown 60 s, scale-in cooldown 120 s" \
    "low_s=$lo_s" "high_s=$hi_s" "drop_s=$dn_s" "step_up_at_s=$lo_s" "step_down_at_s=$((lo_s + hi_s))" \
    "client_timeout_b=5s" >>"$OUT/partB_config.txt"
  echo "== partB: ${low} rps for ${lo_s}s, ${high} rps for ${hi_s}s, ${low} rps for ${dn_s}s; target ${target} req/min per task"
  local t0
  t0=$(now)
  echo "t0_epoch=$t0" >>"$OUT/partB_config.txt"
  sample "$OUT/partB_tasks.csv" "$t0" &
  SAMPLER=$!
  "$BIN/loadgen" -nodes "$TARGET" -shape "$low:${lo_s}s,$high:${hi_s}s,$low:${dn_s}s" -keys 50 -timeout 5s \
    -out "$OUT/raw/B-autoscaling" >"$OUT/partB_summary.json"
  gzip -9f "$OUT/raw/B-autoscaling.csv"
  stop_sampler
  if [ "$DRY" != 1 ]; then # AWS's own record of every scaling decision, with timestamps
    aws_q application-autoscaling describe-scaling-activities --service-namespace ecs \
      --resource-id "service/$CLUSTER/gateway" --output json \
      --query 'ScalingActivities[].{start:StartTime,end:EndTime,status:StatusCode,cause:Cause,description:Description}' \
      >"$OUT/partB_activities.json"
  fi
  cat "$OUT/partB_summary.json"
}

case "${1:-}" in
  partA) partA ;;
  partB) partB ;;
  all) partA; partB ;;
  *) sed -n '2,/^set -euo/p' "$0" | sed '$d'; exit 1 ;;
esac
echo "== done: $OUT. Charts: python3 experiments/07-scaling/analyze.py$([ "$DRY" = 1 ] && echo ' --dry')"
[ "$DRY" = 1 ] || echo "== Remember: terraform -chdir=$TF destroy"
