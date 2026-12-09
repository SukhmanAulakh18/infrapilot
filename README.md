# PlatformHub

A self-service control plane for shared Kafka, Elasticsearch and Redis platforms.
Teams (or their AI agents) request a topic, index or Redis namespace; PlatformHub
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
export PLATFORMHUB_SECRET="$(openssl rand -hex 32)"   # >= 32 bytes, required
go run ./cmd/platformhub                              # in-memory store, dev only
# DATABASE_URL=postgres://... switches to Postgres
# API on 127.0.0.1:8080, /metrics on 127.0.0.1:9090 (a separate port by design)
```

```bash
go test -race ./...            # unit + property + fuzzer tests, no services needed
./scripts/pg-test.sh -v        # Postgres integration tests in a throwaway container
```

Numbers you can regenerate: `go test -v ./... | grep -c -- '--- PASS'` gives 91
results (including subtests), plus 6 Postgres integration tests. Benchmarks on
packing and forecasting use **synthetic** workloads and say so in `docs/DESIGN.md`.

## Not built yet

Kafka and Elasticsearch adapters (Redis is real: shared rate limiter and namespace
backend, tested with `./scripts/redis-test.sh`); a container image (the Dockerfile has
not been built here); no LLM is called anywhere (agent behaviour is deterministic by design);
no UI or CLI binary beyond the MCP server.
