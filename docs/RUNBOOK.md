# Runbook

One section per alert in [deploy/prometheus/alerts.yml](../deploy/prometheus/alerts.yml); a test fails
if an alert links to a section that does not exist. Thresholds are starting points, not tuned against
production traffic. Commands assume `kubectl -n infrapilot`.

## finding-one-request
Every API response carries `X-Request-Id` (the caller's own if it is short and plain). The API writes one
JSON log line per request with that id, the route pattern, the status and the time taken, and never headers,
query strings or bodies. Ask the caller for the id from the response, then
`kubectl logs -l app=infrapilot | grep <id>`. For what happened to a request itself, use
`GET /v1/requests/{id}/history`.

## error-budget
Fast burn pages; slow burn tickets. 5xx ratio is high.
1. `kubectl logs deploy/infrapilot --since=15m | grep '"level":"ERROR"'`; the JSON log names the route.
2. Postgres or Redis unreachable is the usual cause: check `/healthz` and the egress NetworkPolicy.
3. A bad rollout: `kubectl rollout undo deploy/infrapilot` (rolling update keeps `maxUnavailable: 0`).
4. A 5xx on a write route can be a failed audit write (`ErrAuditWrite`): the change is made only if its audit entry is, so it was **not** made. Safe to retry.

## slow-requests
More than 5% of requests over 250 ms. Look for Postgres latency first: submit takes an advisory lock
(`7002`) to serialise capacity checks, so a long transaction elsewhere queues every submit.

## down
No metrics for 2 minutes. `kubectl get pods`, `kubectl describe pod`, then the previous container's
logs. A crash loop on boot is usually auth config (`auth:` error), `LIMITS_FILE` failing validation (the
error lists every problem), or an unreadable revocation list. All are deliberate refusals to start.

## audit-chain
**Treat as a security incident.** The hash chain failed verification: an entry was altered, deleted or
reordered, or an anchor (`AUDIT_ANCHOR_FILE`) no longer matches.
1. Do not restart to "clear" it and do not edit rows.
2. `GET /v1/audit/verify` as an admin names the first broken sequence number.
3. Snapshot the `audit` table, then compare against the last good anchor and backups.
4. Who can write to Postgres directly is the question to answer. See SECURITY.md.

## revocation-stale
A replica cannot refresh the revocation list and is enforcing its last known one, so a token revoked
elsewhere may still work **on this replica** for as long as this lasts.
1. Check Postgres connectivity from that pod. 2. If it cannot be fixed quickly, remove the pod from the
Service (`kubectl delete pod`) so traffic goes to healthy replicas. 3. Revoke by subject if a specific
token is a concern; the cutoff applies once the list refreshes.

## reconciler-no-leader
No reconciler holds the lock, so approved requests are **queued, not applied**. Nothing is lost.
1. `kubectl get pods -l app=infrapilot-reconciler`; are any running and Ready?
2. Leadership is a Redis lease: if Redis is down or unreachable, nobody can lead (by design: a process
   that cannot prove leadership does nothing). Fix Redis; a leader appears within one lease (4x the interval).
3. `kubectl logs -l app=infrapilot-reconciler | grep "lock error"` shows the cause.

## reconciler-split-leaders
Fencing tokens make this safe: a stale leader's writes are rejected and it stands down
(`infrapilot_reconciler_fenced_total` rises). Persisting for minutes means clock or Redis trouble. Check
Redis for failovers; restart the reconciler Deployment to force a clean election.

## dead-letter
A request failed `MaxAttempts` (5) times, or failed the policy re-check, and the reconciler gave up on it. The request
is now `apply_failed`: nothing was created, it holds no quota, and it is not retried (a new leader does not retry it).
1. `GET /v1/audit` shows a `dead_letter` entry (actor `system:reconciler`) with the request id and reason, and the
   request's history shows it too; the logs have it: `kubectl logs -l app=infrapilot-reconciler | grep "DEAD LETTER"`.
2. Typical reasons: the backend rejected the spec (a policy that tightened since approval, a Kafka
   replication factor the cluster cannot hold), or the backend is not configured (`KAFKA_BROKERS` or
   `ES_URL` unset dead-letters those requests).
3. Fix the cause, then submit a corrected request (the same name is free again). It needs its approvals again.

## unknown-tenant
Every request for a tenant is refused as "unknown tenant" until the tenant exists in Postgres. Create it
(or change its tier) with `DATABASE_URL=... infrapilot-tenant -id acme -tier B`. The ID is lowercase letters
and digits only (no `-`, `.`, `:`), so no tenant's names can overlap another's. A tenant row created
earlier with such a character is refused too: create a new ID and move its resources.

## drift
The live resource differs from what was approved. It is **detected, not auto-repaired**. Someone or
something changed it outside InfraPilot. It is noticed on the next full sweep (every `FULL_SWEEP_EVERY`
passes, about 5 minutes by default); the drift gauge keeps its value between sweeps.
1. `kubectl logs -l app=infrapilot-reconciler | grep DRIFT` lists the request and each difference.
2. If the live value is the intended one, submit a new request that says so. If the approved value
   is right, `POST /v1/requests/{id}/repair`; it needs the same approvals as the original (two humans for prod).
3. Some Kafka repairs are refused as unsafe (more partitions, different replication factor): those need a
   human with a reassignment plan.

## unmanaged
An approved request names something that already existed and InfraPilot did not create (a topic made by hand, for instance). InfraPilot will not repair or
delete it, and the request shows as **unmanaged** in the console. It is noticed on the next full sweep.
1. `kubectl logs -l app=infrapilot-reconciler | grep UNMANAGED` lists the requests.
2. If the existing resource is the one the team wants, `POST /v1/requests/{id}/adopt` (same approvals as the original). Approving it writes nothing to the platform; it only records that InfraPilot now manages it, so drift is reported from then on.
3. If it is a name clash, retire the request (this closes it and frees its quota, and deletes nothing) and have the team ask for a different name.

## pass-errors
`Pass` returns an error when the approved-request source (Postgres) cannot be read. Check database
reachability and the `infrapilot-reconciler-secrets` Secret.

## approvals-stuck
A request has waited for approval more than four hours (`infrapilot_oldest_pending_seconds`). Open the
console as an operator: the Operations page shows how many are waiting and the age of the oldest.
1. Find who can approve: a platform approver (one is enough off production, two different people on it).
2. If nobody is available, nothing is broken: the request expires on its own after the approval window.
3. If approvers say they see nothing, check that they signed in with the approver role and not a tenant role.

## ops-snapshot-failing
The API could not read its open requests for two minutes (`infrapilot_ops_snapshot_ok` is 0), so the pending,
oldest-pending and pool gauges are frozen at old values and the approval and pool alerts cannot be trusted.
1. Check the database first: `/readyz` on an API pod returns 503 when Postgres is unreachable.
2. Look at the API log for `ops snapshot failed` and its error.
3. It clears by itself on the next successful read (every 15 seconds).

## reconciler-failing
The leader could not check, apply or repair some approved requests for ten minutes
(`infrapilot_reconciler_failed_requests` is above 0). Passes still complete, so the leadership and last-pass alerts stay quiet.
1. Read the reconciler log for `could not reconcile some requests`: it gives the count and the first ids.
2. The usual cause is a backend that cannot be reached (Kafka brokers, Elasticsearch, Redis): check it and the network path
   and credentials from the reconciler pod.
3. A drift check that errors on every pass (for example Elasticsearch answers in a shape the backend does not expect) also
   counts here. The request is then listed with its id, and no drift is reported for it until the check works.
4. It clears on the first pass where every request is handled. A request that fails 5 applies in a row becomes a dead letter
   and has its own alert.

## pool-nearly-full
A shared pool (Kafka, Elasticsearch or Redis) is above 80% counting what pending requests would reserve.
Above the watermark (85% by default) new requests that need that pool are refused.
1. The console's Operations page lists each pool with used, reserved and percent.
2. Free room (delete unused topics or indices) or add capacity and update `capacity` in the limits file.
3. Remember the numbers come from the limits file, not live metrics, so keep them current.

