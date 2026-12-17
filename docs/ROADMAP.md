# Roadmap

What is done, and what is deliberately later. Nothing here is promised by date.

## Done

- Request, approve, apply and audit flow for Kafka, Elasticsearch, Redis and Kubernetes namespaces, with a tamper-evident audit log.
- Leader-elected, fenced, idempotent reconciler with drift detection and approval-gated repair.
- Web console; REST API; MCP tools for agents (twelve, read and propose only), backed by the same
  Postgres as the API, with the token checked before every call.
- Request history (`GET /v1/requests/{id}/history`, the `request_history` tool, a History panel in the console).
- Sign in with a company identity provider: RS256 tokens from a JWKS, groups mapped to roles (`docs/AUTH.md`).
- Structured access log with request IDs. Refused lookups of request ids are capped per person per minute in the audit log (refused writes never are).
- Operations: `/readyz` (fails when the database is down), an Operations page for platform operators, queue and pool gauges, stuck-approval and pool-full alerts, a Grafana dashboard, and quota alert levels for teams. See `docs/OPERATIONS.md`.
- A console that explains itself: a signed-out welcome page, a How it works tab, role-aware hints, and `scripts/demo.sh` for a one-command local trial.
- An opt-in assistant that drafts and checks requests, and fix-first triage that orders what is wrong (the platform decides, the model only orders and explains), with an evaluation set (`docs/ASSISTANT.md`).
- Real Redis users with a show-once password, drift detection and retire, a live backend view, and a load tool (`docs/LOAD.md`).

## Next (small, no new dependencies)

- A browser redirect login in the console (OIDC authorization code with PKCE), so people do not paste tokens.
- Credentials for Kafka (ACLs) and Elasticsearch (roles and API keys) in the same show-once way as Redis, and a secret-store option for teams that want one. See `docs/APPLIED.md`.
- A tenant admin API, so tenants and tiers can be managed without `infrapilot-tenant` and database access.
- Tracing across API, reconciler and backends (OpenTelemetry), using the request ID already in place.
- Native `go test -fuzz` targets for the request decoder and the policy engine (today they have property tests and the stateful invariant fuzzer).
- Configurable rate limits (today fixed at 10 per second, burst 20, per subject).

## Later (needs a decision or a download)

- **Typed console script and browser tests.** TypeScript type-checking of `app.js` through JSDoc,
  and end-to-end tests with Playwright. Both need tools downloaded in CI; neither changes what ships.
- **Live service diagnostics.** Read-only tools for Kafka consumer-group lag, Elasticsearch cluster health and unassigned shards, and Redis memory and slow log, so an agent can look at the service and not only at what the reconciler last saw.
- **Live capacity.** Replace the static numbers in the limits file with metrics read from the clusters.
- **Real cluster verification.** Run the reconciler against a staging Kafka, Elasticsearch and Redis
  and record what it does. Nothing here has run in a real cluster yet.

## Not planned

- A framework rewrite of the console (see `DESIGN.md`, decision 14).
- Any path where a model approves, applies or deletes (decision 15).

## Raised in an outside review, not yet addressed

An outside read of the code listed these. They are written down here so nobody has to discover them.

- **Adopting existing resources.** Fixed: a resource InfraPilot did not create is reported as unmanaged and never repaired or deleted (docs/APPLIED.md). A person can adopt one deliberately with an approved action (`POST /v1/requests/{id}/adopt`). today you remove it or rename the request.
- **Fencing is checked, not enforced by the backend.** Several backends check the fencing token just before writing rather than as part of the write itself, so a very small window remains.
- **Capacity depends on configuration and estimates.** Pool sizes come from the limits file and some footprints from what the caller says they expect.
- **The Kubernetes role can delete any namespace on its own.** An admission policy now limits it to namespaces InfraPilot made, but that needs Kubernetes 1.30 or newer; on older clusters only the backend's own checks apply (docs/APPLIED.md).
- **One audit chain.** Appends are ordered through a single hash chain, which caps write throughput. It is measured, not guessed: writes flatten near 1,200 to 1,300 a second whatever the replica count (docs/LOAD.md). Fine for hundreds of requests a day; sharding the chain is the fix if it is ever not.
- **No multi-node validation** of Kafka or Elasticsearch (docs/CHAOS.md).
- **No Kafka ACLs or quotas, no Elasticsearch roles or API keys, no per-user Redis memory limit.** Fair-share is guidance when capacity runs out, not a running scheduler, and forecasting is not fed by live telemetry.
