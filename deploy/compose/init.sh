#!/usr/bin/env bash
# First run on a machine: makes secrets and signing keys, starts InfraPilot with
# Docker Compose, creates the demo teams, and prints a sign-in token per person.
# Safe to run again: it keeps the existing secrets and just prints fresh tokens.
# Needs Docker with Compose, and Go (only to sign tokens).
set -euo pipefail
cd "$(dirname "$0")"
umask 077
BIND="${BIND:-127.0.0.1}"; PORT="${PORT:-8080}"
if [ ! -f .env ]; then
  go run ../../cmd/infrapilot-token -keygen > .keys.env 2>/dev/null   # private key stays here, never in the containers
  {
    echo "POSTGRES_PASSWORD=$(openssl rand -hex 24)"
    echo "REDIS_PASSWORD=$(openssl rand -hex 24)"
    grep '^INFRAPILOT_PUBLIC_KEY=' .keys.env
    echo "BIND=$BIND"; echo "PORT=$PORT"
  } > .env
fi
grep -q '^GRAFANA_PASSWORD=' .env || echo "GRAFANA_PASSWORD=$(openssl rand -hex 12)" >> .env
# setenv KEY VALUE: set or replace one line of .env (no sed -i: it differs between macOS and Linux).
setenv() { grep -v "^$1=" .env > .env.tmp || true; echo "$1=$2" >> .env.tmp; mv .env.tmp .env; }
# BACKENDS=1 also runs one Kafka broker and one Elasticsearch node and points the reconciler at
# them, so Kafka and Elasticsearch requests become real topics and index templates here.
if [ "${BACKENDS:-}" = 1 ]; then setenv KAFKA_BROKERS kafka:9092; setenv ES_URL http://elasticsearch:9200
elif [ -n "${BACKENDS:-}" ]; then setenv KAFKA_BROKERS ""; setenv ES_URL ""; fi
DC=(docker compose -f compose.yaml --env-file .env)
"${DC[@]}" up -d --wait postgres redis
if [ "${BACKENDS:-}" = 1 ] || grep -q '^KAFKA_BROKERS=.' .env; then
  "${DC[@]}" --profile backends up -d --wait kafka elasticsearch
  # policy requires a lifecycle policy name on every Elasticsearch request: make one to use
  "${DC[@]}" exec -T elasticsearch curl -sf -X PUT localhost:9200/_ilm/policy/demo -H 'Content-Type: application/json' \
    -d '{"policy":{"phases":{"hot":{"actions":{"rollover":{"max_primary_shard_size":"50gb"}}}}}}' >/dev/null
fi
"${DC[@]}" up -d api reconciler
# MONITORING=1 also starts Prometheus, Alertmanager and Grafana (needs their images).
[ "${MONITORING:-}" = 1 ] && "${DC[@]}" --profile observability up -d prometheus alertmanager grafana
for _ in $(seq 1 60); do curl -sf -o /dev/null "http://127.0.0.1:$PORT/healthz" && break; sleep 1; done
curl -sf -o /dev/null "http://127.0.0.1:$PORT/healthz" || { "${DC[@]}" logs --tail 30 api; exit 1; }
for t in acme globex; do
  "${DC[@]}" exec -T postgres psql -q -U infrapilot -d infrapilot -c "INSERT INTO tenants(id, tier) VALUES ('$t', 'B') ON CONFLICT (id) DO NOTHING"
done
set -a; . ./.keys.env; set +a
tok() { go run ../../cmd/infrapilot-token -sub "$1" -roles "$2" ${3:+-tenant "$3"} -ttl 24h 2>/dev/null; }
cat <<MSG

InfraPilot is running:  http://127.0.0.1:$PORT/console/
Teams created: acme, globex. Tokens last 24 hours; run this script again for new ones.

dana  (developer, team acme)
$(tok dana tenant-developer acme)

pat   (approver)
$(tok pat platform-approver)

paul  (second approver, needed for production)
$(tok paul platform-approver)

ada   (auditor)
$(tok ada auditor)

olga  (platform operator: the Operations page)
$(tok olga platform-operator)
$([ "${MONITORING:-}" = 1 ] && printf 'Monitoring: Grafana http://127.0.0.1:3030 (admin / %s), Prometheus :9095, Alertmanager :9096\n' "$(sed -n 's/^GRAFANA_PASSWORD=//p' .env)")

Stop:   docker compose -f deploy/compose/compose.yaml --env-file deploy/compose/.env down
Reset:  the same with -v, which also deletes the database.
MSG
