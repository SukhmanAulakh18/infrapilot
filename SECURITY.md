# Security model and known limits

This document states what InfraPilot defends against and, just as importantly,
what it does not. Nothing here has been independently reviewed or penetration tested.

## Threat model

| Threat | Defence | Evidence |
|---|---|---|
| Agent approves or applies its own work | No such tool; RBAC rejects agents for approve/apply regardless of claimed roles | rbac matrix, fuzzer invariant I3, mutation-checked |
| Requester approves own request, or one person acts as two in prod | Separation of duties, distinct-approver quorum under a row lock | fuzzer I1, 30-way concurrent test on both stores |
| Cross-tenant access or discovery | Wrong-tenant reads return "not found", never "forbidden" | fuzzer isolation check, quiz-verified behaviour |
| Client picks a favourable tier | Tier is looked up server-side; it is never read from or written to JSON | `policy.Request.Tier` is `json:"-"`; source adapter re-attaches it |
| Privilege confusion from role ordering | Any granting role wins | regression test for a real bug found in review |
| Elasticsearch pattern smuggling (`acme-*,other-*`) | Each pattern validated against a strict tenant-prefixed regexp | regression test for a real bug found in review |
| Prompt injection via logs, descriptions, resource names | Untrusted text is sanitized, truncated, flagged; decisions never read it | triage injection test |
| Overbooking via concurrent submits | Check-and-reserve under a lock; pending counts as reserved | property test |
| Rewriting or deleting audit history | Append-only trigger; hash chain detects what the trigger cannot (superuser) | Postgres tamper test |
| Weakened deployment posture | Manifest invariants enforced in CI as tests | deploycheck + 7 negative cases |
| Stale or crashed reconciler overwriting newer work | Fencing tokens; level-triggered convergence | reconciler property test |
| Service or agent token used as an approver | `CanApprove` requires a human token; fuzzer includes a service-kind actor claiming every approver role | external-review finding; failing test first |
| Long-lived or future-dated tokens | `exp - iat <= 24h`, `iat` not in the future (1 min skew) | auth tests |
| Over-large or malformed requests | 64 KiB cap, strict JSON, per-subject rate limit that fails closed | httpapi tests |

## Known limits (read these)

1. **Audit write is not atomic with the state change.** A crash between them can leave a
   state change without its audit entry (or the reverse). Fix: write both in one
   database transaction. Not done.
2. **Truncating the newest audit entries is undetectable by the chain alone.** A valid
   prefix is still a valid chain. The head hash must be published somewhere the database
   owner cannot write (a separate log, object-lock bucket or ticket). Not implemented;
   a test documents the limit.
3. **Capacity check across replicas** is serialized by a Postgres advisory lock (tested: two replicas, 20 concurrent submits, exactly one accepted; without the lock it overbooked 3 of 3 runs). With the in-memory store (dev) it is per process only.
4. **The in-memory rate limiter is per process and never evicts idle keys.** Set
   `REDIS_ADDR` for the shared limiter; its Lua script is now tested against real Redis
   (burst, fractional refill, 100-way atomicity, key expiry). A Redis outage makes the API
   fail closed (requests rejected).
5. **Fencing is check-then-write for Kafka and Elasticsearch** (the Redis backend fences atomically in a script). A paused old leader could pass the check and write after a newer leader took over; the writes are idempotent and derived only from an approved request, so the worst case repeats authorized work. Existing topics/templates with different settings are not repaired (no drift detection).
5b. **Static cluster capacity.** Capacity, tier quotas and unit prices are placeholders,
   not live metrics.
6. **JWT is HS256 with a shared secret.** Anyone holding the secret can mint any identity
   (tokens are capped at 24 hours, which limits but does not remove that). `cmd/infrapilot-token`
   is a dev-only issuer. Production should use asymmetric keys from an identity provider.
7. **No TLS termination in the binary**; it expects an ingress or mesh.
8. **The container image has not been built or scanned** in this environment.
9. **Only the Redis reconciler backend is proven end to end** (namespace registration with atomic
   fencing, tested against real Redis). Kafka and Elasticsearch backends are not written, and
   the Redis backend records approved limits rather than configuring a managed Redis service.
10. **Approver agent check is redundant by design** in triage (RBAC already rejects agents);
    removing the explicit check does not fail a test.

## Reporting

This is a personal learning project. Open a GitHub issue; do not include real credentials.
