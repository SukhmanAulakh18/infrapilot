# PlatformHub status

Last updated after the audit that found and fixed two security bugs (see "Audit log" below).
Numbers here are from `go test -cover ./...` and `git log`; re-run them before quoting.

## What exists (all in `internal/`, pure Go, tests pass with `-race`)

| Package | Does | Tested by |
|---|---|---|
| `rbac` | 7 roles, 9 permissions, tenant isolation (cross-tenant = "not found"), self-approval ban, agents never approve/apply, prod two-person quorum | role x permission x own/other-tenant matrix |
| `auth` | HS256 JWT, secret >= 32 bytes, rejects `alg:none`, wrong alg, tampering, expiry, wrong iss/aud/key | token-attack table |
| `policy` | Kafka/ES/Redis rules, deny by default, every denial has code + message + fix | 28-case table + regression test |
| `alloc` | weighted max-min fair sharing (water-filling), Jain's index | rapid property tests |
| `placement` | rack-aware First-Fit-Decreasing for Kafka, ES shard balancing under 85% watermark, Redis sizing | rapid property tests + synthetic benchmark |
| `forecast` | additive Holt-Winters, prediction intervals, time-to-exhaustion (P50/P95), rolling backtest | synthetic data (labelled as such) |
| `sizing` | Little's law consumers, partitions >= consumers check | property test |
| `ratelimit` | token bucket: in-memory, plus an atomic Redis Lua script | in-memory tested; **Lua never run on real Redis** |
| `cost` | monthly showback from storage, throughput, memory | unit test |
| `service` | plan / submit / approve workflow, expiring approvals, audit log | unit + HTTP tests |
| `httpapi` | REST API: JWT auth, rate limit, strict JSON, 64 KiB cap, no leaked internals | 7 identities over real HTTP |
| `mcpserver` | 7 agent tools, per-tool RBAC, untrusted-text sanitising | real MCP client sessions |

## One request, end to end

1. Developer (or their agent) calls `plan_request` / `POST /v1/plan`.
   JWT verified -> rate limit per identity -> RBAC (`requests:create`, own tenant) ->
   server looks up the tenant's tier (the client can never choose it) -> policy rules run.
2. A denial returns every violation with a fix. Nothing is stored.
3. `submit_request` / `POST /v1/requests` runs the same checks, then stores a request in
   `pending_approval` with a 1 hour expiry. It needs 1 approval (non-prod) or 2 (prod).
4. Approvers call `POST /v1/requests/{id}/approve`. Refused if: not the right role, same person
   as the requester, same approver twice, request expired. Prod needs two distinct
   `platform-approver`s. Agents have no approve tool at all.
5. Status becomes `approved`. **Nothing applies it yet** (no reconciler): that is Phase 3.
6. Every allow and deny above wrote an audit entry. Only the `auditor` role can read them.

## Gaps against the spec (honest list)

- **State is in memory.** A restart loses everything. No Postgres store yet.
- No runnable REST server binary (only `cmd/platformhub-mcp`).
- No reconciler, Kafka change log, real Kafka/ES/Redis provisioning (Phase 3).
- `plan_request` returns policy + approvals but not yet cost estimate or capacity impact.
- Quotas are not enforced at submit time; `check_quota` shows tier limits only.
- No break-glass elevation, no audit mirror to Elasticsearch, no metrics, no Dockerfile or
  Kubernetes manifests, no README or SECURITY.md.
- Rate limiter's in-memory map never evicts old keys (unbounded growth).
- Coverage is lowest in `service` (61%) and `mcpserver` (77%).
- CI was written but its first run happened only when the repo was pushed; check the Actions tab.

## Audit log (what review found)

1. **RBAC role order bug (fixed):** holding `tenant-developer` and `platform-operator` together
   blocked cross-tenant actions, because the first matching role decided. Now any role that
   grants the permission wins.
2. **Elasticsearch access smuggling (fixed, security):** `acme-*,other-*` passed the
   "starts with acme-" check. The pattern must now be a single tenant-prefixed pattern.
3. Stale rapid counterexample file removed from the repo.
4. A property I wrote (max-min beats first-come-first-served on Jain's index) was false; rapid
   disproved it, and it is now a different, true property. See `DESIGN.md`.

## Things only you can do or decide

- [ ] Check the Actions tab on GitHub: did the first CI runs pass? (gitleaks may need setup.)
- [x] Decided: non-prod needs one approver (tenant-admin or platform-approver); no auto-approve.
- [x] Decided: a token with no `Envs` can use no environment (deny by default). Tokens must list them.
- [ ] Replace placeholder tier limits and unit prices with ones you can defend.
- [ ] Decide to use ponytail / graphify (neither installed). Both edit agent config; read first.
- [ ] Run the demo yourself once Phase 3 exists, so every claim in your README is something you ran.
- [ ] Never quote a number on a resume that you cannot regenerate with a command.
- [ ] Be able to explain, without notes: max-min fairness, FFD bin packing, level-triggered
      reconcile, why agents cannot approve, why cross-tenant returns "not found".
- [ ] Optional: GitHub branch protection and secret scanning on the repo.

## Later findings

5. **Tier is not persisted (design consequence, handled):** `Tier` is `json:"-"`, so a spec
   loaded from Postgres has no tier and would fail a policy re-check. The reconciler source
   re-attaches it from the authoritative lookup; a test pins this.
6. **A mutation survived:** removing triage's explicit "approver must be human" check does
   not fail a test because RBAC rejects agents first. Kept as defence in depth, documented.
7. **My own wrong expectation:** a capacity test assumed unweighted fair share; weighted
   max-min correctly gave the tier-A tenant 2/3. The code was right, the test was wrong.

## Done since the last status

Stateful invariant fuzzer; hash-chained audit with verify endpoint and Postgres tamper test;
cost, capacity, quota and fair share in `plan`/`submit`; runnable server with metrics and SLO
alerts; Dockerfile and hardened manifests with enforced-posture tests; reconciler with
crash/stale-instance property test; consumer-lag triage slice with bounded executor.

## Next up

1. Real adapters: Redis first (image is local), then Kafka and Elasticsearch (ask before pulling).
2. Run the Lua rate limiter against real Redis; run the reconciler lock against it.
3. Make audit write atomic with the state change (one transaction).
4. Publish the audit head hash externally; asymmetric JWT.
5. CI job for the Postgres integration tests; build and scan the image.
