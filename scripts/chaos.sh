#!/usr/bin/env bash
# Breaks things on a RUNNING Compose stack (BACKENDS=1, deploy/compose/init.sh) and checks that the
# design's promises hold: no lost or doubled work, nothing changed behind an approval, the audit
# chain still verifies. It reports what it SAW. A check that fails exits non-zero; things it only
# observes are printed as OBSERVED so nothing is dressed up as a pass.
#   scripts/chaos.sh                 # experiments 1-4, on Compose
#   KUBE_CONTEXT=kind-infrapilot-test scripts/chaos.sh   # adds experiment 5 on a kind cluster
# It makes real dev topics (acme.chaos*) and stops and restarts Kafka, Redis and a reconciler.
# Compose here is real services on one machine, not a multi-node cluster: this tests software
# failure handling, not a rack or zone loss.
set -uo pipefail
cd "$(dirname "$0")/.."
BASE="${BASE:-http://127.0.0.1:8085}"
case "$BASE" in
  http://127.0.0.1:*|http://localhost:*|http://\[::1\]:*) ;;
  *) echo "refusing to run: this script stops containers and creates requests, so BASE must be this machine (got $BASE)"; exit 2 ;;
esac
set -a; . "${KEYS:-deploy/compose/.keys.env}"; set +a
TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
go build -o "$TMP/tokgen" ./cmd/infrapilot-token || exit 2
tok() { "$TMP/tokgen" -sub "$1" -roles "$2" -ttl 3h ${3:+-tenant "$3"} 2>/dev/null; }
DANA=$(tok dana tenant-developer acme); PAT=$(tok pat platform-approver); ADA=$(tok ada auditor)
DC=(docker compose -f deploy/compose/compose.yaml ${COMPOSE_OVERRIDE:+-f "$COMPOSE_OVERRIDE"} --env-file deploy/compose/.env)
KC=infrapilot-kafka-1
call() { curl -s -m 20 -X "$2" "$BASE$3" -H "Authorization: Bearer $1" ${4:+-d "$4"}; }
jget() { python3 -c "import sys,json
d=json.load(sys.stdin)
for k in sys.argv[1].split('.'): d=d.get(k) if isinstance(d,dict) else None
print('' if d is None else d)" "$1"; }
topics() { docker exec $KC /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --list 2>/dev/null; }
partitions() { docker exec $KC /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --describe --topic "$1" 2>/dev/null | grep -o 'PartitionCount: *[0-9]*' | grep -o '[0-9]*$'; }
fails=0; N=$(date +%H%M%S)
step() { printf '\n\033[1m%s\033[0m\n' "$*"; }
ok()   { printf '   \033[32mOK\033[0m        %s\n' "$*"; }
bad()  { printf '   \033[31mFAIL\033[0m      %s\n' "$*"; fails=$((fails+1)); }
obs()  { printf '   OBSERVED    %s\n' "$*"; }
new_topic() { call "$DANA" POST /v1/requests "{\"type\":\"kafka_topic\",\"tenant\":\"acme\",\"env\":\"dev\",\"name\":\"$1\",\"partitions\":${2:-3},\"replication_factor\":1,\"min_isr\":1,\"retention_days\":3,\"cleanup_policy\":\"delete\"}" | jget id; }
approve() { call "$PAT" POST "/v1/requests/$1/approve" | jget status; }
wait_until() { local n=$1; shift; for _ in $(seq 1 "$n"); do eval "$*" && return 0; sleep 3; done; return 1; }
leader() { for c in $(docker ps --format '{{.Names}}' | grep reconciler); do
  t=$(docker logs "$c" 2>&1 | grep -c "became leader"); l=$(docker logs "$c" 2>&1 | grep -c "lost leadership\|stepped down")
  [ "$t" -gt "$l" ] && echo "$c"; done | head -1; }
token_of() { docker logs "$1" 2>&1 | grep "became leader" | tail -1 | grep -o '"fencing_token":[0-9]*' | grep -o '[0-9]*$'; }
audit_ok() { [ "$(call "$ADA" GET /v1/audit/verify | jget ok)" = "True" ]; }

step "Setup: two reconcilers, a 5 s pass interval"
cat > "$TMP/o.yaml" <<Y
services:
  reconciler:
    environment: {RECONCILE_INTERVAL: 5s}
Y
"${DC[@]}" -f "$TMP/o.yaml" up -d --scale reconciler=2 --no-recreate reconciler >/dev/null 2>&1
"${DC[@]}" -f "$TMP/o.yaml" up -d --scale reconciler=2 reconciler >/dev/null 2>&1
sleep 20
echo "   reconcilers: $(docker ps --format '{{.Names}}' | grep reconciler | tr '\n' ' ')"
audit_ok && ok "the audit chain verifies before we start" || bad "audit chain does not verify before we start"

step "1. Kill the leader, then give the survivor work: it must take over and finish it exactly once"
# A pass over a small batch takes about a second, so a kill cannot be landed reliably in the middle of one.
# This kills the leader first and approves the batch while no leader is running, which is the part that
# can be checked deterministically. Two competing reconcilers and a stale fencing token are tested by
# scripts/e2e-test.sh and the Redis integration tests.
L1=$(leader); T1=$(token_of "$L1"); echo "   leader: $L1 (fencing token ${T1:-?})"
docker update --restart=no "$L1" >/dev/null; docker kill "$L1" >/dev/null && ok "killed $L1 (restart policy off first: Docker would otherwise bring it straight back, which tests nothing)"
IDS=(); for i in 1 2 3 4 5 6 7 8; do IDS+=("$(new_topic "acme.chaos$N.t$i" $((i%3+1)))"); done
for id in "${IDS[@]}"; do approve "$id" >/dev/null; done
echo "   8 topics approved with no leader running; the standby must wait for the lease to expire"
wait_until 60 '[ $(topics | grep -c "acme.chaos'$N'") -ge 8 ]' && ok "all 8 topics exist" || bad "only $(topics | grep -c "acme.chaos$N") of 8 topics exist after 3 minutes"
L2=$(leader); T2=$(token_of "$L2")
[ -n "$L2" ] && [ "$L2" != "$L1" ] && ok "a different reconciler leads now: $L2" || bad "no new leader ($L2)"
[ -n "$T1" ] && [ -n "$T2" ] && [ "$T2" -gt "$T1" ] && ok "its fencing token ($T2) is higher than the dead leader's ($T1)" || obs "fencing tokens: old=$T1 new=$T2"
dup=$(topics | grep "acme.chaos$N" | sort | uniq -d | wc -l | tr -d " "); [ "$dup" = 0 ] && ok "no topic doubled" || bad "$dup duplicated topics"
okp=1; for i in 1 2 3 4 5 6 7 8; do [ "$(partitions "acme.chaos$N.t$i")" = "$((i%3+1))" ] || okp=0; done; [ $okp = 1 ] && ok "every topic has the partition count that was approved" || bad "a topic has the wrong partition count"
audit_ok && ok "the audit chain still verifies" || bad "audit chain broken"
docker update --restart=unless-stopped "$L1" >/dev/null 2>&1; docker start "$L1" >/dev/null 2>&1

step "2. Stop Kafka while a topic is being applied"
K=$(new_topic "acme.chaos$N.kafkadown")
docker stop $KC >/dev/null && ok "Kafka stopped"
approve "$K" >/dev/null; sleep 25
st=$(call "$DANA" GET "/v1/requests/$K" | jget status); obs "while Kafka is down the request is '$st'"
docker start $KC >/dev/null; wait_until 40 'docker inspect -f "{{.State.Health.Status}}" '$KC' | grep -q healthy' && ok "Kafka is back"
if wait_until 60 'topics | grep -q "acme.chaos'$N'.kafkadown"'; then ok "the topic was created after Kafka came back, with no one resubmitting it"; else
  st=$(call "$DANA" GET "/v1/requests/$K" | jget status); obs "after Kafka returned the request stayed '$st' and no topic exists"; bad "the work did not recover on its own"; fi
audit_ok && ok "the audit chain still verifies" || bad "audit chain broken"

step "3. Change a topic by hand: it is reported, not silently fixed; a repair needs approval"
DRIFT="acme.chaos$N.t1"; DID="${IDS[0]}"
docker exec $KC /opt/kafka/bin/kafka-configs.sh --bootstrap-server localhost:9092 --alter --entity-type topics --entity-name "$DRIFT" --add-config retention.ms=1000 >/dev/null 2>&1
mine() { call "$DANA" GET /v1/backend | python3 -c "import sys,json; r=[l for l in json.load(sys.stdin)['resources'] if l['request_id']=='$DID' and l['state']=='drifted']; print(r[0]['diffs'] if r else '')"; }
wait_until 40 '[ -n "$(mine)" ]' && ok "drift reported for that topic only: $(mine)" || bad "drift not reported"
sleep 20; docker exec $KC /opt/kafka/bin/kafka-configs.sh --bootstrap-server localhost:9092 --describe --entity-type topics --entity-name "$DRIFT" 2>/dev/null | grep -q "retention.ms=1000" && ok "after several passes the hand edit is still there: nothing changed it without approval" || bad "something changed the topic without an approval"
R=$(call "$DANA" POST "/v1/requests/$DID/repair" | jget id); [ -n "$R" ] && ok "a repair was proposed ($R)" || bad "no repair proposed"
approve "$R" >/dev/null
wait_until 40 '! docker exec '$KC' /opt/kafka/bin/kafka-configs.sh --bootstrap-server localhost:9092 --describe --entity-type topics --entity-name '$DRIFT' 2>/dev/null | grep -q "retention.ms=1000"' && ok "after approval the setting is back to what was approved" || bad "repair did not restore the setting"

step "4. Stop Redis (the lock, the limiter and the fence all live there)"
RC=infrapilot-redis-1
docker stop $RC >/dev/null && ok "Redis stopped"
sleep 12
obs "API /readyz while Redis is down: HTTP $(curl -s -o /dev/null -w '%{http_code}' -m 5 $BASE/readyz)"
obs "an authenticated read while Redis is down: HTTP $(curl -s -o /dev/null -w '%{http_code}' -m 5 -H "Authorization: Bearer $DANA" $BASE/v1/me)"
W=$(new_topic "acme.chaos$N.redisdown"); obs "a submission while Redis is down: id='${W:-none}'"
approve "${W:-x}" >/dev/null 2>&1
sleep 15; topics | grep -q "acme.chaos$N.redisdown" && bad "a topic was created while no reconciler could hold the lock" || ok "no topic was created while the lock could not be checked"
docker start $RC >/dev/null; wait_until 30 'docker inspect -f "{{.State.Health.Status}}" '$RC' | grep -q healthy' && ok "Redis is back"
if [ -n "${W:-}" ]; then wait_until 60 'topics | grep -q "acme.chaos'$N'.redisdown"' && ok "the pending topic was applied once Redis returned" || obs "the topic was not applied within 3 minutes"; fi
audit_ok && ok "the audit chain still verifies" || bad "audit chain broken"

if [ -n "${KUBE_CONTEXT:-}" ]; then
step "5. kind: delete the API pods under load, then the reconciler leader"
  KK() { kubectl --context "$KUBE_CONTEXT" "$@"; }
  KK -n ingress-nginx get pod loadgen >/dev/null 2>&1 || obs "needs the loadgen pod from docs/LOAD.md; skipping the load part"
  if KK -n ingress-nginx get pod loadgen >/dev/null 2>&1; then
    ( KK -n ingress-nginx exec loadgen -- /tmp/load -base http://infrapilot.infrapilot.svc.cluster.local -tokens /tmp/tokens.txt -mode me -workers 8 -duration 40s > "$TMP/kload.txt" 2>&1 & )
    sleep 12; KK -n infrapilot delete pod -l app=infrapilot --wait=false >/dev/null && ok "deleted every API pod at once, mid-load"
    sleep 35; sed -n 2,4p "$TMP/kload.txt" | sed 's/^/   OBSERVED    /'
  fi
  KK -n infrapilot rollout status deploy/infrapilot --timeout=120s >/dev/null 2>&1 && ok "the API deployment is back to full strength"
  P=$(KK -n infrapilot get pod -l app=infrapilot-reconciler -o name | head -1); KK -n infrapilot delete $P --wait=false >/dev/null && ok "deleted a reconciler pod ($P)"
  KK -n infrapilot rollout status deploy/infrapilot-reconciler --timeout=120s >/dev/null 2>&1 && ok "reconciler deployment recovered"
fi

echo; [ "$fails" = 0 ] && echo "All checks passed." || echo "$fails check(s) failed."
exit $((fails>0))
