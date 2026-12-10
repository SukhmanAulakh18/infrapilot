# InfraPilot

A self-service control plane for shared Kafka, Elasticsearch and Redis platforms.
Teams (or their AI agents) request a topic, index or Redis namespace; InfraPilot
authenticates, authorizes, policy-checks, capacity-checks, routes for approval
(two people for prod), audits every decision, and hands approved work to an
idempotent reconciler.

**Status: working control plane, simulated backends.** It decides, approves and
audits for real. It does **not yet create real topics, indices or keys**: the
reconciler runs against a fake backend and the incident-triage slice runs against a
deterministic simulator. See [SECURITY.md](SECURITY.md) and
[docs/STATUS.md](docs/STATUS.md) for the honest list of gaps.

## What is distinctive

| Property | How it is shown |
|---|---|
| Agents can never approve or apply | No such MCP tool exists; RBAC also rejects the agent kind even if a token *claims* an approver role. A **stateful fuzzer** drives random action sequences across 12 actors and checks the invariants after every step. |
| Prod needs two distinct approvers, neither the requester | Same fuzzer, plus 30 concurrent approvers on both the in-memory and the Postgres store produce exactly one winner. |
| Audit history is tamper-evident | SHA-256 hash chain; a Postgres test disables the append-only trigger as superuser, edits a row, and `verify` pinpoints it. The server re-verifies every 5 minutes and exports a gauge with a paging alert. |
| Denials explain themselves | Every policy, quota or capacity denial carries a concrete `fix`, including the tenant's weighted max-min fair share under contention. |
| Untrusted text cannot steer agents | Text written by other users reaches agents only as sanitized, truncated, flagged data. A test proves an injected log line changes nothing in the triage decision. |
| Deployment posture is a test | Manifests are checked for restricted Pod Security, no SA token, read-only rootfs, dropped capabilities, default-deny network policy. The checker is itself shown to fail on 7 weakened variants. |
| Tests are shown to be able to fail | The fuzzer, reconciler, triage and manifest checks were each **mutation-checked**: deliberately breaking a rule fails a test. |

## Architecture

```
 REST API ──┐                       ┌─ policy (Kafka/ES/Redis rules, with fixes)
 CLI ───────┼─► auth (JWT) ─► rbac ─┼─ capacity + quota + weighted max-min fair share
 MCP agent ─┘    rate limit         ├─ cost showback
                                     └─ approval workflow (1 non-prod / 2 prod, expiry)
                                              │ every allow/deny
                                              ▼
              Store (memory | Postgres: row-locked updates, append-only hash-chained audit)
                                              │ approved requests
                                              ▼
              reconciler (level-triggered, idempotent, fenced, policy re-check, dead-letter)
                                              ▼
                                  Kafka / Elasticsearch / Redis   (simulated today)
```

Packages: `rbac`, `auth`, `policy`, `alloc` (fair share), `placement` (rack-aware
bin packing), `cost`, `forecast` (Holt-Winters), `sizing` (Little's law), `ratelimit`,
`service`, `httpapi`, `mcpserver`, `metrics`, `reconciler`, `triage`, `deploycheck`.
Design rationale and rejected alternatives: [docs/DESIGN.md](docs/DESIGN.md).

## Run it

```bash
export INFRAPILOT_SECRET="$(openssl rand -hex 32)"   # >= 32 bytes, required
go run ./cmd/infrapilot                              # in-memory store, dev only
# DATABASE_URL=postgres://... switches to Postgres; REDIS_ADDR=... shares the rate limiter
# API on 127.0.0.1:8080, /metrics on 127.0.0.1:9090 (a separate port by design)
```

In another terminal, mint a dev-only token and call it:

```bash
TOKEN=$(go run ./cmd/infrapilot-token -sub dana -roles tenant-developer -tenant acme)
curl -s -X POST localhost:8080/v1/plan -H "Authorization: Bearer $TOKEN" -d '{
  "type":"kafka_topic","tenant":"acme","env":"prod","name":"acme.orders.events",
  "partitions":6,"replication_factor":1,"min_isr":1,"retention_days":7,"cleanup_policy":"delete"}'
# -> denied, with a concrete fix for each violation
```

```bash
go test -race ./...            # unit + property + fuzzer tests, no services needed
./scripts/pg-test.sh -v        # Postgres tests in a throwaway container (local image)
./scripts/redis-test.sh -v     # Redis limiter, lock and backend tests (local image)
./scripts/e2e-test.sh -v       # submit -> approve -> leader reconciles, Postgres + Redis
```

CI also runs Kafka and Elasticsearch integration tests against real service
containers (the `integration` job); those two have not been run on a developer
machine. Tokens live at most 24 hours (`auth.MaxTTL`).

Numbers you can regenerate: `go test -v ./... | grep -c -- '--- PASS'` gives 91
results (including subtests), plus 6 Postgres integration tests. Benchmarks on
packing and forecasting use **synthetic** workloads and say so in `docs/DESIGN.md`.

## Real vs simulated (read before quoting this)

| Part | State |
|---|---|
| Control plane: auth, RBAC, policy, quota, capacity, approvals, audit | Real, unit and property tested, Postgres-tested |
| Redis: shared rate limiter, leader lock, fencing, namespace backend | Real, tested against real Redis |
| Kafka topic backend, Elasticsearch index-template backend | Written; unit-tested with fakes; real-service tests run in CI only |
| Reconciler binary (`cmd/infrapilot-reconciler`) | Builds; the Redis path is proven end to end, Kafka/ES paths rely on CI |
| Incident triage | Runs on a deterministic simulator, not a live cluster |
| Container image | Dockerfile written, never built here |
| Language model | None is called anywhere |

Do not describe this as a Kafka or Elasticsearch provisioner until those two
backends have been exercised against real clusters outside CI.
