#!/usr/bin/env bash
# Runs the Postgres integration tests against a throwaway container made from
# a postgres image that is ALREADY on this machine (no download). The container
# is removed afterwards. Port 55432 avoids clashing with other databases.
set -euo pipefail
IMAGE="${PG_IMAGE:-postgres:15-alpine}"
NAME=platformhub-test-pg
PORT=55432
docker image inspect "$IMAGE" >/dev/null 2>&1 || { echo "image $IMAGE not present locally; set PG_IMAGE or pull it"; exit 1; }
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --rm --name "$NAME" -e POSTGRES_PASSWORD=test -p 127.0.0.1:$PORT:5432 "$IMAGE" >/dev/null
trap 'docker rm -f "$NAME" >/dev/null 2>&1 || true' EXIT
for i in $(seq 1 60); do
  docker exec "$NAME" pg_isready -U postgres -h 127.0.0.1 >/dev/null 2>&1 && break
  sleep 0.5
done
sleep 1
export PLATFORMHUB_TEST_PG_DSN="postgres://postgres:test@127.0.0.1:$PORT/postgres?sslmode=disable"
go test -race -count=1 -tags integration ./internal/service/... "$@"
