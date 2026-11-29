#!/usr/bin/env bash
# Helpers for experiments on the AWS stack (see docs/aws.md).
#
#   deploy/aws.sh status         running/desired tasks per service
#   deploy/aws.sh metrics-urls   every gateway task's /metrics, comma separated
#                                (for METRICS_URLS; needs your IP in metrics_allowed_cidrs)
#   deploy/aws.sh reset          restart Redis (comes back empty) and then the gateways
#                                (counters back to zero), and wait until all is healthy
#
# Reads the cluster name and region from `terraform output`, so run it after apply.
set -euo pipefail

TF="$(cd "$(dirname "$0")" && pwd)/terraform"
export AWS_PAGER=""
CLUSTER="$(terraform -chdir="$TF" output -raw cluster_name)"
export AWS_REGION="$(terraform -chdir="$TF" output -raw region)"

status() {
  aws ecs describe-services --cluster "$CLUSTER" --services gateway mockllm redis \
    --query 'services[].[serviceName,runningCount,desiredCount]' --output text |
    awk 'BEGIN{print "service\trunning\tdesired"} {print}'
}

metrics_urls() {
  local tasks enis ips
  tasks="$(aws ecs list-tasks --cluster "$CLUSTER" --service-name gateway --desired-status RUNNING \
    --query 'taskArns' --output text)"
  [ -z "$tasks" ] && { echo "no running gateway tasks" >&2; exit 1; }
  # shellcheck disable=SC2086
  enis="$(aws ecs describe-tasks --cluster "$CLUSTER" --tasks $tasks \
    --query "tasks[].attachments[].details[?name=='networkInterfaceId'].value" --output text)"
  # shellcheck disable=SC2086
  ips="$(aws ec2 describe-network-interfaces --network-interface-ids $enis \
    --query 'NetworkInterfaces[].Association.PublicIp' --output text)"
  echo "$ips" | tr -s '[:space:]' '\n' | sed '/^$/d; s|.*|http://&:8080/metrics|' | paste -sd, -
}

reset() {
  # Redis keeps everything in memory only, so a new task starts empty.
  # Restart it first, then the gateways, so they connect to the new Redis.
  for svc in redis gateway; do
    echo "== restarting $svc"
    aws ecs update-service --cluster "$CLUSTER" --service "$svc" --force-new-deployment \
      --query 'service.serviceName' --output text >/dev/null
    aws ecs wait services-stable --cluster "$CLUSTER" --services "$svc"
  done
  echo "== done; wait ~1 minute before measuring (the internal load balancer is still adding the new Redis)"
  status
}

case "${1:-}" in
  status) status ;;
  metrics-urls) metrics_urls ;;
  reset) reset ;;
  *) sed -n '2,10p' "$0"; exit 1 ;;
esac
