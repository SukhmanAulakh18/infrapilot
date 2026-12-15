#!/usr/bin/env bash
# Walks one request through the whole system on a RUNNING stack and checks every step
# against the rule it is meant to show. Unlike scripts/demo.sh (which starts a throwaway
# in-memory server), this talks to the Compose stack from deploy/compose/init.sh.
#   scripts/walkthrough.sh                       # against http://127.0.0.1:8085
#   BASE=http://host:port scripts/walkthrough.sh
#   KUBE_CONTEXT=kind-infrapilot-test BASE=http://127.0.0.1:18080 scripts/walkthrough.sh
#       the same walk against a Kubernetes install: Redis lives in deploy/k8s's `data` namespace
#       (Deployment "redis" whose password is in $RP), so the apply check reads it there.
# Step 12 retires what the walk made in Redis, so the demo team's quota is given back. The Kafka topic
# and Elasticsearch template it makes are kept, so each run still holds a little of those pools.
# It creates real requests (a Redis namespace record, and with BACKENDS=1 a Kafka topic
# and an Elasticsearch index template) on that stack. The exit code
# is non-zero when a step does not behave the way the design says it must.
set -uo pipefail
cd "$(dirname "$0")/.."
BASE="${BASE:-http://127.0.0.1:8085}"
KEYS="${KEYS:-deploy/compose/.keys.env}"
[ -f "$KEYS" ] || { echo "no $KEYS: run deploy/compose/init.sh first"; exit 2; }
set -a; . "$KEYS"; set +a
TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
go build -o "$TMP/tokgen" ./cmd/infrapilot-token || exit 2
tok() { "$TMP/tokgen" -sub "$1" -roles "$2" -ttl 1h ${3:+-tenant "$3"} ${4:+-kind "$4"} 2>/dev/null; }
DANA=$(tok dana tenant-developer acme); PAT=$(tok pat platform-approver); PAUL=$(tok paul platform-approver)
ADA=$(tok ada auditor); OLGA=$(tok olga platform-operator)
AGENT=$(tok agent-bot tenant-developer acme agent)
STAMP=$(date +%H%M%S); fails=0
step() { printf '\n\033[1m%s\033[0m\n' "$*"; }
say()  { printf '   %s\n' "$*"; }
ok()   { printf '   \033[32mOK\033[0m   %s\n' "$*"; }
bad()  { printf '   \033[31mFAIL\033[0m %s\n' "$*"; fails=$((fails+1)); }
# call TOKEN METHOD PATH [BODY] prints "<status> <body>"
call() { curl -s -m 20 -w '\n%{http_code}' -X "$2" "$BASE$3" -H "Authorization: Bearer $1" ${4:+-d "$4"} |
  python3 -c "import sys; b=sys.stdin.read().rsplit('\n',1); print(b[1], b[0])"; }
code() { echo "${1%% *}"; }
body() { echo "${1#* }"; }
jget() { python3 -c "import sys,json
try: d=json.load(sys.stdin)
except Exception: d={}
for k in sys.argv[1].split('.'): d=d.get(k) if isinstance(d,dict) else None
print('' if d is None else d)" "$1"; }
# cid SERVICE prints the container id of a Compose service of this project (empty if none runs here).
cid() { docker ps -q --filter "label=com.docker.compose.project=infrapilot" --filter "label=com.docker.compose.service=$1" 2>/dev/null | head -1; }
ns() { echo "{\"type\":\"redis_namespace\",\"tenant\":\"$1\",\"env\":\"$2\",\"name\":\"$1:$3\",\"max_memory_gb\":0.05,\"eviction_policy\":\"allkeys-lru\"}"; }

step "0. Is it up?"
r=$(curl -s -m 5 -o /dev/null -w '%{http_code}' "$BASE/readyz"); [ "$r" = 200 ] && ok "/readyz 200: the API can reach its database" || bad "/readyz $r"

step "1. Identity: a signed token says who you are; the server decides what you may do"
r=$(call "$DANA" GET /v1/me); say "dana: $(body "$r" | head -c 150)"; [ "$(code "$r")" = 200 ] && ok "signed token accepted" || bad "me: $r"
r=$(call "bogus" GET /v1/me); [ "$(code "$r")" = 401 ] && ok "a forged token is refused (401)" || bad "forged token got $(code "$r")"

step "2. Policy refuses a bad request and says how to fix it"
BADSPEC='{"type":"kafka_topic","tenant":"acme","env":"prod","name":"acme.orders.events","partitions":6,"replication_factor":1,"min_isr":1,"retention_days":7,"cleanup_policy":"delete"}'
r=$(call "$DANA" POST /v1/plan "$BADSPEC"); say "$(body "$r" | head -c 300)"
body "$r" | grep -qi "replication" && ok "denied, with the reason and a fix" || bad "plan did not explain the denial"

step "3. Tenant isolation: an acme developer cannot act for globex"
r=$(call "$DANA" POST /v1/requests "$(ns globex dev x$STAMP)"); c=$(code "$r")
[ "$c" != 200 ] && [ "$c" != 201 ] && ok "refused ($c)" || bad "cross-tenant submit was allowed"

step "4. Dry run, then submit (nothing is created yet)"
SPEC=$(ns acme dev demo$STAMP)
r=$(call "$DANA" POST /v1/plan "$SPEC"); [ "$(code "$r")" = 200 ] && ok "plan passes policy, quota, capacity and cost" || bad "plan $r"
r=$(call "$DANA" POST /v1/requests "$SPEC"); ID=$(body "$r" | jget id)
[ -n "$ID" ] && ok "submitted as $ID, status $(body "$r" | jget status)" || bad "submit: $r"

step "5. Separation of duties: nobody approves their own request, and an AI agent never approves"
r=$(call "$DANA" POST "/v1/requests/$ID/approve"); [ "$(code "$r")" = 403 ] && ok "the developer approving: 403" || bad "developer approve got $(code "$r")"
r=$(call "$AGENT" POST "/v1/requests/$ID/approve"); [ "$(code "$r")" = 403 ] && ok "an AI agent approving: 403 (agents propose, humans approve)" || bad "agent approve got $(code "$r")"

step "6. A human approves; the leader-elected reconciler applies it"
r=$(call "$PAT" POST "/v1/requests/$ID/approve"); [ "$(code "$r")" = 200 ] && ok "pat approved: $(body "$r" | jget status)" || bad "approve $r"
say "waiting for the reconciler (every 15s)..."
if [ -n "${KUBE_CONTEXT:-}" ]; then
  redis_has() { kubectl --context "$KUBE_CONTEXT" -n data exec deploy/redis -- sh -c "redis-cli -a \"\$RP\" --no-auth-warning exists '$1'" 2>/dev/null; }
  RC=kube
else
  RC=$(cid redis)
  redis_has() { docker exec -e K="$1" "$RC" sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning exists "$K"' 2>/dev/null; }
fi
if [ -z "$RC" ]; then
  say "SKIPPED: no local Redis container to look in, so the apply is not confirmed (the request history below shows what the API knows)"
else
  applied=""
  for _ in $(seq 1 12); do
    n=$(redis_has "ph:ns:acme:acme:demo$STAMP")
    [ "$n" = 1 ] && { applied=1; break; }; sleep 5; done
  [ -n "$applied" ] && ok "the namespace record now exists in Redis" || bad "the approved namespace never appeared in Redis: the reconciler did not apply it"
fi

step "7. History, and the tamper-evident audit chain"
r=$(call "$DANA" GET "/v1/requests/$ID/history"); body "$r" | python3 -c "
import sys,json
d=json.load(sys.stdin); d=d if isinstance(d,list) else (d.get('history') or d.get('entries') or [])
for e in d: print('   ', str(e.get('ts',''))[:19], e.get('actor'), e.get('action'), e.get('outcome'))" 2>/dev/null
r=$(call "$ADA" GET /v1/audit/verify); [ "$(code "$r")" = 200 ] && ok "audit chain: $(body "$r" | head -c 120)" || bad "audit verify: $r"
r=$(call "$DANA" GET /v1/audit); [ "$(code "$r")" = 403 ] && ok "a developer cannot read the audit log" || bad "developer read audit: $(code "$r")"

step "8. Withdraw and decline"
W=$(call "$DANA" POST /v1/requests "$(ns acme dev w$STAMP)"); W=$(body "$W" | jget id)
r=$(call "$DANA" POST "/v1/requests/$W/decline"); [ "$(code "$r")" = 200 ] && ok "requester withdrew $W: $(body "$r" | jget status)" || bad "withdraw $r"
D=$(call "$DANA" POST /v1/requests "$(ns acme dev d$STAMP)"); D=$(body "$D" | jget id)
r=$(call "$PAT" POST "/v1/requests/$D/decline" '{"reason":"walkthrough: not needed"}'); [ "$(code "$r")" = 200 ] && ok "approver declined $D: $(body "$r" | jget status)" || bad "decline $r"

step "9. Production needs two different humans"
P=$(call "$DANA" POST /v1/requests "$(ns acme prod p$STAMP)"); P=$(body "$P" | jget id)
r=$(call "$PAT" POST "/v1/requests/$P/approve"); say "pat approves: $(body "$r" | jget status)"
r=$(call "$PAT" POST "/v1/requests/$P/approve"); [ "$(code "$r")" != 200 ] && ok "pat a second time is not a second person ($(code "$r"))" || bad "same human counted twice"
r=$(call "$PAUL" POST "/v1/requests/$P/approve"); [ "$(code "$r")" = 200 ] && ok "paul is the second human: $(body "$r" | jget status)" || bad "paul approve $r"

step "10. What an operator and a team see"
r=$(call "$OLGA" GET /v1/ops); [ "$(code "$r")" = 200 ] && ok "operations: $(body "$r" | head -c 180)" || bad "ops $r"
r=$(call "$DANA" GET /v1/quota); [ "$(code "$r")" = 200 ] && ok "quota: $(body "$r" | head -c 150)" || bad "quota $r"

step "11. Kafka and Elasticsearch: approved requests become real infrastructure"
if [ -n "${KUBE_CONTEXT:-}" ]; then KC=""; EC=""; else KC=$(cid kafka); EC=$(cid elasticsearch); fi
if [ -n "$KC" ] && [ -n "$EC" ]; then
  TOPIC="acme.walk$STAMP.events"; INDEX="acme-walk$STAMP"
  KSPEC="{\"type\":\"kafka_topic\",\"tenant\":\"acme\",\"env\":\"dev\",\"name\":\"$TOPIC\",\"partitions\":3,\"replication_factor\":1,\"min_isr\":1,\"retention_days\":3,\"cleanup_policy\":\"delete\"}"
  ESPEC="{\"type\":\"es_index\",\"tenant\":\"acme\",\"env\":\"dev\",\"name\":\"$INDEX\",\"shard_size_gb\":20,\"replicas\":0,\"ilm_policy\":\"demo\",\"expected_storage_gb\":100}"
  K=$(call "$DANA" POST /v1/requests "$KSPEC"); K=$(body "$K" | jget id)
  E=$(call "$DANA" POST /v1/requests "$ESPEC"); E=$(body "$E" | jget id)
  [ -n "$K" ] && [ -n "$E" ] && ok "submitted $K (topic $TOPIC) and $E (index $INDEX)" || bad "submit failed: kafka=$K es=$E"
  call "$PAT" POST "/v1/requests/$K/approve" >/dev/null; call "$PAT" POST "/v1/requests/$E/approve" >/dev/null
  say "waiting for the reconciler..."
  kok=""; eok=""
  for _ in $(seq 1 12); do
    d=$(docker exec "$KC" /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --describe --topic "$TOPIC" 2>/dev/null)
    echo "$d" | grep -q "PartitionCount: 3" && kok="$d"
    docker exec "$EC" curl -sf "localhost:9200/_index_template/ip-$INDEX" 2>/dev/null | grep -q "$INDEX" && eok=1
    [ -n "$kok" ] && [ -n "$eok" ] && break; sleep 5; done
  [ -n "$kok" ] && ok "Kafka really has the topic: $(echo "$kok" | head -1 | cut -c1-150)" || bad "topic $TOPIC not found on the broker"
  [ -n "$eok" ] && ok "Elasticsearch really has the index template ip-$INDEX" || bad "template for $INDEX not found in Elasticsearch"
  s=$(call "$DANA" GET "/v1/requests/$K"); say "request $K is $(body "$s" | jget status)"
else
  say "Kafka and Elasticsearch are not running here: start them with BACKENDS=1 deploy/compose/init.sh to see this step"
fi

step "12. Retire: deleting is governed too, and gives the quota back"
r=$(call "$DANA" POST "/v1/requests/$ID/retire" '{"confirm_name":"wrong"}'); [ "$(code "$r")" = 409 ] && ok "a wrong confirmation name is refused (409)" || bad "wrong name got $(code "$r")"
r=$(call "$DANA" POST "/v1/requests/$ID/retire" "{\"confirm_name\":\"acme:demo$STAMP\"}"); RID=$(body "$r" | jget id)
[ -n "$RID" ] && ok "retirement $RID proposed: $(body "$r" | jget status), nothing deleted yet" || bad "retire: $r"
r=$(call "$AGENT" POST "/v1/requests/$RID/approve"); [ "$(code "$r")" = 403 ] && ok "an AI agent cannot approve a deletion either (403)" || bad "agent approve of retire got $(code "$r")"
r=$(call "$PAT" POST "/v1/requests/$RID/approve"); [ "$(code "$r")" = 200 ] && ok "pat approved it: $(body "$r" | jget status)" || bad "approve retire $r"
if [ -n "$RC" ]; then
  gone=""
  for _ in $(seq 1 12); do
    [ "$(redis_has "ph:ns:acme:acme:demo$STAMP")" = 0 ] && { gone=1; break; }; sleep 5; done
  [ -n "$gone" ] && ok "the namespace record is gone from Redis" || bad "the approved retirement never deleted the record"
fi
st=$(body "$(call "$DANA" GET "/v1/requests/$ID")" | jget status); [ "$st" = retired ] && ok "the original request is now: $st" || bad "original status is $st, wanted retired"

step "13. On the platforms: what was approved, set against what the reconciler found"
r=$(call "$DANA" GET /v1/backend); [ "$(code "$r")" = 200 ] && ok "the team's view loads: $(body "$r" | head -c 160)" || bad "backend view $r"
if [ -n "${K:-}" ] && [ -n "${E:-}" ]; then
  seen=""
  for _ in $(seq 1 12); do
    v=$(body "$(call "$DANA" GET /v1/backend)")
    echo "$v" | grep -q "\"request_id\":\"$K\"[^}]*\"state\":\"in_sync\"" && echo "$v" | grep -q "\"request_id\":\"$E\"[^}]*\"state\":\"in_sync\"" && { seen=1; break; }
    sleep 5; done
  [ -n "$seen" ] && ok "the Kafka topic and the Elasticsearch index both read: matches what was approved" || bad "the live view never showed $K and $E as in_sync"
fi

printf '\n'
if [ "$fails" = 0 ]; then printf '\033[32mAll checks passed.\033[0m Open %s/console/ and look at %s.\n' "$BASE" "$ID"
else printf '\033[31m%s check(s) failed.\033[0m\n' "$fails"; exit 1; fi
