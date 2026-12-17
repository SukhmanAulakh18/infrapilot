# Operating InfraPilot

For platform engineers and SREs. What to watch, where, and what to do about it.

## Probes

| Path | Port | Use | Fails when |
|---|---|---|---|
| `/healthz` | API | liveness | the process is stuck (always 200 if it can answer) |
| `/readyz` | API | readiness | the database does not answer within 2 seconds |
| `/healthz` | reconciler | liveness | the loop has not made progress recently |

Kubernetes readiness uses `/readyz`, so a replica that lost its database leaves the Service instead of serving errors.

## The Operations page

Platform operators see an **Operations** page in the console (`GET /v1/ops`): requests waiting for approval and the age
of the oldest, approved requests held in place, the capacity watermark, and each shared pool's used and reserved space.
Tenant users do not see it, and the API refuses them.

## On the platforms: approved against live

The **On the platforms** page (`GET /v1/backend`, and the `check_backend` tool for agents) sets each approved resource against what
the reconciler last found on Kafka, Elasticsearch, Redis or Kubernetes: *matches*, *drifted* (with what differs, such as retention 7 days
approved and 30 live), *missing*, *could not check* (the platform did not answer) or *not checked yet*. Drifted ones lead the list and
link to the request, where a person proposes a repair. A team sees its own resources; a platform role sees every team's.

How it works: the reconciler records what each pass saw in the `backend_state` table. New resources are recorded the pass they are
created; every full sweep (`FULL_SWEEP_EVERY`, 20 passes by default) re-checks all of them and removes records for resources that
are gone. If the newest record is older than 15 minutes the page says the reconciler may not be reporting, so a dead reconciler
cannot leave a green picture up for ever. Limits: it lists only approved resources, so something created by hand on the platform
is not shown, and a Redis resource "matches" when its record exists (see docs/STATUS.md).

## Quota alerts

Teams see their own quotas on the Requests page. A bar turns amber at 80%, red at 90%, and "over quota" above 100%,
and a banner names the pool. The same levels are in `GET /v1/quota` and the MCP `check_quota` tool
(`level` is `ok`, `warning`, `critical` or `over`), so an agent can warn before it submits. Counts include pending requests,
because they reserve room.

## Metrics

`/metrics` (port 9090) is Prometheus text. Besides HTTP rate, errors and latency per route:

| Metric | Meaning |
|---|---|
| `infrapilot_ops_snapshot_ok` | 1 when the queue and pool gauges are fresh, 0 when the database could not be read (they are then stale; alert `InfraPilotOpsSnapshotFailing`) |
| `infrapilot_requests_pending` | requests waiting for a person |
| `infrapilot_oldest_pending_seconds` | age of the longest wait |
| `infrapilot_requests_approved_open` | approved requests the reconciler maintains |
| `infrapilot_pool_<kind>_gb_utilization_ratio` | used plus held by open requests, over capacity, 0 to 1 |
| `infrapilot_audit_chain_ok` | 1 while the audit hash chain verifies |
| `infrapilot_reconciler_*` | leader, passes, applies, repairs, dead letters, drift |
| `infrapilot_reconciler_failed_requests` | approved requests the leader could not check, apply or repair in its last pass (0 on a standby) |

Queue and pool gauges are refreshed every 15 seconds.

## Alerts and dashboard

`deploy/prometheus/alerts.yml` holds the rules: error-budget burn, latency, down, audit chain, revocation staleness,
reconciler leadership, dead letters, drift, approvals stuck over 4 hours, and pools above 80%. Each links to a section in
[RUNBOOK.md](RUNBOOK.md), and a test fails if one does not.

`deploy/prometheus/grafana-dashboard.json` imports into Grafana: request rate, error ratio, p95 latency, the approval
queue, audit chain, pool use, reconciler leadership, drift and applies. Pick your Prometheus data source at the top.

Not done: tracing across the API, reconciler and backends, and live capacity from the clusters (pool sizes come from the limits file).

## Approval window, declining and releasing capacity

A request waits for its approvals for `INFRAPILOT_APPROVAL_WINDOW` (default `1h`, 5 minutes to 7 days; set the same
value on the API and the MCP server). After that it expires and the requester has to ask again, so for production
(two different people) choose a window that covers your approvers' working hours.

A pending request can be closed early: the requester withdraws it, or a human approver declines it
(`POST /v1/requests/{id}/decline`, or the Withdraw and Decline buttons in the console). Either is audited with who and
why, and the quota and capacity it reserved are free at once. **An approved request cannot be declined.** To remove an approved resource, retire it.

## Retiring a resource

Retiring deletes what an approved request made, frees its quota and lets the name be requested again. It is the reverse of
asking and goes the same way: the team asks (`POST /v1/requests/{id}/retire`, or *Retire this resource* in the console, which
shows the dry run and wants the resource's exact name typed), people approve (one in dev and staging, two different people in
production, never the requester), and only then does the reconciler delete it. `GET /v1/requests/{id}/retire-plan` shows what
it would do without changing anything.

What each backend deletes:

| Backend | Deleted | Left alone |
|---|---|---|
| Kafka topic | The topic **and every message in it**. This cannot be undone. | Nothing else. Names that are empty, start with `_`, or hold `*` or `?` are refused. |
| Elasticsearch | The index template only. | **The indices and their data are not deleted**; delete them yourself once you are sure. |
| Redis | The namespace's registration record. | No keys and no user exist to remove. |

The quota is freed when the delete has happened, not when it is approved, so a failed delete never frees quota for storage that
still exists. A deleted-already resource counts as success, so a retried pass is safe. If the delete fails after the attempt
limit, the retirement ends as `retire_failed`, the resource stays approved (and is kept in place again), and the team can ask
again. Every step is in the audit log. The reconciler exports `infrapilot_reconciler_retired_total`.

## Database schema at start

Every process that opens the database (API, reconciler, MCP server) checks a `schema_version` row first. When it matches
the schema in this release, nothing is changed and no table lock is taken, so a restart never queues behind an open
transaction. A database from an older release is migrated once, under a lock that gives up after 5 seconds: if the
process exits at start with a lock timeout, another session is holding a lock on `requests` or `audit`; find it with
`SELECT * FROM pg_stat_activity WHERE state <> 'idle'` and let it finish, then the restart succeeds.

## Requests that could not be applied

When the reconciler gives up on an approved request (the backend rejected it five times, or the policy re-check failed), the
request becomes `apply_failed`: the requester sees it in the console and the history, nothing was created, its quota and
capacity are released, and no later leader retries it. Fix the cause (see the dead-letter section of `docs/RUNBOOK.md`) and
submit a corrected request.
