#!/usr/bin/env bash
# Starts InfraPilot on this computer with sample requests, prints a token for
# each of four people, and stops the server when you press Ctrl-C.
# Development only: an in-memory store, throwaway keys, nothing is kept.
#   scripts/demo.sh            console at http://127.0.0.1:8080/console/
#   PORT=9000 scripts/demo.sh  use another port
set -euo pipefail
cd "$(dirname "$0")/.."
PORT="${PORT:-8080}"
DIR="$(mktemp -d)"
go build -o "$DIR/infrapilot" ./cmd/infrapilot
go build -o "$DIR/token" ./cmd/infrapilot-token
"$DIR/token" -keygen >"$DIR/keys.env" 2>/dev/null
set -a; . "$DIR/keys.env"; set +a
LIMITS_FILE="$PWD/deploy/examples/limits.json" LISTEN_ADDR="127.0.0.1:$PORT" METRICS_ADDR="127.0.0.1:$((PORT + 1010))" "$DIR/infrapilot" >"$DIR/server.log" 2>&1 &
PID=$!
trap 'kill $PID 2>/dev/null; rm -rf "$DIR"' EXIT
for _ in $(seq 1 50); do curl -sf -o /dev/null "http://127.0.0.1:$PORT/console/" && break; sleep 0.2; done
curl -sf -o /dev/null "http://127.0.0.1:$PORT/console/" || { echo "server did not start:"; cat "$DIR/server.log"; exit 1; }

tok() { "$DIR/token" -sub "$1" -roles "$2" ${3:+-tenant "$3"} -ttl 8h 2>/dev/null; }
DANA=$(tok dana tenant-developer acme); PAT=$(tok pat platform-approver); PAUL=$(tok paul platform-approver); ADA=$(tok ada auditor); OLGA=$(tok olga platform-operator)
api() { curl -sf -X POST "http://127.0.0.1:$PORT$1" -H "Authorization: Bearer $2" ${3:+-d "$3"}; }
id() { sed -n 's/.*"id":"\([^"]*\)".*/\1/p'; }

R1=$(api /v1/requests "$DANA" '{"type":"kafka_topic","tenant":"acme","env":"prod","name":"acme.orders.events","partitions":12,"replication_factor":3,"min_isr":2,"retention_days":7,"cleanup_policy":"delete","expected_mbps":0.5}' | id)
R2=$(api /v1/requests "$DANA" '{"type":"es_index","tenant":"acme","env":"dev","name":"acme-audit","shard_size_gb":30,"replicas":1,"ilm_policy":"audit-90d","expected_storage_gb":100,"access_roles":["acme-*"]}' | id)
api /v1/requests "$DANA" '{"type":"redis_namespace","tenant":"acme","env":"dev","name":"acme:sessions","max_memory_gb":2,"eviction_policy":"allkeys-lru","commands":["+get","+set"]}' >/dev/null
api "/v1/requests/$R1/approve" "$PAT" >/dev/null; api "/v1/requests/$R1/approve" "$PAUL" >/dev/null; api "/v1/requests/$R2/approve" "$PAT" >/dev/null

cat <<MSG

InfraPilot is running:  http://127.0.0.1:$PORT/console/
Sample data: one production topic with both approvals, one approved index, one request waiting for approval.
Paste one token into the sign-in box. Sign out to switch person.

dana  (developer, team acme: asks for resources)
$DANA

pat   (approver: approves the waiting request; try dana's request as pat)
$PAT

paul  (second approver, needed for production)
$PAUL

ada   (auditor: reads the audit log)
$ADA

olga  (platform operator: the Operations page, with queue and shared-pool health)
$OLGA

Press Ctrl-C to stop. Everything is forgotten when you do.
MSG
wait $PID
