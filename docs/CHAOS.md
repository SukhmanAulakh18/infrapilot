# Breaking it on purpose

`scripts/chaos.sh` breaks things on a running stack and checks that the design's promises still hold. It exits non-zero when a check fails, and it prints
what it only **observed** as `OBSERVED`, so nothing is dressed up as a pass. It needs the Compose stack with `BACKENDS=1`; adding `KUBE_CONTEXT=<context>`
runs the kind experiment too.

What this is and is not: Compose runs real Kafka, Redis, Postgres and two reconcilers, but on one machine. It tests how the software handles a failing
dependency or a dead process. It does **not** test a lost node, rack or zone, a network partition, or a multi-broker Kafka or multi-node Elasticsearch.

## Last run: all checks passed

| # | What was broken | What the system did |
|---|---|---|
| 1 | The reconciler leader was killed (its restart policy switched off first, otherwise Docker restarts it before the lease runs out and the test proves nothing). Eight topics were approved while no leader was running. | The standby took the lease after it expired and created all 8 topics. None doubled, each had the approved partition count. Its fencing token (129) was higher than the dead leader's (126). |
| 2 | Kafka was stopped, then a topic was approved. | The request stayed `approved` while Kafka was down. When Kafka came back the topic was created with nobody resubmitting. |
| 3 | A topic's retention was changed by hand. | Drift was reported for that topic (`retention: approved 3 days, live 1000 ms`). After several more passes the hand edit was **still there**: nothing changed it without approval. A proposed repair, once approved, put the setting back. |
| 4 | Redis (the lock, the rate limiter and the fence) was stopped. | Authenticated API calls returned **503** and a new submission was refused (it never got an id). No topic was created while the lock could not be checked. `/readyz` still said 200. Everything resumed when Redis returned. |
| 5 | On kind, every API pod was deleted at once under load, then a reconciler pod. | The API deployment and the reconciler deployment recovered. Requests failed during the gap (below). |

After experiments 1, 2 and 4 the hash-chained audit log still verified.

**What experiment 5 cost.** Three runs lost 0.47%, 0.58% and 1.27% of requests (517 of 109,400; 817 of 139,891; 782 of 61,669) while all pods were gone. A PodDisruptionBudget
limits voluntary evictions, not a deliberate delete of every pod. Latency of the requests that did succeed stayed low (p99 5 to 53 ms).

## What the first runs got wrong

- The first "kill the leader" test was invalid: Docker's restart policy brought the container straight back with the same fencing token, so no failover had happened.
  Even with the restart policy off, a pass over eight topics takes about a second, so a kill cannot be landed reliably in the middle of one. The test now kills the leader
  first and approves the work while none is running, which can be checked every time. Two competing reconcilers and a stale fencing token are covered by
  `scripts/e2e-test.sh` and the Redis integration tests.
- One check printed "drift reported" while matching some other resource's drift. It now matches the topic it changed.

## Not tested

Kafka with several brokers, Elasticsearch with several nodes, a network partition between the reconciler and a backend, Postgres failing over, a slow (not dead) backend, disk full, clock skew.
