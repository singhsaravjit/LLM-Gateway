#!/usr/bin/env bash
# Experiments 1 and 2 on the AWS stack (docs/aws.md), one setting at a time.
#
#   experiments/aws/run-exp1-2.sh exp1     caching: 2 and 4 nodes, shared Redis vs per-node memory, TTLs
#   experiments/aws/run-exp1-2.sh exp2     coalescing bursts: off / local / redis on 1, 2 and 4 nodes
#   experiments/aws/run-exp1-2.sh all
#
# Needs: the stack deployed (terraform apply done), fresh Learner Lab credentials,
# your IP in metrics_allowed_cidrs (deploy/terraform/terraform.tfvars), Locust.
# Each setting change is a `terraform apply` (rolling restart, about 2 minutes),
# then `deploy/aws.sh reset` so Redis is empty and counters start at zero.
# Results go to experiments/01-caching/results/aws_* and experiments/02-coalescing/results/aws_*.
# When done: terraform -chdir=deploy/terraform destroy
set -euo pipefail
cd "$(dirname "$0")/../.."
TF=deploy/terraform

# apply <nodes> <gateway_env HCL map> <mock_env HCL map>
apply() {
  echo "== apply: $1 gateway node(s), gateway_env=$2, mock_env=$3"
  terraform -chdir="$TF" apply -auto-approve -input=false \
    -var "gateway_desired_count=$1" -var "gateway_env=$2" -var "mock_env=$3" >/dev/null
  # retry: a short network drop between the laptop and AWS should not end the whole run
  for attempt in 1 2 3; do
    deploy/aws.sh reset && break
    [ "$attempt" = 3 ] && exit 1
    echo "reset failed, retrying ($attempt/3)"; sleep 20
  done
  sleep 60 # the internal NLB needs about a minute for the new Redis (docs/aws.md)
  export TARGET METRICS_URLS
  TARGET=$(terraform -chdir="$TF" output -raw alb_url)
  METRICS_URLS=$(deploy/aws.sh metrics-urls)
  # warm-up request, so the first measured request is not a cold connection
  curl -s -o /dev/null --max-time 20 "$TARGET/healthz" || true
}

exp1() {
  # Only the cache changes: no per-key limit, no queue, no budgets, no provider limit.
  local mock='{RATE_LIMIT_RPS="0"}'
  local base='RATE_LIMIT_PER_MIN="1000000",RATE_LIMIT_BURST="100000",QUEUE_ENABLED="false",TEAM_BUDGETS="",TEAM_BUDGET_USD="0"'
  for nodes in 2 4; do
    apply "$nodes" "{$base,CACHE_TTL_SECONDS=\"300\",CACHE_BACKEND=\"redis\"}" "$mock"
    experiments/01-caching/run.sh "aws_n${nodes}_redis_ttl300" CACHE_TTL_SECONDS=300
    if [ "$nodes" = 2 ]; then
      deploy/aws.sh reset >/dev/null; sleep 60; METRICS_URLS=$(deploy/aws.sh metrics-urls)
      experiments/01-caching/run.sh aws_n2_cache_off NO_CACHE=1
      deploy/aws.sh reset >/dev/null; sleep 60; METRICS_URLS=$(deploy/aws.sh metrics-urls)
      experiments/01-caching/run.sh aws_n2_worst_unique UNIQUE_PROMPTS=1
      apply 2 "{$base,CACHE_TTL_SECONDS=\"30\",CACHE_BACKEND=\"redis\"}" "$mock"
      experiments/01-caching/run.sh aws_n2_redis_ttl30 CACHE_TTL_SECONDS=30
    fi
    # Same TTL, but each node keeps its own in-memory cache: what sharing buys.
    apply "$nodes" "{$base,CACHE_TTL_SECONDS=\"300\",CACHE_BACKEND=\"memory\"}" "$mock"
    experiments/01-caching/run.sh "aws_n${nodes}_memory_ttl300" CACHE_TTL_SECONDS=300
  done
}

exp2() {
  # Default stack settings (queue on, provider limit 50 rps, pacer 45 rps), like the local runs.
  for nodes in 1 2 4; do
    for mode in off local redis; do
      apply "$nodes" "{CACHE_COALESCE=\"$mode\"}" '{}'
      MODE=$mode NODES=$nodes experiments/02-coalescing/run.sh
    done
  done
}

case "${1:-}" in
  exp1) exp1 ;;
  exp2) exp2 ;;
  all) exp1; exp2 ;;
  *) sed -n '2,13p' "$0"; exit 1 ;;
esac
echo "== done. Remember: terraform -chdir=$TF destroy"
