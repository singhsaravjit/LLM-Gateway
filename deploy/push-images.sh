#!/usr/bin/env bash
# Build the gateway and mock LLM images and push them to ECR (issue #22).
#
#   deploy/push-images.sh                # push :latest and :<git sha>
#   TAG=exp7 deploy/push-images.sh       # push :exp7 and :<git sha>
#   REDEPLOY=1 deploy/push-images.sh     # also restart the ECS services on the new images
#
# Needs: Docker running, AWS credentials in ~/.aws/credentials, and the ECR
# repositories created first (terraform apply in deploy/terraform).
# Builds linux/amd64 images, also on Apple Silicon Macs, to match the
# X86_64 Fargate tasks.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TF="$ROOT/deploy/terraform"
TAG="${TAG:-latest}"
SHA="$(git -C "$ROOT" rev-parse --short HEAD)"

region="$(terraform -chdir="$TF" output -raw region 2>/dev/null || echo "${AWS_REGION:-us-east-1}")"
repos="$(terraform -chdir="$TF" output -json ecr_repository_urls)"
registry="$(echo "$repos" | python3 -c 'import json,sys; print(next(iter(json.load(sys.stdin).values())).split("/")[0])')"

echo "== logging in to $registry"
aws ecr get-login-password --region "$region" | docker login --username AWS --password-stdin "$registry" >/dev/null

for app in gateway mockllm; do
  repo="$(echo "$repos" | python3 -c "import json,sys; print(json.load(sys.stdin)['$app'])")"
  echo "== building $app ($repo:$TAG, :$SHA)"
  docker build --platform linux/amd64 --build-arg APP="$app" -t "$repo:$TAG" -t "$repo:$SHA" "$ROOT"
  for tag in "$TAG" "$SHA"; do
    # ECR uploads occasionally drop with "EOF"; a retry almost always works.
    for attempt in 1 2 3; do
      docker push "$repo:$tag" && break
      [ "$attempt" = 3 ] && exit 1
      echo "push failed, retrying ($attempt/3)"
      sleep 5
    done
  done
done

if [ "${REDEPLOY:-0}" = 1 ]; then
  cluster="$(terraform -chdir="$TF" output -raw cluster_name)"
  for svc in gateway mockllm; do
    echo "== restarting $svc on the new image"
    aws ecs update-service --region "$region" --cluster "$cluster" --service "$svc" \
      --force-new-deployment --query 'service.serviceName' --output text
  done
fi
echo "done: images tagged $TAG and $SHA"
