# Roadmap

What is done, and what is deliberately later. Nothing here is promised by date.

## Done

- Request, approve, apply and audit flow for Kafka, Elasticsearch and Redis, with a tamper-evident audit log.
- Leader-elected, fenced, idempotent reconciler with drift detection and approval-gated repair.
- Web console; REST API; MCP tools for agents (nine, read and propose only), backed by the same
  Postgres as the API, with the token checked before every call.
- Request history (`GET /v1/requests/{id}/history`, the `request_history` tool, a History panel in the console).
- Sign in with a company identity provider: RS256 tokens from a JWKS, groups mapped to roles (`docs/AUTH.md`).
- Structured access log with request IDs. Refused lookups of request ids are capped per person per minute in the audit log (refused writes never are).
- Operations: `/readyz` (fails when the database is down), an Operations page for platform operators, queue and pool gauges, stuck-approval and pool-full alerts, a Grafana dashboard, and quota alert levels for teams. See `docs/OPERATIONS.md`.
- A console that explains itself: a signed-out welcome page, a How it works tab, role-aware hints, and `scripts/demo.sh` for a one-command local trial.

## Next (small, no new dependencies)

- A browser redirect login in the console (OIDC authorization code with PKCE), so people do not paste tokens.
- Credentials for Kafka (ACLs) and Elasticsearch (roles and API keys) in the same show-once way as Redis, and a secret-store option for teams that want one. See `docs/APPLIED.md`.
- A tenant admin API, so tenants and tiers can be managed without `infrapilot-tenant` and database access.
- Tracing across API, reconciler and backends (OpenTelemetry), using the request ID already in place.
- A load test and a fuzz target for the request decoder and the policy engine.
- Configurable rate limits (today fixed at 10 per second, burst 20, per subject).

## Later (needs a decision or a download)

- **Typed console script and browser tests.** TypeScript type-checking of `app.js` through JSDoc,
  and end-to-end tests with Playwright. Both need tools downloaded in CI; neither changes what ships.
- **Suggest-only assistant.** A language-model helper in the console that explains a denial and
  drafts a corrected spec. It would only ever fill the form: the person still checks, submits and
  waits for human approval. Off by default, behind a flag, sending only the spec and the policy
  violations (never tokens or other tenants' data) to a model API the operator configures.
- **Live capacity.** Replace the static numbers in the limits file with metrics read from the clusters.
- **Real cluster verification.** Run the reconciler against a staging Kafka, Elasticsearch and Redis
  and record what it does. Nothing here has run in a real cluster yet.

## Not planned

- A framework rewrite of the console (see `DESIGN.md`, decision 14).
- Any path where a model approves, applies or deletes (decision 15).
