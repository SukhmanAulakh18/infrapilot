#!/usr/bin/env bash
# End-to-end test on real Postgres + Redis, both from images already on this
# machine (no download). Containers are removed afterwards.
set -euo pipefail
PG_IMAGE="${PG_IMAGE:-postgres:15-alpine}"; REDIS_IMAGE="${REDIS_IMAGE:-redis:7.4-alpine}"
for i in "$PG_IMAGE" "$REDIS_IMAGE"; do docker image inspect "$i" >/dev/null 2>&1 || { echo "image $i not present locally"; exit 1; }; done
docker rm -f infrapilot-e2e-pg infrapilot-e2e-redis >/dev/null 2>&1 || true
docker run -d --rm --name infrapilot-e2e-pg -e POSTGRES_PASSWORD=test -p 127.0.0.1:55433:5432 "$PG_IMAGE" >/dev/null
docker run -d --rm --name infrapilot-e2e-redis -p 127.0.0.1:56381:6379 "$REDIS_IMAGE" >/dev/null
trap 'docker rm -f infrapilot-e2e-pg infrapilot-e2e-redis >/dev/null 2>&1 || true' EXIT
for i in $(seq 1 60); do docker exec infrapilot-e2e-pg pg_isready -U postgres -h 127.0.0.1 >/dev/null 2>&1 && break; sleep 0.5; done
sleep 1
export INFRAPILOT_TEST_PG_DSN="postgres://postgres:test@127.0.0.1:55433/postgres?sslmode=disable"
export INFRAPILOT_TEST_REDIS_ADDR="127.0.0.1:56381"
go test -race -count=1 -tags integration ./internal/e2e/... "$@"
