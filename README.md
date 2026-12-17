# InfraPilot

[![CI](https://github.com/SukhmanAulakh18/infrapilot/actions/workflows/ci.yml/badge.svg)](https://github.com/SukhmanAulakh18/infrapilot/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/go-1.27-00ADD8?logo=go&logoColor=white)
![License: MIT](https://img.shields.io/badge/license-MIT-green.svg)

**A governed self-service control plane for shared Kafka, Elasticsearch, Redis and Kubernetes platforms,
built so that AI agents can propose infrastructure changes but only humans can approve them.**

Teams request a topic, an index template, a Redis namespace or a Kubernetes namespace through a REST API or an MCP
agent. InfraPilot authenticates the caller, authorizes the action, checks platform policy,
quota and capacity, collects the right approvals (two distinct people for production), writes a
tamper-evident audit record, and hands approved work to an idempotent, leader-elected
reconciler that applies it. What "applied" means for each resource, including that no credentials are created yet, is in [docs/APPLIED.md](docs/APPLIED.md).

<p align="center"><a href="docs/assets/console-request.png"><img src="docs/assets/console-request.png" alt="The InfraPilot console: a production Kafka topic with two human approvals, its journey and its history" width="900"></a></p>

**Try it in a minute, no token:** `scripts/sandbox.sh` starts a sandbox where you pick a made-up person on the sign-in page and switch between them (see [showing it to someone](docs/SHOWCASE.md)). `scripts/demo.sh` starts InfraPilot with sample requests and prints a sign-in token for a developer, two approvers and an auditor. The page you open explains what you are looking at. See also the [project page](docs/index.html) and [how an AI agent uses it](docs/AGENTS.md).

**Prove it works:** with the Compose stack running (`deploy/compose/init.sh`), `scripts/walkthrough.sh` pushes one request through the real system and checks more than twenty rules as it goes (with `BACKENDS=1 deploy/compose/init.sh`, also that the approved Kafka topic and Elasticsearch index template really exist on a real broker and node): forged tokens refused, policy denials with fixes, tenant isolation, nobody (and no AI agent) approving their own request, two different humans for production, withdraw and decline, the reconciler applying it, and the audit hash chain verifying. It exits non-zero if any rule fails.

> **Project status: working control plane, partially verified backends.** The governance core
> is complete and heavily tested. Kafka and Elasticsearch provisioning is implemented and
> exercised against real service containers in CI, but has not been run against production-like
> clusters. See [Verification status](#verification-status) before quoting any capability.

---

## Contents

- [Why this exists](#why-this-exists)
- [How a request flows](#how-a-request-flows)
- [Design principles](#design-principles)
- [Quick start](#quick-start)
- [API](#api)
- [Configuration](#configuration)
- [Architecture](#architecture)
- [Quality and evidence](#quality-and-evidence)
- [Verification status](#verification-status)
- [Repository layout](#repository-layout)
- [Roadmap](#roadmap)
- [Documentation](#documentation)

## Why this exists

Shared messaging, search and cache clusters are efficient, and dangerous: one team's
misconfigured topic, runaway index or unbounded cache can degrade everyone else's workloads.
The usual control is a ticket queue, which is slow, inconsistent and hard to audit. Replacing
it with self-service only works if the platform team can trust the guardrails, and if AI agents
(which are increasingly the ones filing requests) are structurally prevented from approving or
applying their own work.

InfraPilot is a small, readable implementation of those guardrails.

## How a request flows

```mermaid
flowchart LR
    A[REST / MCP agent] --> B[Authenticate<br/>signed token, 24h max]
    B --> C[Authorize<br/>RBAC + tenant isolation]
    C --> D[Policy<br/>Kafka / ES / Redis rules]
    D --> E[Quota, capacity<br/>fair share, cost]
    E --> F[Approval<br/>1 non-prod, 2 prod]
    F --> G[(Postgres<br/>hash-chained audit)]
    G --> H[Reconciler<br/>leader lock + fencing]
    H --> K[Kafka]
    H --> L[Elasticsearch]
    H --> M[Redis]
```

Every allow and deny, including reads of the audit log itself, is recorded. Every denial
carries a concrete, actionable fix.

## Design principles

| Principle | What it means here |
|---|---|
| **Agents propose, humans approve** | Agent tokens cannot hold approve or apply permissions, and the MCP server exposes no such tool. A service token cannot approve either. Approval requires a human identity. |
| **Separation of duties** | Nobody approves their own request. Production needs two distinct approvers, neither the requester. |
| **Server cannot mint identities** | With EdDSA tokens the server holds only the public key. A verifier accepts exactly one algorithm, which closes algorithm-confusion attacks. |
| **Deny by default** | A token that lists no environments can use none. Unknown tenants, types and tiers are refusals. |
| **Tenants cannot see each other** | Access to another tenant's resource returns "not found", never "forbidden", so existence is not leaked. |
| **Decisions are deterministic** | Policy, capacity and fair share are plain, testable code. No language model decides anything (an opt-in assistant drafts and orders, and a person acts), and text written by users reaches agents only as sanitized, flagged data. |
| **Level-triggered reconciliation** | The reconciler compares desired and actual state on every pass and holds no memory it depends on, so crashes and restarts converge. |
| **Fenced writes** | Leadership is a Redis lock that issues monotonically increasing fencing tokens; backends reject writes from stale leaders. |
| **Tamper-evident history** | Each audit entry commits to the previous entry's SHA-256 hash. The server checks new entries every five minutes and re-reads the whole chain every hour, and alerts if it breaks. |

## Quick start

Shortest way to see it: run `scripts/demo.sh`. It starts InfraPilot with sample requests and prints a token for a developer, two approvers and an auditor. Open http://127.0.0.1:8080/console/, paste a token, and the page explains what you are looking at.

Requires Go 1.27 or newer. The default configuration uses an in-memory store and is for local
development only.

```bash
# Terminal 1: tokens are signed with Ed25519; the server holds only the public key.
go run ./cmd/infrapilot-token -keygen > .dev-keys.env 2>/dev/null    # git-ignored
set -a; source .dev-keys.env; set +a
go run ./cmd/infrapilot
# API:     http://127.0.0.1:8080
# Metrics: http://127.0.0.1:9090/metrics   (separate port by design)
```

Mint a development token in a second terminal (the issuer needs the private key, which the
server never uses) and ask the platform to plan a request:

```bash
set -a; source .dev-keys.env; set +a
TOKEN=$(go run ./cmd/infrapilot-token -sub dana -roles tenant-developer -tenant acme)

curl -s -X POST localhost:8080/v1/plan -H "Authorization: Bearer $TOKEN" -d '{
  "type": "kafka_topic", "tenant": "acme", "env": "prod", "name": "acme.orders.events",
  "partitions": 6, "replication_factor": 1, "min_isr": 1,
  "retention_days": 7, "cleanup_policy": "delete"
}'
# -> denied, with a concrete fix for each violation
```

For key rotation, publish a JWKS (`infrapilot-token -jwks` prints the entry for a private key) and set `INFRAPILOT_JWKS`; the server picks up changes without a restart.

A shared-secret mode exists for quick experiments: set `INFRAPILOT_SECRET` (32+ bytes) on both
the server and the token tool instead of the key pair. Setting both modes is refused at startup.

```bash
go test -race ./...            # unit + property + fuzz tests, no services needed
./scripts/pg-test.sh -v        # Postgres tests in a throwaway container (local image)
./scripts/redis-test.sh -v     # Redis limiter, lock and backend tests (local image)
./scripts/e2e-test.sh -v       # submit -> approve -> leader reconciles, Postgres + Redis
```

CI also runs Kafka and Elasticsearch integration tests against real service
containers (the `integration` job); those two have not been run on a developer
machine. Tokens live at most 24 hours (`auth.MaxTTL`).

## API

All endpoints except `/healthz` and `/readyz` require `Authorization: Bearer <token>`. Request bodies are
strict JSON capped at 64 KiB. Each subject is rate limited, and the limiter fails closed.

| Method and path | Purpose |
|---|---|
| `POST /v1/plan` | Dry run: policy, quota, capacity, fair share and cost showback, with fixes for any denial. |
| `GET /v1/me` | Who the token says you are, with hints for what a UI may offer (the server still authorises every action). |
| `GET /v1/requests` | The newest requests the caller may read, newest first (their tenant's; all tenants for all-tenant roles). `?limit=` 1 to 1000, default 200; `X-Truncated: true` when older ones were left out. Not audited, because the console polls it. |
| `POST /v1/requests` | Submit a request. Capacity is reserved atomically across replicas. |
| `GET /v1/requests/{id}` | Request status and approvers. |
| `GET /v1/requests/{id}/brief` | What an approver reads first: the platform's own facts and "look twice" flags for a waiting request (no model). Add `?summary=1` for a short plain-words summary from the assistant, if it is on. |
| `GET /v1/requests/{id}/history` | What happened to the request, oldest first: submitted, approved, declined or withdrawn, repaired, expired. Same access as the status. |
| `POST /v1/requests/{id}/approve` | Approve as a human with an approving role. |
| `POST /v1/requests/{id}/decline` | Close a pending request: the requester withdraws it, or a human approver declines it. Optional body `{"reason": "..."}` (200 characters at most). It is audited and frees the quota and capacity it reserved. An approved request cannot be declined. |
| `POST /v1/tokens/revoke` | Admin humans only. Revoke one token (`jti` or `token`) or every token a `subject` holds up to now. Audited. |
| `POST /v1/requests/{id}/adopt` | Propose taking over an approved resource that already existed and so shows as unmanaged. Needs the same approvals as the original; the body is ignored. Approving changes nothing on the platform: it only records that InfraPilot now manages it. |
| `POST /v1/requests/{id}/repair` | Propose restoring a drifted, approved resource to its approved settings. Needs the same approvals as the original; the body is ignored. |
| `POST /v1/requests/{id}/access` | A password for an approved Redis namespace, shown once and never stored (only its hash is). A person on the owning team only; agents get 403. The reconciler turns it into a Redis ACL user limited to the namespace's prefix. See [docs/APPLIED.md](docs/APPLIED.md). |
| `GET /v1/requests/{id}/access` | Whether that password is `none`, `pending` or `ready`. Never the password. |
| `GET /v1/requests/{id}/retire-plan` | Dry run of retiring an approved resource: what is deleted, what is left behind, what it frees, how many approvals. Changes nothing. Same team access as the status. |
| `POST /v1/requests/{id}/retire` | Propose deleting an approved resource. Body `{"confirm_name": "<the exact resource name>"}`. Needs the same approvals as the original (two people in production); the requester cannot approve. Nothing is deleted until they have, and the quota is freed only when the reconciler has really deleted it. |
| `GET /v1/audit` | The newest audit entries, oldest first (auditor role). `?limit=` 1 to 1000, default 200; `X-Truncated: true` when older ones were left out. |
| `GET /v1/audit/verify` | Walk the whole hash chain in batches (memory stays flat) and report the first inconsistency, if any. |
| `POST /v1/assistant` | The console assistant (off unless the server has `ANTHROPIC_API_KEY`): plain words in, a policy-checked draft out. It cannot submit or approve. See [docs/ASSISTANT.md](docs/ASSISTANT.md). |
| `POST /v1/assistant/triage` | What to fix first: the team's drifted, missing and failed items, ordered by the assistant, each with one action the platform allows (repair, wait, investigate, leave). Creates nothing. Same switch and limits as the assistant. |
| `GET /v1/quota` | The caller's team: reserved storage in each pool against its tier's quota, with a level (ok, warning over 80%, critical over 90%, over). Empty for a caller without a team. |
| `GET /v1/backend` | What was approved set against what the reconciler last found on Kafka, Elasticsearch, Redis and Kubernetes, per resource: matches, drifted (with what differs), missing, could not check, or not checked yet. A team sees its own; a platform role sees all. Read only. See [docs/OPERATIONS.md](docs/OPERATIONS.md). |
| `GET /v1/ops` | Operations summary (platform operator role, and agents, which may view capacity): queue, oldest pending request, pool use, and whether the limits are only illustrative. See [docs/OPERATIONS.md](docs/OPERATIONS.md). |
| `GET /healthz` | Liveness. |
| `GET /readyz` | Readiness, no token needed: 200 when the database answers, 503 when it does not (the answer is reused for one second). |

### Web console

`/console/` serves a browser UI from the same binary: requests with their approval **quorum** (one seat per
required human, filled as each signs), a per-request approval trail, plan-before-submit with policy, cost and
capacity, the audit log with chain verification, a role-aware **Take the tour** page whose every step opens the real thing (it can
fill a Redis, Kafka or Elasticsearch sample for your team), and an approver's brief on each waiting request. It is static files embedded in the binary: no build step,
nothing loaded from another origin. You paste a bearer token; it lives in that tab's memory and is never
stored, so a reload signs you out. A strict Content-Security-Policy forbids inline script and style, and the
code builds the page with `textContent` only. The look uses IBM's open-source Carbon design tokens (Gray 100 dark and White light, following your system setting): blue for a person acting, teal for times, purple for production; text and control colours are checked against WCAG contrast by a test. Every request shows its journey (submitted, checks, approvals, approved, reconciler) and every plan shows which check it stopped at. The server derives these stages (`flow` on `/v1/plan`, `/v1/requests`, `/v1/requests/{id}`); an approved request is never shown as applied, because the record cannot prove it. Set `CONSOLE=off` to stop serving it. Filters and the selected
request live in the URL, so a link opens the same view. Approve and repair are two-step buttons, and retiring a resource shows what it deletes and asks for its name to be typed; the server
enforces who may do what, so a button that appears for someone who cannot act simply gets a 403.

The MCP server (`cmd/infrapilot-mcp`) exposes twelve tools to an agent acting for one identity:
`list_my_resources`, `check_quota`, `check_backend`, `plan_request`, `explain_denial`, `forecast_capacity`,
`submit_request`, `request_repair`, `plan_retire`, `request_retire`, `request_status`, `request_history`. There is no approve, apply or
delete tool: `request_retire` only proposes, naming the resource twice (id and exact name), and a person still approves it. A test pins
the tool list. Set `DATABASE_URL` (and `LIMITS_FILE`) to the same values as the API and the agent sees the real platform; without
`DATABASE_URL` it runs on an empty in-memory demo and says so on standard error. The agent's token is checked again before every call, so it
stops working when it expires or is revoked.

## Configuration

Configuration is environment only. Secrets are never flags.

| Variable | Used by | Meaning |
|---|---|---|
| `REVOCATION_REFRESH` | API | How often to reload the token revocation list from the database; default `10s`, minimum `1s`. |
| `AUDIT_ANCHOR_FILE` | API | Append-only file of audit anchors; enables truncation detection. Put it outside the database owner's reach. |
| `INFRAPILOT_JWKS` | API | Path or URL of a JWKS of Ed25519 keys (rotation). Exactly one of this, the public key and the secret. |
| `INFRAPILOT_OIDC_JWKS` and `INFRAPILOT_OIDC_*` | API, MCP | Sign in with a company identity provider (RS256); see [docs/AUTH.md](docs/AUTH.md). |
| `INFRAPILOT_JWKS_REFRESH` | API | How often to re-read the JWKS; default `1m`, minimum `10s`. |
| `INFRAPILOT_PUBLIC_KEY` | API, MCP | Base64 Ed25519 public key; selects EdDSA, the server cannot mint tokens. Recommended. |
| `INFRAPILOT_SECRET` | API, MCP, token tool | HS256 shared secret (32+ bytes) for development. Exactly one of this and the public key. |
| `INFRAPILOT_PRIVATE_KEY` | token tool only | Base64 Ed25519 private key. Never give it to the server. |
| `DATABASE_URL` | API, reconciler | Postgres DSN. API falls back to an in-memory store if unset (dev only). |
| `REDIS_ADDR`, `REDIS_PASSWORD` | API, reconciler | Shared rate limiter, leader lock, fencing and Redis namespaces. |
| `LISTEN_ADDR`, `METRICS_ADDR` | API | Defaults `127.0.0.1:8080` and `127.0.0.1:9090`. |
| `KAFKA_BROKERS` | reconciler | Comma-separated brokers. Kafka requests are marked `apply_failed` if unset. |
| `ES_URL`, `ES_API_KEY` | reconciler | Elasticsearch endpoint and optional API key. |
| `RECONCILE_INTERVAL`, `INSTANCE_ID` | reconciler | Default `15s` and `hostname-pid`. |
| `INFRAPILOT_APPROVAL_WINDOW` | API, MCP server | How long a request may wait for its approvals, as a Go duration (`24h`). Default `1h`, allowed 5 minutes to 7 days. Set the same value on both. |
| `ANTHROPIC_API_KEY`, `ASSISTANT_MODEL`, `ASSISTANT_DAILY_LIMIT`, `ANTHROPIC_BASE_URL` | API | Turn on the console assistant and choose its model (default `claude-sonnet-5-5`); a free local model through Ollama works too (in Compose the key and URL are `ASSISTANT_API_KEY` and `ASSISTANT_BASE_URL`). Unset: off. See [docs/ASSISTANT.md](docs/ASSISTANT.md). |
| `FULL_SWEEP_EVERY` | reconciler | Default `20`. Every Nth pass checks that each approved resource still exists and has not drifted; the passes in between only create new ones. So a deleted or drifted resource is noticed within `20 × 15s`, about 5 minutes. |

## Architecture

```mermaid
flowchart TB
    subgraph Entry
      REST[cmd/infrapilot<br/>REST API + metrics]
      MCP[cmd/infrapilot-mcp<br/>agent tools]
    end
    subgraph Core[Governance core]
      AUTH[auth]-->RBAC[rbac]-->POL[policy]
      POL-->CAP[capacity / quota<br/>alloc / cost]
      CAP-->SVC[service<br/>workflow + audit]
    end
    subgraph State
      PG[(Postgres<br/>row locks, append-only audit)]
      RD[(Redis<br/>limiter, lock, fence)]
    end
    subgraph Apply[cmd/infrapilot-reconciler]
      RUN[runner<br/>leader gate] --> REC[reconciler] --> RT[backends router]
    end
    REST --> AUTH
    MCP --> AUTH
    SVC --> PG
    REST -.rate limit.-> RD
    PG --> REC
    RUN -.lock.-> RD
    RT --> KB[kafkastore]
    RT --> EB[esstore]
    RT --> RB[redisstore]
```

Supporting packages: `forecast` (Holt-Winters with
prediction intervals), `metrics` (Prometheus text format), `deploycheck` (turns the Kubernetes security posture into
tests).

## Quality and evidence

The test suite is designed to show that the safety properties hold and that the tests can fail.

| Technique | What it covers |
|---|---|
| **Stateful invariant fuzzing** | `rapid` drives random sequences of submits, approvals, clock jumps and reads across 13 actors (including an agent and a service token claiming every approving role), asserting after every step that approval rules, tenant isolation and audit completeness hold. |
| **Mutation checking** | Rules were deliberately broken (self-approval, agent approval, prod quorum, fencing, hard bounds, leader token, cross-replica lock) to confirm a test fails each time. |
| **Concurrency tests on real databases** | 30 concurrent approvers yield exactly one winner on both stores. Two API replicas submitting 20 concurrent requests accept exactly one that fits. 40 concurrent audit writers produce one valid chain. |
| **Tamper tests** | A Postgres superuser disables the append-only trigger and edits history; verification pinpoints the entry. |
| **Property tests** | Fair share, proposals and the reconciler's convergence under failure, crash and stale-instance races. |
| **Manifest posture tests** | Restricted Pod Security, read-only root filesystem, dropped capabilities, no service-account token, default-deny network policy and replica/Redis consistency, with seven weakened variants proven to fail. |

Current counts: 515 unit test results (including subtests) and 47 integration test functions (the ones behind the `integration` build tag) across
Postgres, Redis, Kafka, Elasticsearch, the leader lock and an end-to-end flow.

```bash
go test -race ./...             # unit, property and fuzz tests; no services needed
./scripts/pg-test.sh            # Postgres integration (throwaway container)
./scripts/redis-test.sh         # Redis limiter, lock, fencing, backend
./scripts/e2e-test.sh           # submit -> approve -> leader reconciles (Postgres + Redis)
```

CI runs all of the above, plus Kafka and Elasticsearch integration tests, `govulncheck`,
`gitleaks` and `semgrep`, with third-party actions pinned to commit SHAs. Integration tests
have found real defects that fake-based tests could not, for example Kafka returning "topic
already exists" as an error value rather than a response field.

## Verification status

| Component | State |
|---|---|
| Authentication, RBAC, policy, quota, capacity, approvals, audit chain | Implemented. Unit, property and Postgres tested. |
| Redis rate limiter, leader lock, fencing, namespace backend | Limiter, lock and fencing implemented and tested against real Redis. The namespace backend registers the approved namespace, and when a person asks it creates a real ACL user limited to the prefix (tested against real Redis, including that other keys and dangerous commands are refused). It enforces no memory limit ([docs/APPLIED.md](docs/APPLIED.md)). |
| Kafka topic backend (`franz-go`) | Implemented. Tested against a real broker **in CI only**. Drift is detected and logged; repair needs human approval. |
| Elasticsearch index-template backend | Implemented. Tested against real Elasticsearch **in CI only**. |
| Container image | Built and Trivy-scanned in CI on every push. API and reconciler images (v0.3.37) are published to GHCR, signed (keyless cosign) and attested; see [docs/RELEASING.md](docs/RELEASING.md). Never run in a real cluster. |
| Language model | None is called anywhere. Agent behaviour is deterministic by design. |

Known limits (anchor storage location, HS256 shared secret,
single-Redis lock, static capacity numbers) are listed with their mitigations in
[SECURITY.md](SECURITY.md). Do not describe InfraPilot as a production Kafka or Elasticsearch
provisioner until the backends have been exercised against real clusters outside CI.

## Repository layout

```
cmd/
  infrapilot/              REST API server (+ /metrics on a separate port)
  infrapilot-mcp/          MCP server exposing agent tools for one identity
  infrapilot-reconciler/   leader-elected reconciler for Kafka, Elasticsearch, Redis, Kubernetes
  infrapilot-token/        development-only token issuer
  infrapilot-tenant/       creates a tenant (or changes its tier) in Postgres
internal/
  rbac, auth, policy       identity, permissions, platform rules
  service, httpapi         workflow, audit chain, REST handlers
  alloc, cost, forecast    fair share, showback, forecasting
  reconciler, runner,
  lock, backends           level-triggered applying, leader gating, fencing
  redisstore, kafkastore,
  esstore                  real backend adapters
  mcpserver, metrics,
  ratelimit, deploycheck   agent tools, Prometheus, limiter, manifest posture tests
deploy/                    hardened Kubernetes manifests, Prometheus SLO alerts
scripts/                   throwaway-container integration test runners
docs/                      DESIGN.md (decisions), STATUS.md (progress and findings)
```

## Roadmap

1. Run the Kafka and Elasticsearch backends against realistic multi-broker and multi-node
   clusters, and add scheduled repair proposals and Kafka partition reassignment.
2. Ship audit anchors to retention-locked object storage (local anchor file exists).
3. Support RS256/ES256 for identity providers that cannot issue Ed25519, and push revocations to replicas instead of polling.
4. Enforce signatures at admission; add a Helm chart.
5. Optional language-model step that only phrases explanations, with the deterministic report
   as the fallback.

## Documentation

- [docs/DESIGN.md](docs/DESIGN.md): prior art, decisions and the alternatives not chosen.
- [docs/SHOWCASE.md](docs/SHOWCASE.md): how to show it to someone with no token: the sandbox, a five-minute script, the design decisions and what is not real yet.
- [docs/LOAD.md](docs/LOAD.md): measured throughput and latency, and how to re-run it.
- [docs/DEPLOY.md](docs/DEPLOY.md): packaging and hosting: Docker Compose now, Kubernetes, then a cloud.
- [docs/AUTH.md](docs/AUTH.md): sign in with your company identity provider (Okta, Entra ID, Keycloak, and similar).
- [docs/OPERATIONS.md](docs/OPERATIONS.md): for platform engineers and SREs: probes, the Operations page, quota alerts, metrics, alerts and a Grafana dashboard.
- [docs/AGENTS.md](docs/AGENTS.md): connecting an AI agent, with real tool output.
- [docs/ROADMAP.md](docs/ROADMAP.md): what is done, what comes next, and what is deliberately not planned.
- [docs/STATUS.md](docs/STATUS.md): progress, review findings and what remains.
- [SECURITY.md](SECURITY.md): threat model and known limits.

Released under the [MIT License](LICENSE).
