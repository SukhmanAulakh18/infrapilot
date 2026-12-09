#!/usr/bin/env bash
# Runs Redis integration tests against a throwaway container from a redis image
# ALREADY on this machine (no download). Removed afterwards. Port 56379.
set -euo pipefail
IMAGE="${REDIS_IMAGE:-redis:7.4-alpine}"
NAME=infrapilot-test-redis
PORT=56379
docker image inspect "$IMAGE" >/dev/null 2>&1 || { echo "image $IMAGE not present locally; set REDIS_IMAGE or pull it"; exit 1; }
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --rm --name "$NAME" -p 127.0.0.1:$PORT:6379 "$IMAGE" >/dev/null
trap 'docker rm -f "$NAME" >/dev/null 2>&1 || true' EXIT
for i in $(seq 1 40); do
  docker exec "$NAME" redis-cli ping 2>/dev/null | grep -q PONG && break
  sleep 0.25
done
export INFRAPILOT_TEST_REDIS_ADDR="127.0.0.1:$PORT"
go test -p 1 -race -count=1 -tags integration ./internal/redisstore/... ./internal/lock/... "$@"
