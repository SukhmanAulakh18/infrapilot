# Security model and known limits

This document states what InfraPilot defends against and, just as importantly, what it does
not. The code has not been independently audited or penetration tested. Where a defence is
backed by a test, the test is named so the claim can be checked.

## Security properties

| Property | Mechanism | Evidence |
|---|---|---|
| Agents cannot approve or apply | No such MCP tool; RBAC rejects agent tokens for approve and apply whatever roles the token claims | RBAC matrix; invariant fuzzer; mutation-checked |
| Only humans approve | `CanApprove` requires a human token, so service and agent tokens cannot approve or count toward the prod quorum | Regression test (failing before the fix); fuzzer includes a service actor claiming every approving role |
| Separation of duties | Requester cannot approve; prod needs two distinct approvers under a row lock | Fuzzer; 30 concurrent approvers yield one winner on both stores |
| Tenant isolation | Access to another tenant's resource returns "not found", never "forbidden" | Fuzzer isolation check; RBAC matrix |
| Server-decided tier | Tier is read from the tenant record and is excluded from JSON in both directions; the reconciler re-attaches it | `policy.Request.Tier` is `json:"-"`; source adapter test |
| Role-order independence | Any role that grants a permission wins | Regression test for a defect found in audit |
| No pattern smuggling | Each Elasticsearch access pattern is validated individually against a tenant-prefixed expression | Regression test for a defect found in audit |
| Prompt-injection resistance | Text written by users is sanitized, truncated and flagged before an agent sees it; decisions never read it | Triage injection test |
| No capacity overbooking | Check-and-reserve is atomic in process and, with Postgres, across replicas by an advisory lock | Property test; two-replica integration test (overbooked in 3 of 3 runs without the lock) |
| Audit tied to state | Submit, approve and expire write the audit entry in the same transaction as the change; a rejected entry rolls the change back | Unit and Postgres tests; mutation-checked |
| Repair is approval-gated | A repair needs the original's approvals, copies its spec from the original, is excluded from desired state and capacity, runs once, fenced, and refuses unsafe Kafka changes without touching anything | Service, reconciler, backend, HTTP and Postgres tests; four rules mutation-checked |
| Audit anchors | Recorded (count, head) pairs detect truncation of newest entries and consistent rewrites; opt-in via `AUDIT_ANCHOR_FILE` | Unit and end-to-end tests; mutation-checked |
| Tamper-evident audit | Append-only trigger plus a SHA-256 hash chain; the server re-verifies the chain every five minutes and alerts on failure | Postgres tamper test with the trigger disabled by a superuser |
| Token revocation | Per-token and per-subject, human admin only, audited atomically, shared across replicas via Postgres, enforced in the request path; stale or unreadable list never un-revokes | Revoke, cache, service, HTTP and Postgres tests; five rules mutation-checked; two-replica live test |
| Key rotation | Key ids; a token must name a trusted key (no try-every-key fallback); empty key sets and failed refreshes never lock out or widen trust; verified live on the server binary | Auth tests incl. rotation overlap, revocation, wrong-kid and watcher tests; mutation-checked |
| Server cannot mint tokens | EdDSA mode: the server holds only a public key; a verifier accepts exactly one algorithm, so HS256-with-public-key forgeries fail; ambiguous configuration is refused at startup | Auth tests including the algorithm-confusion attack; smoke test |
| Bounded token lifetime | `exp - iat` at most 24 hours; future `iat` rejected beyond one minute of skew | Auth tests |
| Safe request handling | 64 KiB body cap, strict JSON, per-subject rate limit that fails closed | HTTP tests; Redis outage returns 503 |
| Fenced reconciliation | Leader lock issues increasing tokens; backends reject lower tokens; policy is re-checked before every apply | Redis, lock and reconciler tests |
| Hardened deployment | Restricted Pod Security, read-only root filesystem, dropped capabilities, no service-account token, default-deny network policy | Manifest posture tests, with seven weakened variants proven to fail |

## Known limits

Each limit lists its impact and what would close it.

1. **Denials and reads are audited in a separate transaction from the request.** Writes that
   change state (submit, approve, expire) now commit their audit entry in the same transaction,
   so a crash cannot leave a state change without its entry. A denial has no state change to
   keep consistent, but a crash between a denial and its entry would lose that entry. *Closes
   with:* an outbox or write-ahead record for denials.
2. **Anchoring is only as strong as where the anchors live.** With `AUDIT_ANCHOR_FILE` set, the
   server records (count, head hash) whenever the chain grows and checks every earlier anchor
   each cycle, which detects deleting the newest entries or consistently rewriting history. The
   file must sit somewhere the database owner cannot write (write-once volume, separate
   system); on the same host as the database it protects only against database-only attackers.
   Without the setting, truncation of the newest entries is undetectable. *Closes with:*
   shipping anchors to object storage with retention lock.
3. **Keys rotate and tokens can be revoked, with bounded delay.** `INFRAPILOT_JWKS` points at a
   file or URL of Ed25519 keys with key ids; the server re-reads it (default every minute) and
   swaps keys atomically. Removing a key retires every token it signed at the next refresh. A
   refresh that fails keeps the previous keys. The JWKS source is trusted: whoever can write it
   can mint identities. Only Ed25519 keys are used; RSA keys from an identity provider are
   ignored. Every token carries a unique id (`jti`); tokens without one are rejected.
   `POST /v1/tokens/revoke` (human admins only; audited in the same transaction) revokes one
   token (by `jti`, or by presenting the token) or every token a subject holds up to now; a
   token issued afterwards works, which is how access is restored. Revocations live in
   Postgres, so replicas share them and they survive restarts. The replica that handled the
   call enforces it immediately; others within `REVOCATION_REFRESH` (default 10 s). Startup
   fails if the list cannot be read, and a failed refresh keeps the last list, so a database
   blip never un-revokes anyone; the `InfraPilotRevocationListStale` alert fires when refresh
   keeps failing. Issue times are whole seconds, so a subject cutoff also covers tokens issued in
   the same second, and an issuer whose clock runs behind the server may see a fresh token
   revoked until its clock catches up. The MCP server checks its one token only at startup and
   does not consult the list; it is meant for short-lived tokens. *Closes with:* RS256/ES256
   for providers that cannot issue Ed25519, and push-based revocation to remove the refresh lag.
4. **Fencing is check-then-write for Kafka and Elasticsearch.** The Redis backend fences
   atomically in a script, but a paused old leader could pass the check on the other backends
   and then write after a newer leader took over. Writes are idempotent and derived only from
   an approved request, so the worst case repeats authorized work. *Closes with:* a fence the
   backend itself enforces.
5. **Drift is detected automatically; repair happens only when humans approve it.** The reconciler
   logs `DRIFT` when a live Kafka topic, Elasticsearch template or Redis namespace differs from
   what was approved. `POST /v1/requests/{id}/repair` (or the `request_repair` agent tool)
   opens a repair request that needs the same approvals as the original (two distinct humans in
   prod; the requester cannot approve their own) and whose spec is copied from the original,
   never from the client. Once approved the leader executes it once, fenced, and records the
   result. Kafka repair fixes configs and grows partitions that are fewer than approved; it
   refuses, changing nothing, when the topic has more partitions or a different replication
   factor (needs a manual reassignment). Elasticsearch repair rewrites the template only;
   existing indices keep their settings. Settings outside those compared, and resources created
   outside this system, are not inspected. The check for an already open repair is not atomic
   across replicas, which is harmless because repairs are idempotent. *Closes with:* scheduled
   repair proposals and Kafka partition reassignment.
6. **The leader lock uses a single Redis.** If Redis failover loses the key, two instances may
   briefly believe they lead. Fencing keeps this from corrupting state, but it is not a
   consensus lock.
7. **The in-memory store and rate limiter are single process.** Use Postgres and `REDIS_ADDR`
   for anything with more than one replica; the manifests do.
8. **Limits are static.** Tier caps, quotas, cluster capacity and prices come from an operator's
   validated `LIMITS_FILE` ([docs/LIMITS.md](docs/LIMITS.md)), but `used_gb` is whatever that file
   says, not a live metric, and changes need a restart. Without the file, illustrative defaults
   apply, with no cluster capacity check at all. *Closes with:* live usage from the clusters.
9. **No TLS in the binary.** It expects termination by an ingress or service mesh.
10. **Images are signed, attested and have an SBOM, but enforcement is not in the cluster.** A
    `vX.Y.Z` tag on a commit from `main` builds the API and reconciler images from digest-pinned
    bases (a test rejects tag-only `FROM` lines), runs the Trivy gate, publishes to GHCR, signs
    each by digest (keyless cosign tied to the release workflow), attaches a build-provenance
    attestation and a CycloneDX SBOM attestation, and verifies all of it before succeeding. The
    Kubernetes manifests must reference digests (tested). Dependabot proposes base, action and
    module bumps as PRs gated by CI. Not covered: nothing in the cluster rejects an unsigned
    image, and the SBOM lists what Trivy can see in the image (Go module build info and OS
    packages), not everything that influenced the build. Both images share one package.
    See [docs/RELEASING.md](docs/RELEASING.md). *Closes with:* an admission policy that requires
    a valid signature.
11. **Kafka and Elasticsearch backends are verified against real services in CI only**, not
    against multi-broker or multi-node clusters.
12. **Incident triage runs on a simulator**, not on a live cluster.

13. **The web console holds a bearer token in page memory.** It never writes it to storage or the URL,
    and a strict Content-Security-Policy plus `textContent`-only rendering (both tested) make script
    injection unlikely, but a token in memory is readable by any script that does run in the page. Use
    short-lived tokens. There are no cookies, so classic CSRF does not apply. The console shows or hides
    buttons from `/v1/me` hints only; every action is authorised again by the server. It has no
    single-sign-on flow yet: you paste a token. *Closes with:* an OIDC sign-in that keeps tokens out of
    the page.

One mutation survives by design: removing triage's explicit "approver must be human" check
changes nothing, because RBAC already rejects non-human approvers. Both layers are kept.

## Reporting a vulnerability

Please open a private security advisory on the GitHub repository, or an issue that contains no
credentials or exploit details. This is a personal project maintained without a service level.
