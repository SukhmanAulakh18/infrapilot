# InfraPilot status

Current state of the project, what has been verified and how, defects found along the way,
and what remains. Counts are produced by commands in the [README](../README.md); re-run them
before quoting a figure.

**Summary.** The governance core (identity, authorization, policy, quota, capacity, approvals,
tamper-evident audit) is complete and tested on real Postgres. The Redis path is proven end to
end. Kafka and Elasticsearch provisioning is implemented and verified against real service
containers in CI, but not yet against production-like clusters.

## Components

| Area | Package(s) | State | Evidence |
|---|---|---|---|
| Identity | `auth` | Done | Ed25519 (server holds public key only) or HS256 for dev; one algorithm per verifier; rejects `alg:none`, algorithm confusion, tampering, expiry, wrong issuer or audience; tokens capped at 24 h; future `iat` rejected. JWKS key sets with rotation; every token has a unique id; revocation list (per token or per subject) shared through Postgres |
| Authorization | `rbac` | Done | Role by permission by own/other-tenant matrix; cross-tenant is "not found"; only humans approve; agent tokens cannot hold approve or apply |
| Policy | `policy` | Done | Kafka, Elasticsearch, Redis and Kubernetes rules; deny by default; every denial has a code, message and fix |
| Fair share, forecasting, cost | `alloc`, `forecast`, `cost` | Done | Property tests; benchmarks use synthetic data and are labelled as such |
| Quota, capacity, cost in `plan` / `submit` | `service` | Done | Pending and approved requests reserve capacity; cross-replica exclusion by Postgres advisory lock |
| Approval workflow | `service` | Done | One approver non-prod, two distinct approvers prod, expiry, self-approval refused |
| Audit | `service`, `pgstore` | Done | State changes and their audit entries commit atomically; SHA-256 hash chain, verify endpoint, 5-minute server-side verification with alert, append-only trigger |
| Storage | `pgstore`, `store` | Done | Row-locked updates; 30 concurrent approvers give one winner on both stores |
| REST API | `httpapi`, `cmd/infrapilot` | Done | JWT auth, per-subject rate limit (fails closed), strict JSON, 64 KiB cap |
| Web console | `console`, `httpapi` | Done | Embedded static UI at `/console/`; strict CSP, no storage, no injection sinks (tested); `/v1/me` and `/v1/requests`; checked in a real browser. Not yet released or deployed |
| Agent interface | `mcpserver`, `cmd/infrapilot-mcp` | Done | Twelve tools, no approve/apply/delete; runs on the real database; token re-checked before every call; untrusted text sanitized and flagged |
| Metrics and alerts | `metrics`, `deploy/prometheus` | Done | Separate metrics port; SLO burn-rate and audit-chain alerts |
| Leader election and fencing | `lock`, `redisstore` | Done | Real Redis: exclusivity, token rises on handover, owner-only release, 40-way contention |
| Reconciler | `reconciler`, `runner`, `backends`, `cmd/infrapilot-reconciler` | Done | Property test converges under failures, crashes and stale instances; policy re-checked before apply; dead-letter after repeated failure; drift detection; approved repairs run once, fenced |
| Console assistant | `assistant`, `POST /v1/assistant`, console Assistant tab | Done, opt-in | Plain words to a policy-checked draft via Claude; read-only and dry-run tools only, a person submits; tested with a stand-in model and in a real browser. Not tested: real Claude's answer quality ([ASSISTANT.md](ASSISTANT.md)) |
| Fix-first triage | `assistant.Triage`, `POST /v1/assistant/triage`, "What to do first" on On the platforms | Done, opt-in | The platform computes the problems and the allowed action for each; the model only orders them and says why, and cannot add, invent or approve anything. Tried once against a local 7B model (qwen2.5:7b) |
| Redis backend | `redisstore` | Done for record and access | Real Redis locally and in CI; atomic fencing script. Records the approved namespace, and a team can get a show-once password that becomes a real ACL user limited to its prefix and commands, with drift check, repair and retire. No memory cap: Redis cannot give a user one (docs/APPLIED.md) |
| Kafka backend | `kafkastore` | Verified in CI | Real broker in CI only; drift detected (not repaired) |
| Elasticsearch backend | `esstore` | Verified in CI | Real Elasticsearch in CI only; a new index named `<name>-<suffix>` inherits the approved settings |
| Deployment | `Dockerfile`, `deploy/k8s`, `deploycheck` | Partly verified | Manifests validated and posture tested; image built and Trivy-scanned in CI; API and reconciler images (v0.3.45) published, signed and attested; reconciler manifests added (never run in a cluster) |

## Verification

| Layer | How it runs | Covers |
|---|---|---|
| Unit, property, fuzz | `go test -race ./...` and CI `test` job | 516 results including subtests |
| Postgres | `scripts/pg-test.sh`, CI `integration` job | Store, concurrency, audit trigger, tamper detection, cross-replica capacity |
| Redis | `scripts/redis-test.sh`, CI `integration` job | Limiter script, lock, fencing, backend |
| End to end | `scripts/e2e-test.sh`, CI `integration` job | Submit, approve, two competing reconcilers, failover to a higher fencing token |
| Kafka, Elasticsearch | CI `integration` job only | Real topic and template creation and idempotence |
| Kubernetes namespaces | `scripts/k8s-test.sh` against a kind cluster; the `kubernetes` workflow runs it in CI when the backend, its RBAC or the script changes | Real quota, default limits, pod security, drift and repair, refusal to touch unmanaged namespaces, retirement waits for stored data |
| Supply chain | CI `security` and `image` jobs, `release` workflow | `govulncheck`, `gitleaks`, `semgrep`, image build and Trivy scan (HIGH/CRITICAL with a fix fail the build); actions pinned to commit SHAs |

47 integration test functions in total. Tests are mutation-checked: each safety rule below was
deliberately broken to confirm a test fails.

| Rule broken | Caught by |
|---|---|
| Self-approval allowed | Invariant fuzzer |
| Agent or service token may approve | Invariant fuzzer, RBAC regression |
| Prod needs only one approver | Invariant fuzzer |
| Reconciler skips the existence check, the policy re-check, or dead-lettering | Reconciler tests |
| A revoked token or subject is still accepted, a failed refresh un-revokes, or a non-human may revoke | Revoke, service and HTTP tests |
| A repair becomes desired state, runs unapproved, or is counted as capacity | Service repair tests |
| Kafka repair changes anything before refusing an unsafe repair | Kafka backend tests |
| Triage bounds removed; scales idle consumers | Triage tests |
| Fencing check removed (Redis, Elasticsearch) | Backend tests |
| Lock token never increases | Lock tests |
| Cross-replica capacity lock removed | Postgres integration test (overbooked 3 of 3 runs) |
| Deployment loosened (seven variants) | Manifest posture tests |

## Defects found and fixed

| # | Defect | Found by | Resolution |
|---|---|---|---|
| 1 | A tenant-developer who also held another role was blocked from legitimate cross-tenant work because the first matching role decided | Code audit | Any role that grants the permission wins; regression test |
| 2 | Elasticsearch access pattern `acme-*,other-*` passed a prefix check, exposing another tenant's indices | Code audit | Each pattern is validated against a strict tenant-prefixed expression; regression test |
| 3 | A service-kind token with an approver role could approve and count toward the prod quorum | External review | Approval requires a human token; fuzzer cast extended with a service actor |
| 4 | Tokens had no maximum lifetime and `iat` was not checked | External review | 24 h cap, future `iat` rejected; failing tests first |
| 5 | Two API replicas could overbook capacity (3 of 3 runs) while manifests ran two replicas | External review, then reproduced | Postgres advisory lock; Redis limiter wired into manifests and network policy; consistency test |
| 6 | Second apply of an existing Kafka topic failed on a real broker (the client returns "already exists" as the error value) | CI integration job | Handled in the adapter; unit test for error recognition |
| 7 | A spec reloaded from storage had no tier and failed the reconciler's policy re-check | Reconciler tests | Tier is never persisted by design; the reconciler's source re-attaches it from the authoritative lookup |
| 8 | A fairness property that I wrote (max-min beats first-come-first-served on Jain's index) was false | `rapid` counterexample | Replaced by a true property; Jain's index reported as a metric only |
| 9 | Audit entry was written after the state change, so a crash or audit failure could leave them inconsistent | Roadmap | Written in the same transaction; failure rolls back the change; failing-write tests on both stores |
| 10 | Two replicas starting together on a fresh database raced in the schema migration and one died | Live two-replica test | Migration runs under a Postgres advisory lock; test with 8 concurrent boots fails without it |
| 11 | The workflow token was denied creating a second package, so the first reconciler release (v0.2.0) published only the API image | Release run | Both images now share one package, told apart by tag |
| 12 | CI deprecations: unpinned actions, deprecated semgrep action | External review | Pinned SHAs; pinned semgrep CLI and `govulncheck` |

The external review's other points were checked against the code and found accurate, with one
exception worth recording: a committed `rapid` failure file was a stale artefact from an early
run (test data lacked a tier), replayed green, and was removed.

## Decisions on record

- Non-production requests need one approver (tenant admin or platform approver); there is no
  automatic approval.
- A token that lists no environments can use none (deny by default).
- Tier is decided by the server from the tenant record and never accepted from a client.
- No language model makes decisions. Agent behaviour is deterministic; the opt-in assistant and triage only draft,
  order and explain, with the platform's own result as the fallback ([ASSISTANT.md](ASSISTANT.md)).
- Policy is plain Go functions rather than Rego or Cedar (see [DESIGN.md](DESIGN.md)).

## Open items

Known limits and their mitigations are in [SECURITY.md](../SECURITY.md). Outstanding work:

1. Exercise Kafka and Elasticsearch against realistic multi-broker and multi-node clusters, and
   add scheduled repair proposals and Kafka partition reassignment.
2. Ship audit anchors to retention-locked object storage (local file implemented).
3. RS256/ES256 for providers without Ed25519; push-based revocation to remove the refresh lag.
4. Publish the container image to a registry and sign it; add a Helm chart.
5. Live cluster usage in place of the static `used_gb`; replace the illustrative numbers in the limits ConfigMap with real measurements.
6. Optional: a language-model step that phrases explanations only.
